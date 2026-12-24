// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// registerAPI mounts the org-wide dashboard API under /api/v1/orgs/{org}/errors (scope.go): every
// route covers the projects the user may see, narrowed by ?project=<slug> (repeatable); rows carry
// their project slug. {issue} is a short ID (WEB-42) and needs no ?project.
// Contract (apps/web/src/modules/errors/types.ts mirrors it). Every route takes ?env=<name> to
// restrict to one environment; unknown environments simply match nothing. With env, issue lists,
// counts, times and eventCount come from that environment. Lists use keyset pagination:
// ?cursor=<nextCursor>&limit=<1..100, default 25>. Invalid parameters answer 422, an unknown or
// non-numeric issue number 404. Buckets are UTC hours/days, oldest first, zero-filled. Event IDs
// are 32 lowercase hex.
//
//	GET    /overview                      -> Overview
//	GET    /issues?status=&level=&q=&sort=&order=asc|desc&trend= -> {issues: Issue[], nextCursor, total}
//	       status: unresolved (default) | resolved | ignored | all; sort: lastSeen (default) | firstSeen | events
//	       total (first page only): matching issues, counted up to 10001 (= more than 10000)
//	       trend: 24h | 14d adds Issue.trend, events per UTC hour / day of the listed issues
//	       q: search syntax (search.go): is:, level:, release:, environment:, user.*:, trace:, age:, lastSeen:,
//	       filename:, function:, module:, <tag>:, free
//	       text (a substring of title or culprit, case-insensitive); is:<status> overrides status;
//	       trace:<id> without is: and status lists every status (the Observe trace page links here)
//	GET    /issues/{issue}                -> IssueDetail (tags over the 1000 most recent events)
//	PATCH  /issues/{issue}, PATCH/DELETE /issues: issue_actions.go
//	DELETE /issues/{issue}                -> 204, audit errors.issue.deleted  errors.settings.manage
//	GET    /issues/{issue}/events         -> {events: EventSummary[], nextCursor}
//	GET    /issues/{issue}/events/{id}    -> {event: Event, prevEventId, nextEventId, position (1 = latest), eventCount (stored events; env applies),
//	       sourceLinks: SourceLinks | null (in-app frames in the project's repository), suspectCommits: SuspectCommits | null (repos.go)}
//	       id: 32 hex event ID, "latest" or "oldest"; prev = older, next = newer
//	       compact=true: a smaller event for assistants (compactEvent)
//	GET    /events?q=                     -> {events: (EventSummary + project, issueNumber, issueTitle)[], nextCursor}
//	       q: substring of the issue title, the message or the exception value
//	       tag=key:value (repeatable), ip=, release=, user= (user id, email or username): exact
//	       matches (also on /issues/{issue}/events); issue=<short ID>: that issue's events
//	GET    /releases                      -> {releases: Release[]} (per project, the 100 most recently seen)
//	GET    /releases/{version}            -> ReleaseDetail (the version in every project in view, 404 if none;
//	       incl. releases created by sentry-cli without events, with their deploys and commits)
//	       Issues new in a release: /issues?status=all&q=firstRelease:<version>
func (m *Module) registerAPI(r *kernel.Router) {
	const view, settings = "errors.overview.view", "errors.settings.manage"
	r.OrgWide("GET", "/overview", view, m.overview)
	r.OrgWide("GET", "/issues", view, m.listIssues)
	r.OrgWide("GET", "/issues/{issue}", view, inIssue(m.issueDetail))
	r.OrgWide("DELETE", "/issues/{issue}", settings, inIssue(m.deleteIssue))
	r.OrgWide("GET", "/issues/{issue}/events", view, inIssue(m.issueEvents))
	r.OrgWide("GET", "/issues/{issue}/events/{id}", view, inIssue(m.event))
	r.OrgWide("GET", "/events", view, func(w http.ResponseWriter, r *http.Request) error { return m.listEvents(w, r, "") })
	r.OrgWide("GET", "/releases", view, m.releases)
	r.OrgWide("GET", "/releases/{version}", view, m.releaseDetail)
}

// Response types not in model.go (types.ts mirrors them).

type Bucket struct {
	T     time.Time `json:"t"`
	Count int64     `json:"count"`
}

type Overview struct {
	Unresolved   int64    `json:"unresolved"`
	NewIssues24h int64    `json:"newIssues24h"`
	Events24h    int64    `json:"events24h"`
	Hourly       []Bucket `json:"hourly"`
	TopIssues    []Issue  `json:"topIssues"`
	// SetUp: the projects in scope ever received an event (any environment) or used an Errors ingest key
	// (kernel.KeyActivity), so the dashboard shows the setup only before that.
	SetUp bool `json:"setUp"`
}

type IssueEnvironment struct {
	Name       string    `json:"name"`
	EventCount int64     `json:"eventCount"`
	LastSeen   time.Time `json:"lastSeen"`
}

type TagValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

type Tag struct {
	Key    string     `json:"key"`
	Values []TagValue `json:"values"`
}

type IssueDetail struct {
	Issue        Issue              `json:"issue"`
	Environments []IssueEnvironment `json:"environments"`
	Tags         []Tag              `json:"tags"`
	Hourly       []Bucket           `json:"hourly"`
	Daily        []Bucket           `json:"daily"`
	Activity     []Activity         `json:"activity"` // newest first, at most 50
}

