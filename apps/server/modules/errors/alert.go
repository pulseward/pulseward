// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Alerts: rules are org-wide with an optional project filter (like the product views). A rule
// has one or more triggers (OR), combinable filters (AND) and notifies the org's notification
// channels (core/notify via kernel.Notifier, which owns formatting, secrets and delivery);
// optionally it assigns the issue to a member.
//
// Per-event triggers (new issue, regression, escalating, new release, frequency, users) are
// evaluated at ingest inside the event's transaction, in a savepoint, with index-backed bounded
// window counts; notifications are enqueued after the commit and never fail ingestion. Aggregate
// triggers (volume, spike) and reminders run every minute in Run (alert_run.go).
//
// Throttling: cooldown_minutes is per issue ("at most once per issue per N minutes", default 30,
// errors.alert_state); rule_cooldown_minutes limits the whole rule (0 = no limit; volume and spike
// wait at least their window, reminders their hours). muted_until snoozes a rule. Ignored issues
// (and resolved ones an event did not reopen) only alert through the escalating trigger; an issue an
// event reopens, or that comes back from ignored because its ignore condition held, alerts through
// the regression trigger. Dashboard links use PULSEWARD_BASE_URL.
//
// The feedback trigger fires on each stored user feedback (notifyFeedback, after the insert); it
// stands alone in its rule, without filters or "assign to" (validateRule), and only the rule
// cooldown throttles it.

type trigger struct {
	Type    string  `json:"type"`
	Count   int     `json:"count,omitempty"`   // more than Count (frequency, users, escalating, volume); minimum count (spike)
	Minutes int     `json:"minutes,omitempty"` // window
	Factor  float64 `json:"factor,omitempty"`  // spike: current window >= Factor x previous window
	Hours   int     `json:"hours,omitempty"`   // reminder: unresolved for longer than Hours
}

// Trigger types in evaluation order (the first that holds names the notification).
const (
	trigNew        = "new_issue"
	trigRegression = "regression"
	trigEscalating = "escalating"
	trigNewRelease = "new_release"
	trigFrequency  = "frequency"
	trigUsers      = "users"
	trigVolume     = "volume"
	trigSpike      = "spike"
	trigReminder   = "reminder"
	trigFeedback   = "feedback"
)

var triggerOrder = []string{trigNew, trigRegression, trigEscalating, trigNewRelease, trigFrequency, trigUsers, trigVolume, trigSpike, trigReminder, trigFeedback}

func perEvent(t string) bool {
	return t == trigNew || t == trigRegression || t == trigEscalating || t == trigNewRelease || t == trigFrequency || t == trigUsers
}

type tagFilter struct {
	Key   string `json:"key"`
	Value string `json:"value"` // "" = the tag is set
}

type alertFilters struct {
	Environment string      `json:"environment"` // "" = any
	MinLevel    string      `json:"minLevel"`    // "" = any
	Release     string      `json:"release"`     // exact version, "latest" (the project's newest release) or "" = any
	Tags        []tagFilter `json:"tags"`        // event tags incl. derived ones (browser, os, country, url, user)
	Contains    string      `json:"contains"`    // case-insensitive substring of the title, culprit or message
	IssueType   string      `json:"issueType"`   // exception type, e.g. TypeError
	Assigned    string      `json:"assigned"`    // "", "assigned", "unassigned"
}

