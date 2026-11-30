// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Issue actions: status and assignment, one issue or many (bulk), and bulk delete.
//
//	PATCH  /issues/{issue} IssueUpdate           -> {issue: Issue}        errors.issues.manage
//	PATCH  /issues {issues, ...IssueUpdate}      -> {updated: n}          errors.issues.manage
//	DELETE /issues?issues=WEB-1,API-2            -> {deleted: n}          errors.settings.manage
//	PATCH  /issues?all=true&<list filter> {...IssueUpdate}, DELETE /issues?all=true&<list filter>
//	       act on the issues matching the list's filter (status, level, q, env, project) instead of
//	       short IDs: at most maxBulkFilter (10000) per request, the most recently seen first
//
// IssueUpdate is {status?, statusDetails?, assignee?}: assignee is a user ID or "me", "" unassigns,
// absent keeps it. The assignee must be able to see the issue's project (errors.overview.view).
// statusDetails (Sentry's names) qualifies the status, at most one condition:
//
//	resolved: {inNextRelease: true}       only events of a release first seen after now reopen it
//	          {inRelease: "<version>"|"latest"}  only events of a release first seen after that one
//	          (latest: the project's newest release, "resolve in current release"); without details
//	          any new event reopens it
//	ignored:  {ignoreCount: n}            until n more events
//	          {ignoreUserCount: n}        until n more affected users
//	          {ignoreDuration: minutes} or {ignoreUntil: RFC 3339 time}
//	          {ignoreUntilEscalating: true}  until more events in an hour than twice the busiest
//	          hour of the week before (at least 10); without details ignored forever
//
// Each status change is recorded in the issue's activity (IssueDetail.activity). A bulk call takes
// 1 to 100 short IDs, possibly of several projects, or all=true and the list filter; unknown
// ones and those in projects where the user lacks the route's permission are skipped. Deletes are audited (errors.issue.deleted per
// issue); triage is not.

const maxBulk = 100

type issueUpdate struct {
	Status        *string        `json:"status"`
	StatusDetails *statusDetails `json:"statusDetails"`
	Assignee      *string        `json:"assignee"`
}

// statusDetails is the request's status qualifier and, in Issue responses, the active condition
// (ignoreCount and ignoreUserCount then count what is left; ignoreDuration becomes ignoreUntil).
type statusDetails struct {
	InNextRelease         bool       `json:"inNextRelease,omitempty"`
	InRelease             string     `json:"inRelease,omitempty"`
	IgnoreCount           *int64     `json:"ignoreCount,omitempty"`
	IgnoreUserCount       *int64     `json:"ignoreUserCount,omitempty"`
	IgnoreDuration        *int64     `json:"ignoreDuration,omitempty"`
	IgnoreUntil           *time.Time `json:"ignoreUntil,omitempty"`
	IgnoreUntilEscalating bool       `json:"ignoreUntilEscalating,omitempty"`
}

// details is the response form of the issue's condition.
func (i *Issue) details() statusDetails {
	var d statusDetails
	switch i.Resolution {
	case "next_release":
		d.InNextRelease = true
	case "release":
		d.InRelease = i.ResolutionRelease
	}
	d.IgnoreCount, d.IgnoreUserCount, d.IgnoreUntil, d.IgnoreUntilEscalating = i.IgnoreEventsLeft, i.IgnoreUsersLeft, i.IgnoreUntil, i.IgnoreEscalating
	return d
}

// statusSet is an update's status columns for one project.
type statusSet struct {
	resolution, release string
	after, until        *time.Time
	events, users       *int64
	escalating          bool
	data                statusDetails // the activity entry's details
}

const maxIgnore = 1_000_000_000

