// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Incidents and maintenance windows, org-wide.
//
//	GET    /incidents?status=open|resolved&monitor=&kind=&assignee=me|none|<id>&ack=true|false&before= -> {incidents, open, nextCursor}
//	       (200 per page, newest first; before = a nextCursor)    uptime.monitors.view
//	GET    /incidents/{id}                    -> {incident, timeline}            uptime.monitors.view
//	PATCH  /incidents/{id}     {assignee?, acknowledged?} -> {incident}          uptime.incidents.manage (triage, not audited)
//	GET    /maintenance                       -> {windows}                       uptime.monitors.view
//	POST   /maintenance        WindowInput    -> 201 {window}                    uptime.maintenance.manage, audit uptime.maintenance.created
//	PUT    /maintenance/{id}   WindowInput    -> {window}                        audit uptime.maintenance.updated
//	DELETE /maintenance/{id}                  -> 204                             audit uptime.maintenance.deleted
func (m *Module) registerMoreAPI(r *kernel.Router) {
	const view, manage = "uptime.monitors.view", "uptime.maintenance.manage"
	r.OrgWide("GET", "/incidents", view, m.listIncidents)
	r.OrgWide("GET", "/incidents/{id}", view, m.getIncident)
	r.OrgWide("PATCH", "/incidents/{id}", "uptime.incidents.manage", m.updateIncident)
	r.OrgWide("GET", "/maintenance", view, m.listWindows)
	r.OrgWide("POST", "/maintenance", manage, m.saveWindow)
	r.OrgWide("PUT", "/maintenance/{id}", manage, m.saveWindow)
	r.OrgWide("DELETE", "/maintenance/{id}", manage, m.deleteWindow)
}

type incidentJSON struct {
	ID          string         `json:"id"`
	Project     string         `json:"project"`
	MonitorID   string         `json:"monitorId"`
	MonitorName string         `json:"monitorName"`
	MonitorType string         `json:"monitorType"`
	Kind        string         `json:"kind"` // down | degraded
	Cause       string         `json:"cause"`
	StartedAt   time.Time      `json:"startedAt"`
	ResolvedAt  *time.Time     `json:"resolvedAt"`
	DurationS   int            `json:"durationSeconds"` // until now while open
	AssigneeID  *string        `json:"-"`
	Assignee    *kernel.Person `json:"assignee" db:"-"`
	// Acknowledged: someone took note; reminders stop until it is resolved or unacknowledged.
	AcknowledgedAt   *time.Time     `json:"acknowledgedAt"`
	AcknowledgedByID *string        `json:"-"`
	AcknowledgedBy   *kernel.Person `json:"acknowledgedBy" db:"-"` // null when that user was deleted
	projectID        string
}

const incidentCols = `i.id::text, i.project_id::text, i.monitor_id::text, m.name, m.type, i.kind, i.cause, i.started_at, i.resolved_at,
	extract(epoch FROM coalesce(i.resolved_at, now()) - i.started_at)::int, i.assignee_id::text, i.acknowledged_at, i.acknowledged_by::text`

const incidentPage = 200

func (m *Module) queryIncidents(ctx context.Context, where string, args ...any) ([]incidentJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+incidentCols+` FROM uptime.incidents i JOIN uptime.monitors m ON m.id = i.monitor_id
		WHERE i.project_id = ANY($1)`+where+` ORDER BY i.started_at DESC, i.id DESC LIMIT `+strconv.Itoa(incidentPage), append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[incidentJSON])
	if err != nil {
		return nil, fmt.Errorf("list incidents: %w", err)
	}
	slugs := kernel.ProjectSlugs(ctx)
	for i := range list {
		list[i].projectID = list[i].Project
		list[i].Project = slugs[list[i].Project]
	}
	return list, m.decorateAssignees(ctx, list)
}

// canSee reports whether user may see incidents of the project (assignees must).
func (m *Module) canSee(ctx context.Context, user, projectID string) (bool, error) {
	org := kernel.OrgFrom(ctx)
	ok, err := m.tenancy.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: user}, "uptime.monitors.view", org, &kernel.Project{ID: projectID, OrgID: org.ID})
	if err != nil && !errors.Is(err, kernel.ErrTwoFactorRequired) {
		return false, fmt.Errorf("assignee access: %w", err)
	}
	return ok, nil
}