type alertRule struct {
	ID            string
	Name          string
	Enabled       bool
	OrgID         *string
	ProjectIDs    []string
	Triggers      []trigger
	Filters       alertFilters
	ChannelIDs    []string
	AssignTo      *string
	IssueCooldown int
	RuleCooldown  int
	MutedUntil    *time.Time
	LastFiredAt   *time.Time
	TriggerFired  map[string]time.Time // aggregate triggers: when each last fired
	Legacy        int                  // webhook targets not yet moved into channels
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

const ruleCols = `id::text, name, enabled, org_id::text, project_ids::text[], triggers, filters, channel_ids::text[], assign_to::text,
	cooldown_minutes, rule_cooldown_minutes, muted_until, last_fired_at, trigger_fired, jsonb_array_length(targets), created_at, updated_at`

// activeRules is the WHERE part selecting rules that may fire now.
const activeRules = `enabled AND org_id IS NOT NULL AND cardinality(channel_ids) > 0 AND (muted_until IS NULL OR muted_until <= now())`

var levelRank = map[string]int{"debug": 0, "info": 1, "warning": 2, "error": 3, "fatal": 4}

// sql renders f as a condition over errors.events e joined with errors.issues i.
func (f *alertFilters) sql(a *args) string {
	var c []string
	if f.Environment != "" {
		c = append(c, "e.environment = "+a.add(f.Environment))
	}
	if f.MinLevel != "" {
		c = append(c, "array_position(ARRAY['debug','info','warning','error','fatal'], e.level) >= "+a.add(levelRank[f.MinLevel]+1)+"::int")
	}
	switch f.Release {
	case "":
	case "latest":
		// ponytail: scans the project's releases; an index on (project_id, first_seen) if projects get thousands.
		c = append(c, `e.release = (SELECT r.version FROM errors.releases r WHERE r.project_id = e.project_id
			ORDER BY r.first_seen DESC, r.version DESC LIMIT 1)`)
	default:
		c = append(c, "e.release = "+a.add(f.Release))
	}
	for _, t := range f.Tags {
		if t.Value == "" {
			c = append(c, "EXISTS (SELECT 1 FROM jsonb_array_elements(e.data->'tags') t WHERE t->>0 = "+a.add(t.Key)+")")
		} else {
			b, _ := json.Marshal([][2]string{{t.Key, t.Value}})
			c = append(c, "e.data->'tags' @> "+a.add(string(b))+"::jsonb")
		}
	}
	if f.Contains != "" {
		p := a.add(db.Contains(f.Contains))
		c = append(c, "(i.title ILIKE "+p+" OR i.culprit ILIKE "+p+" OR e.data->>'message' ILIKE "+p+")")
	}
	if f.IssueType != "" {
		c = append(c, "i.type = "+a.add(f.IssueType))
	}
	switch f.Assigned {
	case "assigned":
		c = append(c, "i.assignee_id IS NOT NULL")
	case "unassigned":
		c = append(c, "i.assignee_id IS NULL")
	}
	if len(c) == 0 {
		return "true"
	}
	return "(" + strings.Join(c, " AND ") + ")"
}

// userKeySQL identifies an event's user like userKey (id, email, username, IP), as text: for ranges
// with events older than their user_key column.
const userKeySQL = `CASE
	WHEN coalesce(e.data->'user'->>'id', '') <> '' THEN 'id:' || (e.data->'user'->>'id')
	WHEN coalesce(e.data->'user'->>'email', '') <> '' THEN 'email:' || (e.data->'user'->>'email')
	WHEN coalesce(e.data->'user'->>'username', '') <> '' THEN 'username:' || (e.data->'user'->>'username')
	WHEN coalesce(e.data->'user'->>'ip_address', '') <> '' THEN 'ip:' || (e.data->'user'->>'ip_address') END`

// maxUserScan bounds the events read for a unique-users count.
const maxUserScan = 20000

// issueInfo is what triggers and notifications need of an issue.
type issueInfo struct {
	ID, Title, Culprit, Type, Level, Status string
	Number                                  int64
	RegressedAt                             *time.Time // last automatic reopen (resolved -> unresolved by an event)
	FirstSeen, LastSeen                     time.Time
	EventCount, UserCount                   int64
	LastRelease                             string
	AssigneeID                              *string
	ProjectID                               string
}

const issueInfoCols = `i.id::text, i.title, i.culprit, i.type, i.level, i.status, i.number,
	CASE WHEN i.auto_reopened THEN i.status_changed_at END,
	i.first_seen, i.last_seen, i.event_count, i.user_count, i.last_release, i.assignee_id::text, i.project_id::text`

// ingestAlert is the stored event as alert evaluation sees it.
type ingestAlert struct {
	issueID, eventRowID string
	prev, prevRelease   string // issue status and last release before the event ("" for a new issue)
	reopen              string // why the event returned the issue to unresolved, "" if it did not (ingest_store.go)
	ev                  *Event
}

// firing is a rule that fired, to be notified after the commit.
type firing struct {
	rule  alertRule
	trig  trigger
	issue *issueInfo // nil for aggregate triggers and feedback
	fb    *Feedback  // the feedback trigger's report
	ev    *Event     // the triggering event (per-event triggers)
	count int64      // the measured value (events, users) when the trigger counts
	prev  int64      // spike: the previous window
	org   kernel.Org
	proj  *kernel.Project
	projs []kernel.Project // aggregate triggers: the projects counted
}

// evalAlerts runs inside the ingest transaction, in a savepoint: a failure is logged and rolled
// back without losing the event. It returns the firings to deliver after the commit.
func (m *Module) evalAlerts(ctx context.Context, tx pgx.Tx, in ingestAlert) []firing {
	sp, err := tx.Begin(ctx)
	if err != nil {
		m.deps.Log.Error("evaluate alerts", "issue", in.issueID, "err", err)
		return nil
	}
	fired, err := m.eval(ctx, sp, in)
	if err == nil {
		err = sp.Commit(ctx)
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		m.deps.Log.Error("evaluate alerts", "issue", in.issueID, "err", err)
		return nil
	}
	return fired
}

func (m *Module) eval(ctx context.Context, tx pgx.Tx, in ingestAlert) ([]firing, error) {
	org, proj := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	// ponytail: one indexed query per event; cache rules per org if ingestion gets hot.
	rows, _ := tx.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE org_id = $1 AND `+activeRules+`
		AND (cardinality(project_ids) = 0 OR $2::uuid = ANY(project_ids))
		AND (rule_cooldown_minutes = 0 OR last_fired_at IS NULL OR last_fired_at <= now() - make_interval(mins => rule_cooldown_minutes))
		ORDER BY id`, org.ID, proj.ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return nil, fmt.Errorf("load rules: %w", err)
	}
	var iss *issueInfo
	type cand struct {
		rule  alertRule
		trigs []trigger
	}
	var cands []cand
	for _, r := range rules {
		var ts []trigger
		for _, t := range r.Triggers {
			if !perEvent(t.Type) {
				continue
			}
			if iss == nil {
				rows, _ := tx.Query(ctx, `SELECT `+issueInfoCols+` FROM errors.issues i WHERE i.id = $1`, in.issueID)
				i, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[issueInfo])
				if err != nil {
					return nil, fmt.Errorf("load issue: %w", err)
				}
				iss = &i
			}
			if t.cheapMatch(in, iss) {
				ts = append(ts, t)
			}
		}
		if len(ts) > 0 {
			cands = append(cands, cand{r, ts})
		}
	}
	if len(cands) == 0 {
		return nil, nil
	}

	// All candidate rules' filters against the stored event, in one query.
	var a args
	evRef := a.add(in.eventRowID)
	conds := make([]string, len(cands))
	for i, c := range cands {
		conds[i] = c.rule.Filters.sql(&a)
	}
	var pass []bool
	if err := tx.QueryRow(ctx, `SELECT ARRAY[`+strings.Join(conds, ", ")+`] FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
		WHERE e.id = `+evRef, a...).Scan(&pass); err != nil {
		return nil, fmt.Errorf("match filters: %w", err)
	}

	var fired []firing
	for i, c := range cands {
		if !pass[i] {
			continue
		}
		r := c.rule
		var cooling bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM errors.alert_state WHERE rule_id = $1 AND issue_id = $2
			AND fired_at > now() - make_interval(mins => $3))`, r.ID, in.issueID, r.IssueCooldown).Scan(&cooling); err != nil {
			return nil, fmt.Errorf("check cooldown: %w", err)
		}
		if cooling {
			continue
		}
		f := firing{rule: r, issue: iss, ev: in.ev, org: org, proj: &proj}
		ok := false
		for _, t := range c.trigs {
			if ok, f.count, err = holds(ctx, tx, t, &r, in, proj.ID); err != nil {
				return nil, err
			}
			if ok {
				f.trig = t
				break
			}
		}
		if !ok {
			continue
		}
		claimed, err := claimIssue(ctx, tx, &r, in.issueID, 0)
		if err != nil {
			return nil, err
		}
		if claimed {
			fired = append(fired, f)
		}
	}
	return fired, nil
}