// Activity is one status change of an issue: resolved, ignored or unresolved by a user, or
// automatic: regression (an event reopened it) and unignored (its ignore condition held).
type Activity struct {
	Kind string         `json:"kind"`
	User *kernel.Person `json:"user"` // null for automatic entries and deleted users
	// resolved, ignored: their statusDetails; regression: {release}; unignored: {reason: until | events | users | escalating}
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"createdAt"`
}

type EventSummary struct {
	EventID     string    `json:"eventId"`
	Timestamp   time.Time `json:"timestamp"`
	Level       string    `json:"level"`
	Message     string    `json:"message"`
	Environment string    `json:"environment"`
	Release     string    `json:"release"`
	User        *string   `json:"user"`
}

type ProjectEvent struct {
	EventSummary
	Project     string `json:"project"`
	IssueNumber int64  `json:"issueNumber"`
	IssueTitle  string `json:"issueTitle"`
}

type Release struct {
	Project      string     `json:"project"`
	Version      string     `json:"version"`
	FirstSeen    time.Time  `json:"firstSeen"` // first event, or creation through the release API (releases.go)
	LastSeen     time.Time  `json:"lastSeen"`
	EventCount   int64      `json:"eventCount"`
	NewIssues    int64      `json:"newIssues"`
	DateReleased *time.Time `json:"dateReleased"` // set by sentry-cli releases finalize
	// Sessions the SDK reported within the retention period (sessions.go; env applies); crashed: ended by a crash or unhandled error.
	Sessions        int64 `json:"sessions"`
	CrashedSessions int64 `json:"crashedSessions"`
}

// ReleaseDetail is one version across the projects in view: its per-project rows (all
// environments), its events per environment and per UTC day (last 30 days; env applies), its
// deploys (newest first, at most 50) and commits (as sent by set-commits, at most 200).
type ReleaseDetail struct {
	Releases     []Release          `json:"releases"`
	Environments []IssueEnvironment `json:"environments"`
	Daily        []Bucket           `json:"daily"`
	Deploys      []Deploy           `json:"deploys"`
	Commits      []Commit           `json:"commits"`
}

var (
	errIssueNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Issue not found.")
	errEventNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Event not found.")

	issueNumberRe = regexp.MustCompile(`^[0-9]{1,18}$`)
	hex32Re       = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	uuidExactRe   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	statuses = []string{"unresolved", "resolved", "ignored"}
	levels   = []string{"fatal", "error", "warning", "info", "debug"}
)

// args collects query arguments; add returns the placeholder.
type args []any

func (a *args) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

// page reads limit and cursor. A cursor is base64url("<sort value>|<row id>"); isTime says
// whether the sort value is a timestamp (else an integer). after is nil on the first page.
func page(qs url.Values, isTime bool, bad map[string]string) (limit int, after []any) {
	limit = 25
	if s := qs.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100 {
			bad["limit"] = "must be between 1 and 100"
		}
		limit = n
	}
	s := qs.Get("cursor")
	if s == "" {
		return limit, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	v, id, ok := strings.Cut(string(raw), "|")
	if err != nil || !ok || !uuidExactRe.MatchString(id) {
		bad["cursor"] = "is invalid"
		return limit, nil
	}
	var sv any
	if isTime {
		sv, err = time.Parse(time.RFC3339Nano, v)
	} else {
		sv, err = strconv.ParseInt(v, 10, 64)
	}
	if err != nil {
		bad["cursor"] = "is invalid"
		return limit, nil
	}
	return limit, []any{sv, id}
}

func cursor(v any, id string) *string {
	var s string
	switch v := v.(type) {
	case time.Time:
		s = v.Format(time.RFC3339Nano)
	case int64:
		s = strconv.FormatInt(v, 10)
	}
	c := base64.RawURLEncoding.EncodeToString([]byte(s + "|" + id))
	return &c
}

// keyset is the "after the cursor" condition for ORDER BY col DESC, idCol DESC.
func keyset(a *args, col, idCol string, after []any) string {
	return keysetDir(a, col, idCol, after, false)
}

// keysetDir is keyset for either direction: asc means ORDER BY col ASC, idCol ASC.
func keysetDir(a *args, col, idCol string, after []any, asc bool) string {
	if after == nil {
		return ""
	}
	op := "<"
	if asc {
		op = ">"
	}
	return fmt.Sprintf(" AND (%s, %s) %s (%s, %s::uuid)", col, idCol, op, a.add(after[0]), a.add(after[1]))
}

// envJoin joins issue i's row in errors.issue_environments for env as ie; inner drops issues
// not seen there. issue_environments has no project_id, so a plain join lets the planner hash
// every tenant's rows of env; OFFSET 0 keeps the subquery from being flattened, which forces one
// primary key probe per issue of the project instead.
// ponytail: O(project issues) per query; add project_id to issue_environments with a
// (project_id, environment, last_seen) index if projects grow past ~100k issues.
func envJoin(a *args, env string, inner bool) string {
	join := " LEFT JOIN"
	if inner {
		join = " JOIN"
	}
	return join + " LATERAL (SELECT first_seen, last_seen, event_count FROM errors.issue_environments" +
		" WHERE issue_id = i.id AND environment = " + a.add(env) + " OFFSET 0) ie ON true"
}

// issueSQL selects Issue columns from errors.issues i. With env, times and eventCount are that
// environment's; inner restricts to issues seen there (else eventCount is 0 for unseen ones).
func issueSQL(a *args, env string, inner bool) string {
	fs, ls, n, from := "i.first_seen", "i.last_seen", "i.event_count", "errors.issues i"
	if env != "" {
		fs, ls, n = "COALESCE(ie.first_seen, i.first_seen)", "COALESCE(ie.last_seen, i.last_seen)", "COALESCE(ie.event_count, 0)"
		from += envJoin(a, env, inner)
	}
	return "SELECT i.id::text, i.number, i.title, i.culprit, i.type, i.level, i.platform, i.status, " +
		fs + ", " + ls + ", " + n + ", i.first_release, i.last_release, i.user_count, i.assignee_id::text, i.project_id::text, " +
		"i.resolution, i.resolution_release, i.ignore_until, " +
		"CASE WHEN i.ignore_events IS NOT NULL THEN GREATEST(i.ignore_events - i.event_count, 1) END, " +
		"CASE WHEN i.ignore_users IS NOT NULL THEN GREATEST(i.ignore_users - i.user_count, 1) END, " +
		"i.ignore_rate IS NOT NULL, i.sampled_events FROM " + from
}

func (m *Module) issues(ctx context.Context, sql string, a args) ([]Issue, error) {
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Issue])
	if err != nil {
		return nil, fmt.Errorf("query issues: %w", err)
	}
	// Assignees are shown as the issue's project sees them (people), one lookup per project.
	ids := map[string][]string{}
	org := kernel.OrgFrom(ctx).Slug
	for i := range out {
		out[i].Project = projectByID(ctx, out[i].ProjectID).Slug
		out[i].ShortID = shortID(out[i].Project, out[i].Number)
		out[i].URL = m.baseURL + "/" + org + "/errors/issues/" + out[i].ShortID
		out[i].StatusDetails = out[i].details()
		if a := out[i].AssigneeID; a != nil {
			ids[out[i].ProjectID] = append(ids[out[i].ProjectID], *a)
		}
	}
	issueIDs := make([]string, len(out))
	for i := range out {
		issueIDs[i] = out[i].ID
	}
	links, err := m.issueLinks(ctx, issueIDs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Links = links[out[i].ID]
		if out[i].Links == nil {
			out[i].Links = []IssueLink{}
		}
	}
	for pid, list := range ids {
		people, err := m.people(ctx, projectByID(ctx, pid), list)
		if err != nil {
			return nil, err
		}
		for i := range out {
			if a := out[i].AssigneeID; a != nil && out[i].ProjectID == pid {
				p := people[*a]
				out[i].Assignee = &p
			}
		}
	}
	return out, nil
}

// loadIssue returns issue {number} of project(ctx), or errIssueNotFound.
func (m *Module) loadIssue(r *http.Request) (Issue, error) {
	n, ok := issueNumber(r)
	if !ok {
		return Issue{}, errIssueNotFound
	}
	var a args
	sql := issueSQL(&a, r.URL.Query().Get("env"), false)
	sql += " WHERE i.project_id = " + a.add(project(r.Context()).ID) + " AND i.number = " + a.add(n)
	list, err := m.issues(r.Context(), sql, a)
	if err != nil {
		return Issue{}, err
	}
	if len(list) == 0 {
		return Issue{}, errIssueNotFound
	}
	return list[0], nil
}

func issueNumber(r *http.Request) (int64, bool) {
	s := r.PathValue("number")
	if !issueNumberRe.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// buckets counts events e matching cond per UTC hour or day: n buckets ending with the current
// one, oldest first, zero-filled. total counts every match in the last n hours/days (the window
// starts inside the bucket before the oldest one, so total can exceed the sum of the buckets).
func (m *Module) buckets(ctx context.Context, cond string, a args, unit string, n int, now time.Time) ([]Bucket, int64, error) {
	step := time.Hour
	if unit == "day" {
		step = 24 * time.Hour
	}
	start := now.UTC().Truncate(step).Add(-time.Duration(n-1) * step) // Truncate works on UTC days
	sql := "SELECT date_trunc('" + unit + "', e.timestamp, 'UTC'), count(*) FROM errors.events e WHERE " + cond +
		" AND e.timestamp >= " + a.add(now.Add(-time.Duration(n)*step)) + " GROUP BY 1"
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
	counts := map[int64]int64{}
	var total int64
	var t time.Time
	var c int64
	if _, err := pgx.ForEachRow(rows, []any{&t, &c}, func() error {
		counts[t.Unix()] = c
		total += c
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("query buckets: %w", err)
	}
	out := make([]Bucket, n)
	for i := range out {
		bt := start.Add(time.Duration(i) * step)
		out[i] = Bucket{T: bt, Count: counts[bt.Unix()]}
	}
	return out, total, nil
}

func (m *Module) overview(w http.ResponseWriter, r *http.Request) error {
	ctx, env := r.Context(), r.URL.Query().Get("env")
	now := time.Now()
	since := now.Add(-24 * time.Hour)
	var o Overview

	// ponytail: one pass over the projects' issues; split into per-status indexed counts if a
	// project ever holds hundreds of thousands of issues.
	var a args
	fs, from := "i.first_seen", "errors.issues i"
	if env != "" {
		fs, from = "ie.first_seen", from+envJoin(&a, env, true)
	}
	sql := "SELECT count(*) FILTER (WHERE i.status = 'unresolved'), count(*) FILTER (WHERE " + fs + " >= " + a.add(since) +
		") FROM " + from + " WHERE " + inScope(ctx, &a, "i.project_id")
	if err := m.deps.Pool.QueryRow(ctx, sql, a...).Scan(&o.Unresolved, &o.NewIssues24h); err != nil {
		return fmt.Errorf("count issues: %w", err)
	}

	a = args{}
	cond := inScope(ctx, &a, "e.project_id")
	if env != "" {
		cond += " AND e.environment = " + a.add(env)
	}
	var err error
	if o.Hourly, o.Events24h, err = m.buckets(ctx, cond, a, "hour", 24, now); err != nil {
		return err
	}

	sql = issueSQL(&a, env, false) + " JOIN (SELECT e.issue_id, count(*) AS n FROM errors.events e WHERE " + cond +
		" AND e.timestamp >= " + a.add(since) + " GROUP BY e.issue_id) t ON t.issue_id = i.id" +
		" WHERE i.project_id = ANY($1) AND i.status = 'unresolved' ORDER BY t.n DESC, i.id DESC LIMIT 5"
	if o.TopIssues, err = m.issues(ctx, sql, a); err != nil {
		return err
	}
	a = args{}
	if err := m.deps.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM errors.issues i WHERE "+inScope(ctx, &a, "i.project_id")+")", a...).Scan(&o.SetUp); err != nil {
		return fmt.Errorf("any issue: %w", err)
	}
	if ka, ok := m.tenancy.(kernel.KeyActivity); ok && !o.SetUp {
		// A connected app without errors yet (the SDK's sessions already use the key) is set up too.
		if o.SetUp, err = ka.IngestKeyUsed(ctx, kernel.ProjectIDs(ctx), "errors"); err != nil {
			return err
		}
	}
	kernel.WriteJSON(w, http.StatusOK, o)
	return nil
}

var issueSorts = map[string]struct {
	col, envCol string
	isTime      bool
}{
	"lastSeen":  {"i.last_seen", "ie.last_seen", true},
	"firstSeen": {"i.first_seen", "ie.first_seen", true},
	"events":    {"i.event_count", "ie.event_count", false},
	"users":     {"i.user_count", "i.user_count", false}, // all environments, like the shown count
}

// issueFilter is the issue list's filter (status, level, q, and the route's projects) as a WHERE
// clause over issues i, shared by the list, its total and bulk actions by filter (issue_actions.go).
// With ?env the caller's FROM must already join issue_environments (issueSQL or filterFrom).
// Invalid parameters go into bad.
func issueFilter(r *http.Request, a *args, bad map[string]string) string {
	qs := r.URL.Query()
	status := cmp.Or(qs.Get("status"), "unresolved")
	if status != "all" && !slices.Contains(statuses, status) {
		bad["status"] = "must be unresolved, resolved, ignored or all"
	}
	level := qs.Get("level")
	if level != "" && !slices.Contains(levels, level) {
		bad["level"] = "must be fatal, error, warning, info or debug"
	}
	sq, qErr := parseSearch(qs.Get("q"))
	if qErr != "" {
		bad["q"] = qErr
	}
	if len(bad) > 0 {
		return ""
	}
	if sq.status != "" {
		status = sq.status
	} else if sq.trace && qs.Get("status") == "" {
		status = "all" // the trace page links here: every issue of the trace
	}
	pa := a.add(kernel.ProjectIDs(r.Context()))
	sql := " WHERE i.project_id = ANY(" + pa + ")"
	if status != "all" {
		sql += " AND i.status = " + a.add(status)
	}
	if level != "" {
		sql += " AND i.level = " + a.add(level)
	}
	pr, _ := kernel.PrincipalFrom(r.Context())
	sql += sq.where(a, pa, qs.Get("env"), pr.UserID)
	if sq.text != "" {
		p := a.add(db.Contains(sq.text))
		sql += " AND (i.title ILIKE " + p + " OR i.culprit ILIKE " + p + ")"
	}
	return sql
}

// filterFrom is "errors.issues i", joined to env's rows like the list (only issues seen there).
func filterFrom(a *args, env string) string {
	if env == "" {
		return "errors.issues i"
	}
	return "errors.issues i" + envJoin(a, env, true)
}

// maxBulkFilter caps a list total and a bulk action by filter: more matching issues answer a
// total of maxBulkFilter+1 and need another run of the action.
const maxBulkFilter = 10000

// listTimeout bounds the queries of the issue and event lists: stack frame terms (filename:, function:, module:)
// walk the frames of every stored event in scope, which no index serves.
var listTimeout = 15 * time.Second // a var for the test

var errListTooSlow = kernel.Errorf(http.StatusUnprocessableEntity, "query_timeout",
	"This search took too long: narrow it to a project or environment, or add other terms.")

func (m *Module) listIssues(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	env := qs.Get("env")
	bad := map[string]string{}
	trend := qs.Get("trend")
	if trend != "" && trend != "24h" && trend != "14d" {
		bad["trend"] = "must be 24h or 14d"
	}
	sortKey := cmp.Or(qs.Get("sort"), "lastSeen")
	s, ok := issueSorts[sortKey]
	if !ok {
		bad["sort"] = "must be lastSeen, firstSeen, events or users"
	}
	order := cmp.Or(qs.Get("order"), "desc")
	if order != "asc" && order != "desc" {
		bad["order"] = "must be asc or desc"
	}
	limit, after := page(qs, s.isTime, bad)
	var a args
	sql := issueSQL(&a, env, true)
	sql += issueFilter(r, &a, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	col := s.col
	if env != "" {
		col = s.envCol
	}
	dir := strings.ToUpper(order) // a validated constant, never user text
	sql += keysetDir(&a, col, "i.id", after, order == "asc") + fmt.Sprintf(" ORDER BY %s %s, i.id %s LIMIT %d", col, dir, dir, limit+1)
	ctx, cancel := context.WithTimeout(r.Context(), listTimeout)
	defer cancel()
	list, err := m.issues(ctx, sql, a)
	if err != nil && ctx.Err() == context.DeadlineExceeded { // the error may also be the server's "canceled"
		return errListTooSlow
	}
	if err != nil {
		return err
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		last := list[limit-1]
		v := map[string]any{"lastSeen": last.LastSeen, "firstSeen": last.FirstSeen, "events": last.EventCount, "users": last.UserCount}[sortKey]
		next = cursor(v, last.ID)
	}
	if trend != "" {
		if err := m.trends(r.Context(), list, trend, env); err != nil {
			return err
		}
	}
	res := map[string]any{"issues": list, "nextCursor": next}
	if after == nil { // the first page counts the matches, up to maxBulkFilter+1
		var ca args
		csql := "SELECT count(*) FROM (SELECT 1 FROM " + filterFrom(&ca, env) + issueFilter(r, &ca, bad) +
			fmt.Sprintf(" LIMIT %d) t", maxBulkFilter+1)
		var total int64
		if err := m.deps.Pool.QueryRow(ctx, csql, ca...).Scan(&total); err != nil && ctx.Err() == context.DeadlineExceeded {
			return errListTooSlow
		} else if err != nil {
			return fmt.Errorf("count issues: %w", err)
		}
		res["total"] = total
	}
	kernel.WriteJSON(w, http.StatusOK, res)
	return nil
}

// trends sets each listed issue's Trend: its events per UTC hour of the last 24 (trend 24h) or
// per UTC day of the last 14 (14d), oldest first, in env if set. One query for the page's issues
// over events_issue_idx (issue_id, timestamp).
// ponytail: bounded by the page (max 100 issues) times PULSEWARD_ERRORS_ISSUE_HOURLY_CAP stored
// events per hour; sampled events beyond the cap are not counted.
func (m *Module) trends(ctx context.Context, list []Issue, trend, env string) error {
	if len(list) == 0 {
		return nil
	}
	unit, n, step := "hour", 24, time.Hour
	if trend == "14d" {
		unit, n, step = "day", 14, 24*time.Hour
	}
	start := time.Now().UTC().Truncate(step).Add(-time.Duration(n-1) * step) // Truncate works on UTC days
	ids := make([]string, len(list))
	at := map[string]int{}
	for i := range list {
		ids[i], at[list[i].ID] = list[i].ID, i
		list[i].Trend = make([]int64, n)
	}
	a := args{ids, start}
	sql := "SELECT issue_id::text, date_trunc('" + unit + "', timestamp, 'UTC'), count(*) FROM errors.events" +
		" WHERE issue_id = ANY($1::uuid[]) AND timestamp >= $2"
	if env != "" {
		sql += " AND environment = " + a.add(env)
	}
	rows, _ := m.deps.Pool.Query(ctx, sql+" GROUP BY 1, 2", a...)
	var id string
	var t time.Time
	var c int64
	_, err := pgx.ForEachRow(rows, []any{&id, &t, &c}, func() error {
		if b := int(t.Sub(start) / step); b >= 0 && b < n {
			list[at[id]].Trend[b] = c
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("query trends: %w", err)
	}
	return nil
}

func (m *Module) issueDetail(w http.ResponseWriter, r *http.Request) error {
	iss, err := m.loadIssue(r)
	if err != nil {
		return err
	}
	ctx, env := r.Context(), r.URL.Query().Get("env")
	d := IssueDetail{Issue: iss}

	rows, _ := m.deps.Pool.Query(ctx, `SELECT environment, event_count, last_seen FROM errors.issue_environments
		WHERE issue_id = $1 ORDER BY event_count DESC, environment`, iss.ID)
	if d.Environments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[IssueEnvironment]); err != nil {
		return fmt.Errorf("query environments: %w", err)
	}

	var a args
	cond := "e.issue_id = " + a.add(iss.ID)
	if env != "" {
		cond += " AND e.environment = " + a.add(env)
	}
	// Top 20 keys by occurrences (derived tags alone are about a dozen), top 5 values per key, over the 1000 most recent events.
	rows, _ = m.deps.Pool.Query(ctx, `WITH recent AS (
			SELECT e.data->'tags' AS tags FROM errors.events e WHERE `+cond+` ORDER BY e.timestamp DESC LIMIT 1000),
		counts AS (
			SELECT t->>0 AS k, t->>1 AS v, count(*) AS c FROM recent, jsonb_array_elements(recent.tags) t GROUP BY 1, 2),
		keys AS (SELECT k, sum(c) AS total FROM counts GROUP BY k ORDER BY total DESC, k LIMIT 20),
		ranked AS (
			SELECT k, v, c, row_number() OVER (PARTITION BY k ORDER BY c DESC, v) AS rn FROM counts WHERE k IN (SELECT k FROM keys))
		SELECT r.k, r.v, r.c FROM ranked r JOIN keys USING (k) WHERE r.rn <= 5 ORDER BY keys.total DESC, r.k, r.rn`, a...)
	d.Tags = []Tag{}
	var k, v string
	var c int64
	if _, err := pgx.ForEachRow(rows, []any{&k, &v, &c}, func() error {
		if len(d.Tags) == 0 || d.Tags[len(d.Tags)-1].Key != k {
			d.Tags = append(d.Tags, Tag{Key: k})
		}
		t := &d.Tags[len(d.Tags)-1]
		t.Values = append(t.Values, TagValue{Value: v, Count: c})
		return nil
	}); err != nil {
		return fmt.Errorf("query tags: %w", err)
	}

	if d.Activity, err = m.activity(ctx, iss.ID); err != nil {
		return err
	}
	now := time.Now()
	if d.Hourly, _, err = m.buckets(ctx, cond, a, "hour", 24, now); err != nil {
		return err
	}
	if d.Daily, _, err = m.buckets(ctx, cond, a, "day", 30, now); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, d)
	return nil
}

// activity returns the issue's newest 50 status changes with their users (as project(ctx) sees them).
func (m *Module) activity(ctx context.Context, issueID string) ([]Activity, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT kind, user_id::text, data, created_at FROM errors.issue_activity
		WHERE issue_id = $1 ORDER BY created_at DESC, id DESC LIMIT 50`, issueID)
	out := []Activity{}
	var users []string
	var a Activity
	var user *string
	if _, err := pgx.ForEachRow(rows, []any{&a.Kind, &user, &a.Data, &a.CreatedAt}, func() error {
		a.User = nil
		if user != nil {
			a.User = &kernel.Person{ID: *user}
			users = append(users, *user)
		}
		out = append(out, a)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("query activity: %w", err)
	}
	if len(users) == 0 {
		return out, nil
	}
	people, err := m.people(ctx, project(ctx), users)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].User != nil {
			p := people[out[i].User.ID]
			out[i].User = &p
		}
	}
	return out, nil
}