// decorateAssignees resolves assignees and acknowledgers to people; one who lost access shows as a
// former member.
func (m *Module) decorateAssignees(ctx context.Context, list []incidentJSON) error {
	var ids []string
	for _, inc := range list {
		for _, id := range []*string{inc.AssigneeID, inc.AcknowledgedByID} {
			if id != nil && !slices.Contains(ids, *id) {
				ids = append(ids, *id)
			}
		}
	}
	if len(ids) == 0 || m.dir == nil || m.tenancy == nil {
		return nil
	}
	users, err := m.dir.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("assignees: %w", err)
	}
	person := func(id, projectID string) (*kernel.Person, error) {
		u, ok := users[id]
		p := &kernel.Person{ID: id, Former: !ok}
		if ok {
			can, err := m.canSee(ctx, u.ID, projectID)
			if err != nil {
				return nil, err
			}
			if can {
				p.Name, p.AvatarURL = u.Name, u.AvatarURL
			} else {
				p.Former = true
			}
		}
		return p, nil
	}
	for i := range list {
		inc := &list[i]
		if inc.AssigneeID != nil {
			if inc.Assignee, err = person(*inc.AssigneeID, inc.projectID); err != nil {
				return err
			}
		}
		if inc.AcknowledgedByID != nil {
			if inc.AcknowledgedBy, err = person(*inc.AcknowledgedByID, inc.projectID); err != nil {
				return err
			}
		}
	}
	return nil
}