// cheapMatch rules a trigger out without a query where possible.
func (t trigger) cheapMatch(in ingestAlert, iss *issueInfo) bool {
	// Still ignored, or still resolved (resolved in a release the event predates): quiet except escalating.
	ignored := in.prev == "ignored" && in.reopen == ""
	quiet := ignored || in.prev == "resolved" && in.reopen == ""
	switch t.Type {
	case trigNew:
		return in.prev == ""
	case trigRegression:
		// Reopened by the event, or back from ignored because its ignore condition held.
		return in.reopen != ""
	case trigEscalating:
		recent := iss.RegressedAt != nil && time.Since(*iss.RegressedAt) < time.Duration(t.Minutes)*time.Minute
		return (ignored || recent) && iss.EventCount > int64(t.Count)
	case trigNewRelease:
		return !quiet && in.ev.Release != "" && in.ev.Release != in.prevRelease
	case trigFrequency:
		return !quiet && iss.EventCount > int64(t.Count)
	case trigUsers:
		return !quiet && iss.UserCount > int64(t.Count)
	}
	return false
}

// holds checks a per-event trigger that passed cheapMatch, with bounded index-backed counts.
func holds(ctx context.Context, tx pgx.Tx, t trigger, r *alertRule, in ingestAlert, projectID string) (bool, int64, error) {
	var n int64
	switch t.Type {
	case trigNew, trigRegression:
		return true, 0, nil
	case trigNewRelease:
		var first bool
		err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM errors.events WHERE project_id = $1 AND release = $2 AND issue_id = $3 AND id <> $4)`,
			projectID, in.ev.Release, in.issueID, in.eventRowID).Scan(&first)
		return first, 0, err
	case trigFrequency, trigEscalating:
		// Reads at most Count+1 matching index entries (events_issue_idx); timestamp is the SDK clock, clamped.
		// ponytail: rescans the window on every event until the threshold is met or the issue cools down;
		// per-minute counters if very hot issues with high thresholds make this measurable.
		a := args{in.issueID, t.Minutes, t.Count + 1}
		err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
			WHERE e.issue_id = $1 AND e.timestamp > now() - make_interval(mins => $2) AND `+r.Filters.sql(&a)+` LIMIT $3) x`, a...).Scan(&n)
		return n > int64(t.Count), n, err
	case trigUsers:
		a := args{in.issueID, t.Minutes, maxUserScan}
		err := tx.QueryRow(ctx, `SELECT count(DISTINCT user_key) FROM (SELECT e.user_key FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
			WHERE e.issue_id = $1 AND e.timestamp > now() - make_interval(mins => $2) AND `+r.Filters.sql(&a)+`
			ORDER BY e.timestamp DESC LIMIT $3) x`, a...).Scan(&n)
		return n > int64(t.Count), n, err
	}
	return false, 0, nil
}