// checkDetails validates the shape of d for status (project independent).
func checkDetails(status *string, d *statusDetails) string {
	if d == nil {
		return ""
	}
	resolve := d.InNextRelease || d.InRelease != ""
	n := 0
	for _, set := range []bool{d.InNextRelease, d.InRelease != "", d.IgnoreCount != nil, d.IgnoreUserCount != nil, d.IgnoreDuration != nil,
		d.IgnoreUntil != nil, d.IgnoreUntilEscalating} {
		if set {
			n++
		}
	}
	switch {
	case n == 0:
		return ""
	case status == nil:
		return "needs a status"
	case n > 1:
		return "may hold one condition only"
	case resolve && *status != "resolved":
		return "inNextRelease and inRelease need status resolved"
	case !resolve && *status != "ignored":
		return "ignore conditions need status ignored"
	case len(d.InRelease) > 200:
		return "inRelease is too long"
	case d.IgnoreCount != nil && (*d.IgnoreCount < 1 || *d.IgnoreCount > maxIgnore),
		d.IgnoreUserCount != nil && (*d.IgnoreUserCount < 1 || *d.IgnoreUserCount > maxIgnore):
		return "counts must be between 1 and 1000000000"
	case d.IgnoreDuration != nil && (*d.IgnoreDuration < 1 || *d.IgnoreDuration > 366*24*60):
		return "ignoreDuration must be 1 to 527040 minutes"
	case d.IgnoreUntil != nil && !d.IgnoreUntil.After(time.Now()):
		return "ignoreUntil must be in the future"
	}
	return ""
}