// updateIncident sets or clears an open incident's assignee ("me", a user ID, "" unassigns; display
// only: alerts and reminders go on as before; a resolved incident answers 422) and acknowledges an open incident (true: reminders
// stop until it is resolved; the first acknowledger is kept) or takes that back (false: reminders
// resume, the next one when the remind interval since the last alert has passed).
func (m *Module) updateIncident(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Incident not found.")
	}
	var in struct {
		Assignee     *string `json:"assignee"`
		Acknowledged *bool   `json:"acknowledged"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Assignee == nil && in.Acknowledged == nil {
		return kernel.Invalid(map[string]string{"assignee": "send assignee (a user ID, \"me\" or \"\" to unassign) or acknowledged (true or false)"})
	}
	list, err := m.queryIncidents(ctx, " AND i.id = $2", id)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Incident not found.")
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	var a string
	if in.Assignee != nil {
		if a = *in.Assignee; a == "me" {
			a = pr.UserID
		}
		if a != "" {
			ok := uuidRe.MatchString(a) && m.tenancy != nil
			if ok {
				if ok, err = m.canSee(ctx, a, list[0].projectID); err != nil {
					return err
				}
			}
			if !ok {
				return kernel.Invalid(map[string]string{"assignee": "must be a member who can see this project"})
			}
		}
	}
	// Open incidents only (checked in the UPDATEs, so one resolved meanwhile is not touched), in one
	// transaction so a 422 changes nothing. The first acknowledger stays when someone acknowledges again.
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if in.Acknowledged != nil {
			tag, err := tx.Exec(ctx, `UPDATE uptime.incidents SET
				acknowledged_by = CASE WHEN NOT $2 THEN NULL WHEN acknowledged_at IS NULL THEN NULLIF($3, '')::uuid ELSE acknowledged_by END,
				acknowledged_at = CASE WHEN $2 THEN coalesce(acknowledged_at, now()) END
				WHERE id = $1 AND resolved_at IS NULL`, id, *in.Acknowledged, pr.UserID)
			if err != nil {
				return fmt.Errorf("acknowledge incident: %w", err)
			}
			if tag.RowsAffected() == 0 {
				return kernel.Invalid(map[string]string{"acknowledged": "the incident is resolved: only open incidents can be acknowledged or unacknowledged"})
			}
		}
		if in.Assignee != nil {
			tag, err := tx.Exec(ctx, `UPDATE uptime.incidents SET assignee_id = NULLIF($2, '')::uuid WHERE id = $1 AND resolved_at IS NULL`, id, a)
			if err != nil {
				return fmt.Errorf("assign incident: %w", err)
			}
			if tag.RowsAffected() == 0 {
				return kernel.Invalid(map[string]string{"assignee": "the incident is resolved: only open incidents can be assigned or unassigned"})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if in.Assignee != nil {
		m.notifyAssigned(ctx, list[0], a)
	}
	if list, err = m.queryIncidents(ctx, " AND i.id = $2", id); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"incident": list[0]})
	return nil
}

func (m *Module) listIncidents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	where, args := "", []any{}
	switch q.Get("status") {
	case "":
	case "open":
		where += " AND i.resolved_at IS NULL"
	case "resolved":
		where += " AND i.resolved_at IS NOT NULL"
	default:
		return kernel.Invalid(map[string]string{"status": "must be open or resolved"})
	}
	if id := q.Get("monitor"); id != "" {
		if !uuidRe.MatchString(id) {
			return kernel.Invalid(map[string]string{"monitor": "must be a monitor ID"})
		}
		args = append(args, id)
		where += fmt.Sprintf(" AND i.monitor_id = $%d", len(args)+1)
	}
	if k := q.Get("kind"); k != "" {
		args = append(args, k)
		where += fmt.Sprintf(" AND i.kind = $%d", len(args)+1)
	}
	switch q.Get("ack") {
	case "":
	case "true":
		where += " AND i.acknowledged_at IS NOT NULL"
	case "false":
		where += " AND i.acknowledged_at IS NULL"
	default:
		return kernel.Invalid(map[string]string{"ack": "must be true or false"})
	}
	switch a := q.Get("assignee"); {
	case a == "":
	case a == "none":
		where += " AND i.assignee_id IS NULL"
	case a == "me" || uuidRe.MatchString(a):
		if a == "me" {
			pr, _ := kernel.PrincipalFrom(ctx)
			a = pr.UserID
		}
		args = append(args, a)
		where += fmt.Sprintf(" AND i.assignee_id = $%d", len(args)+1)
	default:
		return kernel.Invalid(map[string]string{"assignee": "must be me, none or a user ID"})
	}
	if c := q.Get("before"); c != "" {
		ts, id, _ := strings.Cut(c, "_")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil || !uuidRe.MatchString(id) {
			return kernel.Invalid(map[string]string{"before": "must be a cursor from nextCursor"})
		}
		args = append(args, t, id)
		where += fmt.Sprintf(" AND (i.started_at, i.id) < ($%d, $%d::uuid)", len(args), len(args)+1)
	}
	list, err := m.queryIncidents(ctx, where, args...)
	if err != nil {
		return err
	}
	var next *string
	if len(list) == incidentPage {
		last := list[len(list)-1]
		c := last.StartedAt.UTC().Format(time.RFC3339Nano) + "_" + last.ID
		next = &c
	}
	var open int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.incidents WHERE project_id = ANY($1) AND resolved_at IS NULL`,
		kernel.ProjectIDs(ctx)).Scan(&open); err != nil {
		return fmt.Errorf("count incidents: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"incidents": nonNil(list), "open": open, "nextCursor": next})
	return nil
}

type timelineEntry struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`   // started | check | alert | acknowledged | resolved
	Status  string    `json:"status"` // check: down | degraded | up; alert: sent | failed | pending
	Title   string    `json:"title"`
	Message string    `json:"message"`
}

func (m *Module) getIncident(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Incident not found.")
	}
	list, err := m.queryIncidents(ctx, " AND i.id = $2", id)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Incident not found.")
	}
	inc := list[0]
	tl := []timelineEntry{{Time: inc.StartedAt, Type: "started", Status: inc.Kind, Title: "Monitor " + inc.Kind, Message: inc.Cause}}
	end := time.Now()
	if inc.ResolvedAt != nil {
		end = *inc.ResolvedAt
	}
	// Problem checks during the incident (at most 100).
	rows, _ := m.deps.Pool.Query(ctx, `(SELECT checked_at, status, coalesce(message, '') FROM uptime.check_results
			WHERE monitor_id = $1 AND checked_at > $2 AND checked_at <= $3 AND status <> 1 ORDER BY checked_at LIMIT 100)`,
		inc.MonitorID, inc.StartedAt, end)
	for rows.Next() {
		var e timelineEntry
		var s int
		if err := rows.Scan(&e.Time, &s, &e.Message); err != nil {
			rows.Close()
			return fmt.Errorf("scan checks: %w", err)
		}
		e.Type, e.Status, e.Title = "check", statusCode[s], "Check "+statusCode[s]
		tl = append(tl, e)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("incident checks: %w", err)
	}
	var notified, lastNotified *time.Time
	var reminders int
	var recovery bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT notified_at, last_notified_at, reminders, recovery_notified FROM uptime.incidents WHERE id = $1`,
		inc.ID).Scan(&notified, &lastNotified, &reminders, &recovery); err != nil {
		return fmt.Errorf("incident alerts: %w", err)
	}
	if notified != nil {
		tl = append(tl, timelineEntry{Time: *notified, Type: "alert", Status: "sent", Title: "Alert sent", Message: "To the project's notification channels"})
	}
	if reminders > 0 && lastNotified != nil {
		tl = append(tl, timelineEntry{Time: *lastNotified, Type: "alert", Status: "sent", Title: fmt.Sprintf("%d reminders sent", reminders), Message: "The latest at this time"})
	}
	if inc.AcknowledgedAt != nil {
		e := timelineEntry{Time: *inc.AcknowledgedAt, Type: "acknowledged", Title: "Acknowledged", Message: "Reminders stopped"}
		if p := inc.AcknowledgedBy; p != nil && p.Name != "" {
			e.Title = "Acknowledged by " + p.Name
		}
		tl = append(tl, e)
	}
	if recovery && inc.ResolvedAt != nil {
		tl = append(tl, timelineEntry{Time: *inc.ResolvedAt, Type: "alert", Status: "sent", Title: "Recovery alert sent"})
	}
	if inc.ResolvedAt != nil {
		tl = append(tl, timelineEntry{Time: *inc.ResolvedAt, Type: "resolved", Status: "up", Title: "Resolved",
			Message: fmt.Sprintf("After %s", (time.Duration(inc.DurationS) * time.Second).String())})
	}
	slices.SortStableFunc(tl, func(a, b timelineEntry) int { return a.Time.Compare(b.Time) })
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"incident": inc, "timeline": tl})
	return nil
}