// execer is a pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// claimIssue records that r fires now for an issue, unless the issue or the rule is cooling down;
// minIssue raises the issue cooldown (reminders). Atomic, so concurrent ingests and ticks cannot
// fire twice. A rule claim refused after a granted issue claim (a race with another firing of the
// rule) only delays that issue's next alert.
func claimIssue(ctx context.Context, db execer, r *alertRule, issueID string, minIssue int) (bool, error) {
	tag, err := db.Exec(ctx, `INSERT INTO errors.alert_state (rule_id, issue_id, fired_at) VALUES ($1, $2, now())
		ON CONFLICT (rule_id, issue_id) DO UPDATE SET fired_at = now()
		WHERE errors.alert_state.fired_at <= now() - make_interval(mins => $3)`, r.ID, issueID, max(r.IssueCooldown, minIssue))
	if err != nil {
		return false, fmt.Errorf("claim issue cooldown: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	return claimRule(ctx, db, r, "", 0)
}

// claimRule records that r fires now, unless the rule is cooling down or, for an aggregate trigger
// (trig, else ""), that trigger fired within its window.
func claimRule(ctx context.Context, db execer, r *alertRule, trig string, window int) (bool, error) {
	tag, err := db.Exec(ctx, `UPDATE errors.alert_rules SET last_fired_at = now(),
			trigger_fired = CASE WHEN $2 = '' THEN trigger_fired ELSE trigger_fired || jsonb_build_object($2::text, now()) END
		WHERE id = $1 AND (last_fired_at IS NULL OR last_fired_at <= now() - make_interval(mins => rule_cooldown_minutes))
			AND (trigger_fired->>$2 IS NULL OR (trigger_fired->>$2)::timestamptz <= now() - make_interval(mins => $3))`,
		r.ID, trig, window)
	if err != nil {
		return false, fmt.Errorf("claim rule cooldown: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// --- notifications ---

var triggerTitle = map[string]string{
	trigNew: "New issue", trigRegression: "Regression", trigEscalating: "Escalating issue", trigNewRelease: "Issue in a new release",
	trigFrequency: "Frequent issue", trigUsers: "Issue affecting users", trigVolume: "Error volume", trigSpike: "Error spike",
	trigReminder: "Unresolved issue", trigFeedback: "User feedback",
}

// describe is one sentence about what a trigger watches.
func (t trigger) describe() string {
	switch t.Type {
	case trigNew:
		return "A new issue is created"
	case trigRegression:
		return "A resolved issue gets a new event, or an ignored issue comes back"
	case trigEscalating:
		return fmt.Sprintf("An ignored or regressed issue gets more than %d events in %d min", t.Count, t.Minutes)
	case trigNewRelease:
		return "An issue appears in a release for the first time"
	case trigFrequency:
		return fmt.Sprintf("An issue gets more than %d events in %d min", t.Count, t.Minutes)
	case trigUsers:
		return fmt.Sprintf("An issue affects more than %d users in %d min", t.Count, t.Minutes)
	case trigVolume:
		return fmt.Sprintf("More than %d events in %d min across matching issues", t.Count, t.Minutes)
	case trigSpike:
		return fmt.Sprintf("Events in %d min reach %sx the previous %d min (at least %d)", t.Minutes, strconv.FormatFloat(t.Factor, 'f', -1, 64), t.Minutes, t.Count)
	case trigReminder:
		return fmt.Sprintf("An issue stays unresolved for more than %d h with ongoing events", t.Hours)
	case trigFeedback:
		return "A user sends feedback"
	}
	return t.Type
}

func levelSeverity(level string) kernel.Severity {
	switch level {
	case "fatal":
		return kernel.SeverityCritical
	case "error":
		return kernel.SeverityError
	case "warning":
		return kernel.SeverityWarning
	}
	return kernel.SeverityInfo
}

func (m *Module) dashURL(path string) string {
	if m.baseURL == "" {
		return ""
	}
	return m.baseURL + path
}

// notification renders f channel-independently; core/notify formats it per channel type.
func (m *Module) notification(f *firing) kernel.Notification {
	r, t := &f.rule, f.trig
	data := map[string]any{"rule": map[string]any{"id": r.ID, "name": r.Name}, "trigger": t}
	n := kernel.Notification{Source: "errors", Event: "issue." + t.Type, Project: f.proj}
	if f.fb != nil {
		return m.feedbackNotification(f, n, data)
	}
	if f.issue == nil { // volume, spike
		n.Event = "errors." + t.Type
		n.Severity = kernel.SeverityWarning
		slugs := make([]string, len(f.projs))
		q := ""
		for i, p := range f.projs {
			slugs[i] = p.Slug
			if len(f.projs) == 1 {
				q = "?project=" + p.Slug
			}
		}
		if t.Type == trigVolume {
			n.Title = fmt.Sprintf("%s: %d events in %d min (%s)", triggerTitle[t.Type], f.count, t.Minutes, r.Name)
		} else {
			n.Title = fmt.Sprintf("%s: %d events in %d min, %d before (%s)", triggerTitle[t.Type], f.count, t.Minutes, f.prev, r.Name)
		}
		n.Body = t.describe() + "."
		n.URL = m.dashURL("/" + f.org.Slug + "/errors/events" + q)
		n.Fields = [][2]string{{"Rule", r.Name}, {"Projects", strings.Join(slugs, ", ")}, {"Events", strconv.FormatInt(f.count, 10)}}
		if t.Type == trigSpike {
			n.Fields = append(n.Fields, [2]string{"Previous window", strconv.FormatInt(f.prev, 10)})
		}
		data["count"], data["previous"], data["projects"] = f.count, f.prev, slugs
		n.Data = data
		n.DedupKey = "errors:" + r.ID
		return n
	}
	i := f.issue
	sid := shortID(f.proj.Slug, i.Number)
	n.Severity = levelSeverity(i.Level)
	n.Title = triggerTitle[t.Type] + " " + sid + ": " + i.Title
	env, release := "", ""
	if f.ev != nil {
		env, release = f.ev.Environment, f.ev.Release
	}
	if t.Type == trigNewRelease {
		n.Title = "Issue in release " + release + " " + sid + ": " + i.Title
	}
	n.Body = i.Culprit
	if t.Type != trigNew && t.Type != trigRegression {
		n.Body = strings.TrimSpace(i.Culprit + "\n" + t.describe() + ".")
	}
	n.URL = m.dashURL("/" + f.org.Slug + "/errors/issues/" + sid)
	n.Fields = [][2]string{{"Rule", r.Name}, {"Level", i.Level}, {"Environment", env}, {"Release", release},
		{"Events", strconv.FormatInt(i.EventCount, 10)}, {"Users", strconv.FormatInt(i.UserCount, 10)}}
	if f.count > 0 {
		n.Fields = append(n.Fields, [2]string{"In window", strconv.FormatInt(f.count, 10)})
	}
	data["issue"] = map[string]any{"shortId": sid, "number": i.Number, "title": i.Title, "culprit": i.Culprit, "type": i.Type, "level": i.Level,
		"status": i.Status, "url": n.URL, "firstSeen": i.FirstSeen, "lastSeen": i.LastSeen, "eventCount": i.EventCount, "userCount": i.UserCount}
	if f.ev != nil {
		data["event"] = map[string]any{"eventId": f.ev.EventID, "environment": env, "release": release, "level": f.ev.Level}
	}
	if f.count > 0 {
		data["count"] = f.count
	}
	n.Data = data
	n.DedupKey = "errors:" + r.ID + ":" + i.ID
	return n
}

// feedbackNotification renders the feedback trigger's notification.
func (m *Module) feedbackNotification(f *firing, n kernel.Notification, data map[string]any) kernel.Notification {
	fb := f.fb
	n.Event, n.Severity = "feedback.received", kernel.SeverityInfo
	n.Title = "User feedback from " + cmp.Or(fb.Name, fb.Email, "an anonymous user") + ": " + cut(firstLine(fb.Comments), 80)
	n.Body = cut(fb.Comments, 500)
	n.URL = m.dashURL("/" + f.org.Slug + "/errors/feedback?project=" + url.QueryEscape(f.proj.Slug) + "&feedback=" + fb.ID)
	from := fb.Name
	if fb.Email != "" {
		from = strings.TrimSpace(from + " <" + fb.Email + ">")
	}
	n.Fields = [][2]string{{"Rule", f.rule.Name}, {"From", from}, {"Page", fb.URL}, {"Source", fb.Source}}
	d := map[string]any{"id": fb.ID, "name": fb.Name, "email": fb.Email, "comments": fb.Comments, "url": fb.URL, "source": fb.Source, "eventId": fb.EventID}
	if fb.IssueNumber != nil {
		sid := shortID(f.proj.Slug, *fb.IssueNumber)
		issueURL := m.dashURL("/" + f.org.Slug + "/errors/issues/" + sid)
		n.Fields = append(n.Fields, [2]string{"Issue", sid + ": " + deref(fb.IssueTitle)})
		d["issue"] = map[string]any{"shortId": sid, "title": deref(fb.IssueTitle), "url": issueURL}
	}
	data["feedback"] = d
	n.Data = data
	n.DedupKey = "errors:" + f.rule.ID + ":feedback:" + fb.ID
	return n
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// notifyFeedback fires the org's active rules with the feedback trigger that cover the report's
// project. Called after the insert; failures are logged, the report stays.
func (m *Module) notifyFeedback(ctx context.Context, id string) {
	org, proj := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE org_id = $1 AND `+activeRules+`
		AND triggers @> '[{"type":"feedback"}]' AND (cardinality(project_ids) = 0 OR $2::uuid = ANY(project_ids)) ORDER BY id`, org.ID, proj.ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil || len(rules) == 0 {
		if err != nil {
			m.deps.Log.Error("feedback alerts", "project", proj.ID, "err", err)
		}
		return
	}
	var a args
	list, err := m.feedbackRows(ctx, feedbackSQL+"WHERE f.id = "+a.add(id), a)
	if err != nil || len(list) != 1 {
		m.deps.Log.Error("feedback alerts: load feedback", "feedback", id, "err", err)
		return
	}
	var fired []firing
	for _, r := range rules {
		ok, err := claimRule(ctx, m.deps.Pool, &r, "", 0)
		if err != nil {
			m.deps.Log.Error("feedback alerts", "rule", r.ID, "err", err)
			continue
		}
		if ok {
			fired = append(fired, firing{rule: r, trig: trigger{Type: trigFeedback}, fb: &list[0], org: org, proj: &proj})
		}
	}
	m.deliver(ctx, fired)
}

// deliver notifies the channels of each firing and runs its actions. Called after the commit.
func (m *Module) deliver(ctx context.Context, fired []firing) {
	for i := range fired {
		f := &fired[i]
		if err := m.deps.Notify.Notify(ctx, f.org, f.rule.ChannelIDs, m.notification(f)); err != nil {
			m.deps.Log.Error("notify alert", "rule", f.rule.ID, "err", err)
		}
		if f.issue != nil && f.rule.AssignTo != nil && f.issue.AssigneeID == nil {
			m.assign(ctx, f.org, *f.proj, f.issue.ID, *f.rule.AssignTo)
		}
	}
}

// assign is the rule action "assign to": only unassigned issues, only to someone who can see the project.
func (m *Module) assign(ctx context.Context, org kernel.Org, p kernel.Project, issueID, userID string) {
	ok, err := m.canSeeIn(ctx, org, p, userID)
	if err == nil && ok {
		_, err = m.deps.Pool.Exec(ctx, `UPDATE errors.issues SET assignee_id = $1 WHERE id = $2 AND assignee_id IS NULL`, userID, issueID)
	}
	if err != nil {
		m.deps.Log.Error("alert assign", "issue", issueID, "err", err)
	}
}

// --- legacy webhook targets (before notification channels) ---

type legacyTarget struct {
	Type string `json:"type"` // slack | discord | teams | googlechat | generic (now "Generic webhook")
	Host string `json:"host"`
	URL  string `json:"url"` // sealed
}

// openLegacy decrypts a webhook URL sealed by the old alert rules (key "pulseward/errors/webhook-url").
func openLegacy(sealed string) (string, error) {
	master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	if err != nil || len(master) != 32 {
		return "", stderrors.New("PULSEWARD_SECRET_KEY is not set")
	}
	h := hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/errors/webhook-url"))
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(h.Sum(nil))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(b) < gcm.NonceSize() {
		return "", stderrors.New("sealed URL too short")
	}
	plain, err := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	return string(plain), err
}