func (m *Module) deleteIssue(w http.ResponseWriter, r *http.Request) error {
	n, ok := issueNumber(r)
	if !ok {
		return errIssueNotFound
	}
	ctx := r.Context()
	p := project(ctx)
	var id, title string
	// ponytail: one statement cascades all events; batch the event delete if huge issues make it slow.
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM errors.issues WHERE project_id = $1 AND number = $2 RETURNING id::text, title`,
		p.ID, n).Scan(&id, &title)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errIssueNotFound
	}
	if err != nil {
		return fmt.Errorf("delete issue: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.issue.deleted", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "issue", TargetID: id, Meta: map[string]any{"number": n, "title": title}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// issueID returns the ID of issue {number} of project(ctx), or errIssueNotFound.
func (m *Module) issueID(r *http.Request) (string, error) {
	n, ok := issueNumber(r)
	if !ok {
		return "", errIssueNotFound
	}
	var id string
	err := m.deps.Pool.QueryRow(r.Context(), `SELECT id::text FROM errors.issues WHERE project_id = $1 AND number = $2`,
		project(r.Context()).ID, n).Scan(&id)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return "", errIssueNotFound
	}
	if err != nil {
		return "", fmt.Errorf("find issue: %w", err)
	}
	return id, nil
}

func (m *Module) issueEvents(w http.ResponseWriter, r *http.Request) error {
	id, err := m.issueID(r)
	if err != nil {
		return err
	}
	return m.listEvents(w, r, id)
}

// summaryMessage is the last exception "Type: value", else the message, cut at 200 characters.
func summaryMessage(typ, value, msg string) string {
	s := msg
	if typ != "" {
		s = typ
		if value != "" {
			s += ": " + value
		}
	}
	if utf8.RuneCountInString(s) > 200 {
		s = string([]rune(s)[:200])
	}
	return s
}

// listEvents lists the events of the projects in scope, newest first; only issueID's if set.
func (m *Module) listEvents(w http.ResponseWriter, r *http.Request, issueID string) error {
	qs := r.URL.Query()
	bad := map[string]string{}
	limit, after := page(qs, true, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var a args
	sql := inScope(r.Context(), &a, "e.project_id")
	if issueID != "" {
		sql += " AND e.issue_id = " + a.add(issueID)
	} else if s := qs.Get("issue"); s != "" {
		p, n, ok := resolveShortID(s, kernel.ProjectsFrom(r.Context()))
		if !ok {
			return kernel.Invalid(map[string]string{"issue": "must be the short ID of an issue in the projects in view, like WEB-42"})
		}
		sql += " AND e.project_id = " + a.add(p.ID) + " AND i.number = " + a.add(n)
	}
	if env := qs.Get("env"); env != "" {
		sql += " AND e.environment = " + a.add(env)
	}
	if q := qs.Get("q"); q != "" {
		p := a.add(db.Contains(q))
		sql += " AND (i.title ILIKE " + p + " OR e.data->>'message' ILIKE " + p + " OR e.data->'exceptions'->-1->>'value' ILIKE " + p + ")"
	}
	// ponytail: unindexed jsonb matches, bounded by project and the keyset page; a GIN index on
	// data->'tags' if tag filters get slow on large projects.
	for _, t := range qs["tag"] {
		k, v, ok := strings.Cut(t, ":")
		if !ok || k == "" {
			return kernel.Invalid(map[string]string{"tag": "Use key:value."})
		}
		tag, _ := json.Marshal([][2]string{{k, v}})
		sql += " AND e.data->'tags' @> " + a.add(string(tag)) + "::jsonb"
	}
	if ip := qs.Get("ip"); ip != "" {
		p := a.add(ip)
		sql += " AND (e.data->'client'->>'ip' = " + p + " OR e.data->'user'->>'ip_address' = " + p + ")"
	}
	if rel := qs.Get("release"); rel != "" {
		sql += " AND e.release = " + a.add(rel)
	}
	if u := qs.Get("user"); u != "" {
		var or []string
		for _, f := range []string{"id", "email", "username"} { // @> as in the search: events_user_idx
			b, _ := json.Marshal(map[string]string{f: u})
			or = append(or, "e.data->'user' @> "+a.add(string(b))+"::jsonb")
		}
		sql += " AND (" + strings.Join(or, " OR ") + ")"
	}
	order := fmt.Sprintf(" ORDER BY e.timestamp DESC, e.id DESC LIMIT %d", limit+1)
	page := "SELECT e.*, i.number, i.title FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id WHERE " + sql + keyset(&a, "e.timestamp", "e.id", after) + order
	from := "(" + page + ") e"
	if qs.Get("q") == "" && qs["tag"] == nil && qs.Get("ip") == "" && qs.Get("user") == "" {
		// Each project in index order (events_project_idx), a page each, then merged: with
		// project_id = ANY(...) alone Postgres sorted every event in scope (3 s for 3M). Not with
		// the free text and jsonb filters: without an index or statistics for them the planner
		// expects many matches and walks the index (and the issues) through every event when
		// none match (20 s for 3M, the sort 2 s).
		from = "unnest(" + a.add(kernel.ProjectIDs(r.Context())) + "::uuid[]) p(id), LATERAL (" +
			strings.Replace(page, " WHERE ", " WHERE e.project_id = p.id AND ", 1) + ") e"
	}
	sql = `SELECT replace(e.event_id::text, '-', ''), e.timestamp, e.level, e.environment, e.release,
		COALESCE(e.data->'exceptions'->-1->>'type', ''), COALESCE(e.data->'exceptions'->-1->>'value', ''), COALESCE(e.data->>'message', ''),
		COALESCE(NULLIF(e.data->'user'->>'id', ''), NULLIF(e.data->'user'->>'email', ''), NULLIF(e.data->'user'->>'username', ''), NULLIF(e.data->'user'->>'ip_address', '')),
		e.id::text, e.project_id::text, e.number, e.title FROM ` + from + order

	ctx, cancel := context.WithTimeout(r.Context(), listTimeout) // text, tag and IP filters walk unindexed
	defer cancel()
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
	events := []ProjectEvent{}
	var ids []string
	var e ProjectEvent
	var typ, value, msg, id, pid string
	if _, err := pgx.ForEachRow(rows, []any{&e.EventID, &e.Timestamp, &e.Level, &e.Environment, &e.Release,
		&typ, &value, &msg, &e.User, &id, &pid, &e.IssueNumber, &e.IssueTitle}, func() error {
		e.Message = summaryMessage(typ, value, msg)
		e.Project = projectByID(r.Context(), pid).Slug
		events = append(events, e)
		ids = append(ids, id)
		e.User = nil // the next row must not scan into this row's string
		return nil
	}); err != nil && ctx.Err() == context.DeadlineExceeded {
		return errListTooSlow
	} else if err != nil {
		return fmt.Errorf("query events: %w", err)
	}
	var next *string
	if len(events) > limit {
		events = events[:limit]
		next = cursor(events[limit-1].Timestamp, ids[limit-1])
	}
	if issueID == "" {
		kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "nextCursor": next})
		return nil
	}
	out := make([]EventSummary, len(events))
	for i, e := range events {
		out[i] = e.EventSummary
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"events": out, "nextCursor": next})
	return nil
}

func (m *Module) event(w http.ResponseWriter, r *http.Request) error {
	issueID, err := m.issueID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var a args
	cond := "project_id = " + a.add(project(ctx).ID) + " AND issue_id = " + a.add(issueID)
	if env := r.URL.Query().Get("env"); env != "" {
		cond += " AND environment = " + a.add(env)
	}
	var pick string
	switch id := r.PathValue("id"); {
	case id == "latest":
		pick = " ORDER BY timestamp DESC, id DESC LIMIT 1"
	case id == "oldest":
		pick = " ORDER BY timestamp, id LIMIT 1"
	case hex32Re.MatchString(id):
		pick = " AND event_id = " + a.add(id) + "::uuid"
	default:
		return errEventNotFound
	}
	// Ordered by (timestamp, id): prev is the next older event, next the next newer one.
	sql := `WITH cur AS (SELECT id, timestamp, data FROM errors.events WHERE ` + cond + pick + `)
		SELECT cur.data,
			(SELECT replace(event_id::text, '-', '') FROM errors.events WHERE ` + cond + ` AND (timestamp, id) < (cur.timestamp, cur.id)
				ORDER BY timestamp DESC, id DESC LIMIT 1),
			(SELECT replace(event_id::text, '-', '') FROM errors.events WHERE ` + cond + ` AND (timestamp, id) > (cur.timestamp, cur.id)
				ORDER BY timestamp, id LIMIT 1),
			n.newer + 1, n.total
		FROM cur, LATERAL (SELECT count(*) FILTER (WHERE (timestamp, id) > (cur.timestamp, cur.id)) AS newer, count(*) AS total
			FROM errors.events WHERE ` + cond + `) n`
	// ponytail: counts the issue's stored events per request over events_issue_idx; cache or cap
	// the count if issues with hundreds of thousands of stored events make it slow.
	var data []byte
	var prev, next *string
	var position, count int64
	err = m.deps.Pool.QueryRow(ctx, sql, a...).Scan(&data, &prev, &next, &position, &count)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errEventNotFound
	}
	if err != nil {
		return fmt.Errorf("query event: %w", err)
	}
	var ev Event
	if err := json.Unmarshal(data, &ev); err != nil {
		return fmt.Errorf("decode event: %w", err)
	}
	links, suspects, err := m.eventCommits(ctx, project(ctx).ID, &ev)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("compact") == "true" {
		if data, err = compactEvent(data); err != nil {
			return err
		}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"event": json.RawMessage(data), "prevEventId": prev, "nextEventId": next,
		"position": position, "eventCount": count, "sourceLinks": links, "suspectCommits": suspects})
	return nil
}

// compactBreadcrumbs is how many of the newest breadcrumbs a compact event keeps.
const compactBreadcrumbs = 30

// compactEvent shrinks a stored event for assistants with a small response budget (?compact=true):
// stacks keep their in-app frames (all frames when a stack has none), only the frame that raised
// keeps its vars, the newest compactBreadcrumbs breadcrumbs stay, modules are dropped.
func compactEvent(data []byte) ([]byte, error) {
	var ev Event
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, fmt.Errorf("decode event: %w", err)
	}
	trim := func(st *Stacktrace) {
		if st == nil || len(st.Frames) == 0 {
			return
		}
		for i := range st.Frames[:len(st.Frames)-1] { // the raising frame (the last) keeps its vars
			st.Frames[i].Vars = nil
		}
		if keep := slices.DeleteFunc(slices.Clone(st.Frames), func(f Frame) bool { return !f.InApp }); len(keep) > 0 {
			st.Frames = keep
		}
	}
	for i := range ev.Exceptions {
		trim(ev.Exceptions[i].Stacktrace)
	}
	for i := range ev.Threads {
		trim(ev.Threads[i].Stacktrace)
	}
	if n := len(ev.Breadcrumbs); n > compactBreadcrumbs {
		ev.Breadcrumbs = ev.Breadcrumbs[n-compactBreadcrumbs:]
	}
	ev.Modules = nil
	return json.Marshal(ev)
}

func (m *Module) releaseDetail(w http.ResponseWriter, r *http.Request) error {
	ctx, version, env := r.Context(), r.PathValue("version"), r.URL.Query().Get("env")
	if version == "" || len(version) > 200 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Release not found.")
	}
	var a args
	p := a.add(kernel.ProjectIDs(ctx))
	v := a.add(version)
	m.flushReleases(ctx)
	ra := slices.Clone(a)
	sessions := sessionsJoin(&ra, p, env)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT r.project_id::text, r.version, r.first_seen, r.last_seen, r.event_count,
			(SELECT count(*) FROM errors.issues i WHERE i.project_id = r.project_id AND i.first_release = r.version), r.date_released,
			COALESCE(s.sessions, 0), COALESCE(s.crashed, 0)
		FROM errors.releases r`+sessions+` WHERE r.project_id = ANY(`+p+`) AND r.version = `+v+` ORDER BY r.last_seen DESC`, ra...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Release])
	if err != nil {
		return fmt.Errorf("query release: %w", err)
	}
	if len(list) == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Release not found.")
	}
	d := ReleaseDetail{Releases: list}
	for i := range d.Releases {
		d.Releases[i].Project = projectByID(ctx, d.Releases[i].Project).Slug
	}
	cond := "e.project_id = ANY(" + p + ") AND e.release = " + v
	// ponytail: groups the release's events; an events (project_id, release) index if releases get huge.
	rows, _ = m.deps.Pool.Query(ctx, `SELECT e.environment, count(*), max(e.timestamp) FROM errors.events e WHERE `+cond+`
		GROUP BY 1 ORDER BY 2 DESC, 1`, a...)
	if d.Environments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[IssueEnvironment]); err != nil {
		return fmt.Errorf("query release environments: %w", err)
	}
	if env != "" {
		cond += " AND e.environment = " + a.add(env)
	}
	if d.Daily, _, err = m.buckets(ctx, cond, a, "day", 30, time.Now()); err != nil {
		return err
	}
	ids := kernel.ProjectIDs(ctx)
	if d.Deploys, err = m.deploys(ctx, ids, version, 50); err != nil {
		return err
	}
	for i := range d.Deploys {
		d.Deploys[i].Project = projectByID(ctx, d.Deploys[i].Project).Slug
	}
	if d.Commits, err = m.commits(ctx, ids, version); err != nil {
		return err
	}
	for i := range d.Commits {
		d.Commits[i].Project = projectByID(ctx, d.Commits[i].Project).Slug
	}
	kernel.WriteJSON(w, http.StatusOK, d)
	return nil
}