type windowJSON struct {
	ID              string     `json:"id"`
	Project         string     `json:"project"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	Mode            string     `json:"mode"` // once | recurring | manual
	StartsAt        time.Time  `json:"startsAt"`
	EndsAt          *time.Time `json:"endsAt"` // null = no end (recurring, manual)
	Cron            string     `json:"cron"`   // recurring
	Timezone        string     `json:"timezone"`
	DurationMinutes int        `json:"durationMinutes"`
	MonitorIDs      []string   `json:"monitorIds"` // empty = every monitor of the project
	Active          bool       `json:"active"`
	NextStart       *time.Time `json:"nextStart"` // the current or next occurrence; null = none left
	NextEnd         *time.Time `json:"nextEnd"`
}

// noEnd is stored as ends_at of windows without an end.
var noEnd = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

const windowCols = `id::text, project_id::text, title, description, mode, starts_at, ends_at, cron, timezone, duration_minutes, monitor_ids::text[],
	coalesce(occ_start <= now() AND occ_end > now(), false), occ_start, CASE WHEN occ_end < '9999-01-01' THEN occ_end END`

func (m *Module) loadWindows(ctx context.Context, where string, args ...any) ([]windowJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+windowCols+` FROM uptime.maintenance_windows WHERE project_id = ANY($1)`+where+
		` ORDER BY coalesce(occ_end < now(), true), occ_start, starts_at DESC LIMIT 200`, append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[windowJSON])
	if err != nil {
		return nil, fmt.Errorf("list windows: %w", err)
	}
	slugs := kernel.ProjectSlugs(ctx)
	for i := range list {
		list[i].Project = slugs[list[i].Project]
		if list[i].EndsAt != nil && list[i].EndsAt.Year() == 9999 {
			list[i].EndsAt = nil
		}
	}
	return list, nil
}

func (m *Module) listWindows(w http.ResponseWriter, r *http.Request) error {
	list, err := m.loadWindows(r.Context(), "")
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"windows": nonNil(list)})
	return nil
}

type windowInput struct {
	Project         string     `json:"project"` // create only
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	Mode            string     `json:"mode"` // "" = once
	StartsAt        time.Time  `json:"startsAt"`
	EndsAt          *time.Time `json:"endsAt"`
	Cron            string     `json:"cron"`
	Timezone        string     `json:"timezone"`
	DurationMinutes int        `json:"durationMinutes"`
	Active          bool       `json:"active"` // manual: switched on
	MonitorIDs      []string   `json:"monitorIds"`
}

var errWindowMissing = kernel.Errorf(http.StatusNotFound, "not_found", "Maintenance window not found.")

// occurrence returns the occurrence of a recurring window that is active at t, else the next one,
// or zero times when none starts before until. Occurrences start at the cron times in tz (a time
// skipped by a DST change is skipped) and last dur.
func occurrence(expr, tz string, dur time.Duration, from, until, t time.Time) (time.Time, time.Time) {
	c, err := parseCron(expr)
	loc, lerr := time.LoadLocation(tz)
	if err != nil || lerr != nil {
		return time.Time{}, time.Time{}
	}
	after := t.Add(-dur)
	if after.Before(from) {
		after = from.Add(-time.Minute)
	}
	n := c.next(after.In(loc))
	if n.IsZero() || !n.Before(until) {
		return time.Time{}, time.Time{}
	}
	return n, n.Add(dur)
}

// windowOccurrence is the occ_start/occ_end to store for a window (nil = none).
func windowOccurrence(in windowInput, now time.Time) (*time.Time, *time.Time) {
	switch in.Mode {
	case "manual":
		if !in.Active {
			return nil, nil
		}
		end := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
		return &now, &end
	case "recurring":
		s, e := occurrence(in.Cron, in.Timezone, time.Duration(in.DurationMinutes)*time.Minute, in.StartsAt, *in.EndsAt, now)
		if s.IsZero() {
			return nil, nil
		}
		return &s, &e
	}
	return &in.StartsAt, in.EndsAt
}

// refreshOccurrences moves recurring windows whose occurrence ended to their next one (housekeeping,
// every minute: a back-to-back next occurrence may start up to a minute late).
func (m *Module) refreshOccurrences(ctx context.Context, tx pgx.Tx, now time.Time) error {
	rows, _ := tx.Query(ctx, `SELECT id::text, cron, timezone, duration_minutes, starts_at, ends_at FROM uptime.maintenance_windows
		WHERE mode = 'recurring' AND ends_at > $1 AND (occ_end IS NULL OR occ_end <= $1)`, now)
	type due struct {
		id, cron, tz string
		dur          int
		from, until  time.Time
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.id, &d.cron, &d.tz, &d.dur, &d.from, &d.until)
	})
	if err != nil {
		return fmt.Errorf("due windows: %w", err)
	}
	for _, d := range list {
		var s, e *time.Time
		if a, b := occurrence(d.cron, d.tz, time.Duration(d.dur)*time.Minute, d.from, d.until, now); !a.IsZero() {
			s, e = &a, &b
		}
		if _, err := tx.Exec(ctx, `UPDATE uptime.maintenance_windows SET occ_start = $2, occ_end = $3 WHERE id = $1`, d.id, s, e); err != nil {
			return fmt.Errorf("refresh window: %w", err)
		}
	}
	return nil
}

func (m *Module) saveWindow(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var cur *windowJSON
	var projectID string
	if id := r.PathValue("id"); id != "" {
		if !uuidRe.MatchString(id) {
			return errWindowMissing
		}
		list, err := m.loadWindows(ctx, " AND id = $2", id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return errWindowMissing
		}
		cur = &list[0]
	}
	var in windowInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	now := time.Now()
	in.Title, in.Cron = strings.TrimSpace(in.Title), strings.TrimSpace(in.Cron)
	checkName(bad, "title", in.Title, 200)
	if len(in.Description) > 2000 {
		bad["description"] = "must be at most 2000 characters"
	}
	in.Mode = cmp(in.Mode, "once")
	switch in.Mode {
	case "once":
		in.Cron, in.Timezone, in.DurationMinutes = "", "UTC", 0
		if in.StartsAt.IsZero() {
			bad["startsAt"] = "is required"
		}
		switch {
		case in.EndsAt == nil || in.EndsAt.IsZero():
			bad["endsAt"] = "is required"
		case !in.EndsAt.After(in.StartsAt):
			bad["endsAt"] = "must be after the start"
		case in.EndsAt.Sub(in.StartsAt) > 31*24*time.Hour:
			bad["endsAt"] = "a window can last at most 31 days"
		}
	case "recurring":
		if _, err := parseCron(in.Cron); err != nil {
			bad["cron"] = err.Error()
		}
		in.Timezone = cmp(strings.TrimSpace(in.Timezone), "UTC")
		if _, err := time.LoadLocation(in.Timezone); err != nil || len(in.Timezone) > 64 {
			bad["timezone"] = "must be an IANA time zone such as Europe/Vienna"
		}
		checkRange(bad, "durationMinutes", in.DurationMinutes, 1, 7*1440, "must be between 1 minute and 7 days")
		if in.StartsAt.IsZero() {
			in.StartsAt = now
		}
		if in.EndsAt == nil || in.EndsAt.IsZero() {
			in.EndsAt = &noEnd
		} else if !in.EndsAt.After(in.StartsAt) {
			bad["endsAt"] = "must be after the start"
		}
	case "manual":
		in.Cron, in.Timezone, in.DurationMinutes, in.StartsAt, in.EndsAt = "", "UTC", 0, now, &noEnd
	default:
		bad["mode"] = "must be once, recurring or manual"
	}
	if cur == nil {
		projectID = pickProject(ctx, in.Project, bad).ID
	} else {
		for _, p := range kernel.ProjectsFrom(ctx) {
			if p.Slug == cur.Project {
				projectID = p.ID
			}
		}
	}
	if len(in.MonitorIDs) > 200 {
		bad["monitorIds"] = "at most 200 monitors"
	}
	in.MonitorIDs = nonNil(in.MonitorIDs)
	for _, id := range in.MonitorIDs {
		if !uuidRe.MatchString(id) {
			bad["monitorIds"] = "must be monitor IDs"
			break
		}
	}
	if len(bad) == 0 && len(in.MonitorIDs) > 0 && projectID != "" {
		var n int
		if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.monitors WHERE project_id = $1 AND id = ANY($2)`, projectID, in.MonitorIDs).Scan(&n); err != nil {
			return fmt.Errorf("check monitors: %w", err)
		}
		if n != len(slices.Compact(slices.Sorted(slices.Values(in.MonitorIDs)))) {
			bad["monitorIds"] = "must be monitors of the window's project"
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	occStart, occEnd := windowOccurrence(in, now)
	if in.Mode == "manual" && cur != nil && cur.Mode == "manual" && cur.Active && in.Active {
		occStart = cur.NextStart // switched on earlier: keep its start
	}
	var id string
	var err error
	if cur == nil {
		err = m.deps.Pool.QueryRow(ctx, `INSERT INTO uptime.maintenance_windows (project_id, title, starts_at, ends_at, monitor_ids, mode, cron, timezone,
				duration_minutes, description, occ_start, occ_end)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id::text`, projectID, in.Title, in.StartsAt, in.EndsAt, in.MonitorIDs,
			in.Mode, in.Cron, in.Timezone, in.DurationMinutes, in.Description, occStart, occEnd).Scan(&id)
	} else {
		id = cur.ID
		_, err = m.deps.Pool.Exec(ctx, `UPDATE uptime.maintenance_windows SET title = $3, starts_at = $4, ends_at = $5, monitor_ids = $6, mode = $7,
				cron = $8, timezone = $9, duration_minutes = $10, description = $11, occ_start = $12, occ_end = $13
			WHERE id = $1 AND project_id = $2`, id, projectID, in.Title, in.StartsAt, in.EndsAt, in.MonitorIDs, in.Mode, in.Cron, in.Timezone,
			in.DurationMinutes, in.Description, occStart, occEnd)
	}
	if err != nil {
		return fmt.Errorf("save window: %w", err)
	}
	action, status := "uptime.maintenance.updated", http.StatusOK
	if cur == nil {
		action, status = "uptime.maintenance.created", http.StatusCreated
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID,
		TargetType: "uptime_maintenance", TargetID: id, Meta: map[string]any{"title": in.Title, "mode": in.Mode, "startsAt": in.StartsAt,
			"cron": in.Cron, "active": in.Active, "monitors": len(in.MonitorIDs)}})
	if cur == nil && in.Mode != "manual" {
		m.mailMaintenance(ctx, projectID, in.Title, in.MonitorIDs, occStart, occEnd)
	}
	list, err := m.loadWindows(ctx, " AND id = $2", id)
	if err != nil || len(list) == 0 {
		return errors.Join(err, errWindowMissing)
	}
	kernel.WriteJSON(w, status, map[string]any{"window": list[0]})
	return nil
}

func (m *Module) deleteWindow(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return errWindowMissing
	}
	var projectID, title string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM uptime.maintenance_windows WHERE id = $1 AND project_id = ANY($2) RETURNING project_id::text, title`,
		id, kernel.ProjectIDs(ctx)).Scan(&projectID, &title)
	if errors.Is(err, pgx.ErrNoRows) {
		return errWindowMissing
	}
	if err != nil {
		return fmt.Errorf("delete window: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.maintenance.deleted", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID,
		TargetType: "uptime_maintenance", TargetID: id, Meta: map[string]any{"title": title}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