// statusFor turns u's status details into project p's columns; a missing release is a message.
func (m *Module) statusFor(ctx context.Context, p kernel.Project, u issueUpdate) (statusSet, string, error) {
	var s statusSet
	d := u.StatusDetails
	if u.Status == nil || d == nil {
		return s, "", nil
	}
	now := time.Now().UTC()
	switch {
	case d.InNextRelease:
		// Only events with a release reopen it: without any, the issue would stay resolved forever.
		var any bool
		if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM errors.releases WHERE project_id = $1)`, p.ID).Scan(&any); err != nil {
			return s, "", fmt.Errorf("find release: %w", err)
		}
		if !any {
			return s, "project " + p.Slug + " has no release yet: send a release with your events first", nil
		}
		s.resolution, s.after = "next_release", &now
		s.data.InNextRelease = true
	case d.InRelease != "":
		q, a := `SELECT version, first_seen FROM errors.releases WHERE project_id = $1`, []any{p.ID}
		if d.InRelease != "latest" {
			q, a = q+" AND version = $2", append(a, d.InRelease)
		}
		var seen time.Time
		err := m.deps.Pool.QueryRow(ctx, q+" ORDER BY first_seen DESC, version DESC LIMIT 1", a...).Scan(&s.release, &seen)
		if stderrors.Is(err, pgx.ErrNoRows) {
			if d.InRelease == "latest" {
				return s, "project " + p.Slug + " has no release yet", nil
			}
			return s, "release " + d.InRelease + " does not exist in project " + p.Slug, nil
		}
		if err != nil {
			return s, "", fmt.Errorf("find release: %w", err)
		}
		s.resolution, s.after = "release", &seen
		s.data.InRelease = s.release
	case d.IgnoreCount != nil:
		s.events, s.data.IgnoreCount = d.IgnoreCount, d.IgnoreCount
	case d.IgnoreUserCount != nil:
		s.users, s.data.IgnoreUserCount = d.IgnoreUserCount, d.IgnoreUserCount
	case d.IgnoreDuration != nil:
		t := now.Add(time.Duration(*d.IgnoreDuration) * time.Minute)
		s.until, s.data.IgnoreUntil = &t, &t
	case d.IgnoreUntil != nil:
		t := d.IgnoreUntil.UTC()
		s.until, s.data.IgnoreUntil = &t, &t
	case d.IgnoreUntilEscalating:
		s.escalating, s.data.IgnoreUntilEscalating = true, true
	}
	return s, "", nil
}

func (m *Module) registerIssueActions(r *kernel.Router) {
	r.OrgWide("PATCH", "/issues/{issue}", "errors.issues.manage", inIssue(m.updateIssue))
	r.OrgWide("PATCH", "/issues", "errors.issues.manage", m.bulkUpdate)
	r.OrgWide("DELETE", "/issues", "errors.settings.manage", m.bulkDelete)
}

// people returns the users with the given IDs as Persons. Users who can no longer see project p
// come back as Former, without name or avatar.
// ponytail: one permission check per distinct user; a kernel batch check if pages show many people.
func (m *Module) people(ctx context.Context, p kernel.Project, ids []string) (map[string]kernel.Person, error) {
	out := map[string]kernel.Person{}
	var visible []string
	for _, id := range ids {
		if _, done := out[id]; done {
			continue
		}
		out[id] = kernel.Person{ID: id, Former: true}
		ok, err := m.canSee(ctx, p, id)
		if err != nil {
			return nil, err
		}
		if ok {
			visible = append(visible, id)
		}
	}
	if len(visible) == 0 || m.dir == nil {
		return out, nil
	}
	users, err := m.dir.Users(ctx, visible)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	for _, id := range visible {
		if u, ok := users[id]; ok {
			out[id] = kernel.Person{ID: id, Name: cmp.Or(u.Name, "Unnamed member"), AvatarURL: u.AvatarURL}
		}
	}
	return out, nil
}

// canSee reports whether user id may see project p's issues.
func (m *Module) canSee(ctx context.Context, p kernel.Project, id string) (bool, error) {
	return m.canSeeIn(ctx, kernel.OrgFrom(ctx), p, id)
}

// canSeeIn is canSee outside a request (background alerts).
func (m *Module) canSeeIn(ctx context.Context, org kernel.Org, p kernel.Project, id string) (bool, error) {
	if m.tenancy == nil || !uuidExactRe.MatchString(id) {
		return false, nil
	}
	ok, err := m.tenancy.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, "errors.overview.view", org, &p)
	if err != nil && !stderrors.Is(err, kernel.ErrTwoFactorRequired) {
		return false, fmt.Errorf("check access: %w", err)
	}
	return ok, nil
}

// validate checks u for issues of project p (resolving assignee "me"), adds per-field messages to
// bad and returns the project's status columns.
func (m *Module) validate(ctx context.Context, p kernel.Project, u issueUpdate, bad map[string]string) (statusSet, error) {
	if u.Status == nil && u.Assignee == nil {
		bad["status"] = "set status or assignee"
	}
	if u.Status != nil && !slices.Contains(statuses, *u.Status) {
		bad["status"] = "must be unresolved, resolved or ignored"
	}
	if msg := checkDetails(u.Status, u.StatusDetails); msg != "" {
		bad["statusDetails"] = msg
	}
	var set statusSet
	if len(bad) == 0 && p.ID != "" {
		var msg string
		var err error
		if set, msg, err = m.statusFor(ctx, p, u); err != nil {
			return set, err
		}
		if msg != "" {
			bad["statusDetails"] = msg
		}
	}
	if u.Assignee == nil || *u.Assignee == "" {
		return set, nil
	}
	if *u.Assignee == "me" {
		pr, _ := kernel.PrincipalFrom(ctx)
		*u.Assignee = pr.UserID
	}
	ok, err := m.canSee(ctx, p, *u.Assignee)
	if err != nil {
		return set, err
	}
	if !ok {
		bad["assignee"] = "must be a member who can see the project " + p.Slug
	}
	return set, nil
}

// apply updates project p's issues with the given numbers and returns how many exist and how many
// got a different assignee.
// Triage (status, assignee) is not audited: the issue row records who changed the status last and
// its activity lists every status change.
func (m *Module) apply(ctx context.Context, p kernel.Project, numbers []int64, u issueUpdate, s statusSet) (n, reassigned int64, err error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	// The same status without conditions, before and after, is a no-op: status_changed_* stay and
	// no activity is recorded. ignore_events/users count from the issue's current totals.
	// ponytail: until escalating scans the issue's last week of events once per issue; bounded by maxBulk.
	err = m.deps.Pool.QueryRow(ctx, `WITH u AS (UPDATE errors.issues i SET
			status = COALESCE($3::text, status),
			resolution = CASE WHEN $3::text IS NULL THEN resolution ELSE $6 END,
			resolution_release = CASE WHEN $3::text IS NULL THEN resolution_release ELSE $7 END,
			resolved_after = CASE WHEN $3::text IS NULL THEN resolved_after ELSE $8::timestamptz END,
			ignore_until = CASE WHEN $3::text IS NULL THEN ignore_until ELSE $9::timestamptz END,
			ignore_events = CASE WHEN $3::text IS NULL THEN ignore_events ELSE event_count + $10::bigint END,
			ignore_users = CASE WHEN $3::text IS NULL THEN ignore_users ELSE user_count + $11::bigint END,
			ignore_rate = CASE WHEN $3::text IS NULL THEN ignore_rate WHEN $12::bool THEN GREATEST(10, 2 * COALESCE((
				SELECT max(c) FROM (SELECT count(*) AS c FROM errors.events e WHERE e.issue_id = i.id
					AND e.timestamp > now() - interval '7 days' GROUP BY date_trunc('hour', e.timestamp)) h), 0)) END,
			status_changed_at = CASE WHEN $3::text IS NOT NULL AND (status <> $3::text OR $13::bool OR resolution <> ''
				OR num_nonnulls(ignore_until, ignore_events, ignore_users, ignore_rate) > 0) THEN now() ELSE status_changed_at END,
			status_changed_by = CASE WHEN $3::text IS NOT NULL AND (status <> $3::text OR $13::bool OR resolution <> ''
				OR num_nonnulls(ignore_until, ignore_events, ignore_users, ignore_rate) > 0) THEN $4::uuid ELSE status_changed_by END,
			auto_reopened = auto_reopened AND NOT ($3::text IS NOT NULL AND (status <> $3::text OR $13::bool OR resolution <> ''
				OR num_nonnulls(ignore_until, ignore_events, ignore_users, ignore_rate) > 0)),
			assignee_id = CASE WHEN $5::text IS NULL THEN assignee_id ELSE NULLIF($5::text, '')::uuid END
		WHERE project_id = $1 AND number = ANY($2)
		RETURNING i.id, i.status, old.status_changed_at IS DISTINCT FROM i.status_changed_at AS changed,
			old.assignee_id IS DISTINCT FROM i.assignee_id AS reassigned),
		a AS (INSERT INTO errors.issue_activity (issue_id, user_id, kind, data)
			SELECT id, $4::uuid, status, $14::jsonb FROM u WHERE changed)
		SELECT count(*), count(*) FILTER (WHERE reassigned) FROM u`,
		p.ID, numbers, u.Status, pr.UserID, u.Assignee,
		s.resolution, s.release, s.after, s.until, s.events, s.users, s.escalating, s.data != (statusDetails{}), s.data).Scan(&n, &reassigned)
	if err != nil {
		return 0, 0, fmt.Errorf("update issues: %w", err)
	}
	return n, reassigned, nil
}

func (m *Module) updateIssue(w http.ResponseWriter, r *http.Request) error {
	n, ok := issueNumber(r)
	if !ok {
		return errIssueNotFound
	}
	var u issueUpdate
	if err := kernel.DecodeJSON(w, r, &u); err != nil {
		return err
	}
	bad := map[string]string{}
	p := project(r.Context())
	set, err := m.validate(r.Context(), p, u, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	prev := m.assigneeOf(r.Context(), p, n)
	if _, _, err := m.apply(r.Context(), p, []int64{n}, u, set); err != nil {
		return err
	}
	iss, err := m.loadIssue(r)
	if err != nil {
		return err
	}
	m.notifyAssigned(r.Context(), p, iss, prev)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"issue": iss})
	return nil
}

func checkIssues(ids []string, bad map[string]string) {
	if len(ids) == 0 || len(ids) > maxBulk {
		bad["issues"] = fmt.Sprintf("must list 1 to %d issues", maxBulk)
	}
}

// bulkTargets returns the issues a bulk call names by project: the short IDs ids, or with
// ?all=true those matching the list filter (issueFilter), at most maxBulkFilter.
func (m *Module) bulkTargets(r *http.Request, ids []string, bad map[string]string) (map[kernel.Project][]int64, error) {
	ctx := r.Context()
	if r.URL.Query().Get("all") != "true" {
		checkIssues(ids, bad)
		return resolveShortIDs(ctx, ids), nil
	}
	var a args
	sql := "SELECT i.project_id::text, i.number FROM " + filterFrom(&a, r.URL.Query().Get("env")) + issueFilter(r, &a, bad)
	if len(bad) > 0 {
		return nil, nil
	}
	qctx, cancel := context.WithTimeout(ctx, listTimeout) // frame terms walk unindexed, as in the list
	defer cancel()
	rows, _ := m.deps.Pool.Query(qctx, sql+fmt.Sprintf(" ORDER BY i.last_seen DESC, i.id DESC LIMIT %d", maxBulkFilter), a...)
	out := map[kernel.Project][]int64{}
	var pid string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&pid, &n}, func() error {
		p := projectByID(ctx, pid)
		out[p] = append(out[p], n)
		return nil
	}); err != nil {
		if qctx.Err() == context.DeadlineExceeded {
			return nil, errListTooSlow
		}
		return nil, fmt.Errorf("match issues: %w", err)
	}
	return out, nil
}

func (m *Module) bulkUpdate(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Issues []string `json:"issues"`
		issueUpdate
	}
	if err := kernel.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	ctx := r.Context()
	bad := map[string]string{}
	byProject, err := m.bulkTargets(r, body.Issues, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if len(byProject) == 0 && body.Status != nil { // nothing to update, still answer a bad status
		if _, err := m.validate(ctx, kernel.Project{}, issueUpdate{Status: body.Status, StatusDetails: body.StatusDetails}, bad); err != nil {
			return err
		}
	}
	sets := map[kernel.Project]statusSet{}
	for p := range byProject { // resolves assignee "me" in place
		set, err := m.validate(ctx, p, body.issueUpdate, bad)
		if err != nil {
			return err
		}
		sets[p] = set
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var n int64
	assigned := map[kernel.Project]int64{} // newly assigned issues per project
	for p, numbers := range byProject {
		for chunk := range slices.Chunk(numbers, maxBulk) { // apply's per-issue work stays bounded per statement
			c, ra, err := m.apply(ctx, p, chunk, body.issueUpdate, sets[p])
			if err != nil {
				return err
			}
			n += c
			if ra > 0 {
				assigned[p] += ra
			}
		}
	}
	if body.Assignee != nil && *body.Assignee != "" {
		m.notifyBulkAssigned(ctx, *body.Assignee, assigned)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"updated": n})
	return nil
}

func (m *Module) bulkDelete(w http.ResponseWriter, r *http.Request) error {
	var ids []string
	if q := r.URL.Query().Get("issues"); q != "" {
		ids = strings.Split(q, ",")
	}
	bad := map[string]string{}
	byProject, err := m.bulkTargets(r, ids, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	var deleted []kernel.AuditEvent
	for p, numbers := range byProject {
		// ponytail: one statement cascades all events of up to 100 issues; batch if huge issues make it slow.
		for chunk := range slices.Chunk(numbers, maxBulk) {
			done := len(deleted)
			rows, _ := m.deps.Pool.Query(ctx, `DELETE FROM errors.issues WHERE project_id = $1 AND number = ANY($2) RETURNING id::text, number, title`,
				p.ID, chunk)
			var id, title string
			var n int64
			if _, err := pgx.ForEachRow(rows, []any{&id, &n, &title}, func() error {
				deleted = append(deleted, kernel.AuditEvent{Action: "errors.issue.deleted", OrgID: p.OrgID, ProjectID: p.ID,
					TargetType: "issue", TargetID: id, Meta: map[string]any{"number": n, "title": title}})
				return nil
			}); err != nil {
				for _, d := range deleted[:done] { // earlier chunks are gone: they stay audited
					m.deps.Audit.Record(ctx, d)
				}
				return fmt.Errorf("delete issues: %w", err)
			}
		}
	}
	for _, d := range deleted {
		m.deps.Audit.Record(ctx, d)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deleted": len(deleted)})
	return nil
}

// runUnignore returns issues ignored until a time that has passed to unresolved, every minute
// (an event after that time does it at ingest too). No alert: nothing happened to the issue.
func (m *Module) runUnignore(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, err := m.unignoreExpired(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("unignore issues", "err", err)
		}
	}
}

func (m *Module) unignoreExpired(ctx context.Context) (int64, error) {
	var n int64
	err := m.deps.Pool.QueryRow(ctx, `WITH u AS (UPDATE errors.issues SET status = 'unresolved', status_changed_at = now(),
			status_changed_by = NULL, auto_reopened = true, `+clearStatusDetails+`
		WHERE status = 'ignored' AND ignore_until <= now() RETURNING id),
		a AS (INSERT INTO errors.issue_activity (issue_id, kind, data) SELECT id, 'unignored', '{"reason":"until"}' FROM u)
		SELECT count(*) FROM u`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("unignore expired: %w", err)
	}
	return n, nil
}