// flushReleases writes what the release views read from the in-memory counts.
func (m *Module) flushReleases(ctx context.Context) {
	if err := stderrors.Join(m.flushReleaseCounts(ctx), m.flushSessions(ctx)); err != nil {
		m.deps.Log.Error("errors release counts", "err", err)
	}
}

// sessionsJoin joins the session counts of each release r as s, of env only unless it is "".
func sessionsJoin(a *args, projects, env string) string {
	cond := ""
	if env != "" {
		cond = " AND environment = " + a.add(env)
	}
	return ` LEFT JOIN (SELECT project_id, release, sum(sessions)::bigint AS sessions, sum(crashed)::bigint AS crashed
		FROM errors.release_sessions WHERE project_id = ANY(` + projects + `)` + cond + ` GROUP BY 1, 2) s
		ON s.project_id = r.project_id AND s.release = r.version`
}

func (m *Module) releases(w http.ResponseWriter, r *http.Request) error {
	ctx, env := r.Context(), r.URL.Query().Get("env")
	m.flushReleases(ctx)
	var a args
	p := a.add(kernel.ProjectIDs(ctx))
	var sql string
	if env == "" {
		sql = `SELECT r.project_id::text, r.version, r.first_seen, r.last_seen, r.event_count, COALESCE(n.count, 0), r.date_released,
				COALESCE(s.sessions, 0), COALESCE(s.crashed, 0)
			FROM errors.releases r` + sessionsJoin(&a, p, "") + `
			LEFT JOIN (SELECT project_id, first_release, count(*) AS count FROM errors.issues WHERE project_id = ANY(` + p + `)
				GROUP BY project_id, first_release) n ON n.project_id = r.project_id AND n.first_release = r.version
			WHERE r.project_id = ANY(` + p + `) ORDER BY r.last_seen DESC, r.version LIMIT 100`
	} else {
		// ponytail: groups the projects' events in env; add an events (project_id, environment, release)
		// index if this gets slow on large projects.
		e := a.add(env)
		// A release seen in env only through its sessions has their days as seen times.
		sql = `SELECT e.project_id::text, e.release, min(e.first), max(e.last), sum(e.events)::bigint, COALESCE(max(n.count), 0),
				(SELECT r.date_released FROM errors.releases r WHERE r.project_id = e.project_id AND r.version = e.release),
				sum(e.sessions)::bigint, sum(e.crashed)::bigint
			FROM (SELECT project_id, release, min(timestamp) AS first, max(timestamp) AS last, count(*) AS events, 0 AS sessions, 0 AS crashed
					FROM errors.events WHERE project_id = ANY(` + p + `) AND environment = ` + e + ` AND release <> '' GROUP BY 1, 2
				UNION ALL SELECT project_id, release, min(day) AT TIME ZONE 'UTC', max(day) AT TIME ZONE 'UTC', 0, sum(sessions), sum(crashed)
					FROM errors.release_sessions WHERE project_id = ANY(` + p + `) AND environment = ` + e + ` GROUP BY 1, 2) e
			LEFT JOIN (SELECT i.project_id, i.first_release, count(*) AS count FROM errors.issues i` + envJoin(&a, env, true) + `
				WHERE i.project_id = ANY(` + p + `) GROUP BY i.project_id, i.first_release) n
				ON n.project_id = e.project_id AND n.first_release = e.release
			GROUP BY e.project_id, e.release ORDER BY 4 DESC, 2 LIMIT 100`
	}
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Release])
	if err != nil {
		return fmt.Errorf("query releases: %w", err)
	}
	for i := range list {
		list[i].Project = projectByID(ctx, list[i].Project).Slug // scanned as the project ID
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"releases": list})
	return nil
}
