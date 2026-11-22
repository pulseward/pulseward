package uptime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Incidents and maintenance windows, org-wide.
//
//	GET    /incidents?status=open|resolved&monitor=&kind= -> {incidents, open}    uptime.monitors.view
//	GET    /incidents/{id}                    -> {incident, timeline}            uptime.monitors.view
//	GET    /maintenance                       -> {windows}                       uptime.monitors.view
//	POST   /maintenance        WindowInput    -> 201 {window}                    uptime.maintenance.manage, audit uptime.maintenance.created
//	PUT    /maintenance/{id}   WindowInput    -> {window}                        audit uptime.maintenance.updated
//	DELETE /maintenance/{id}                  -> 204                             audit uptime.maintenance.deleted
func (m *Module) registerMoreAPI(r *kernel.Router) {
	const view, manage = "uptime.monitors.view", "uptime.maintenance.manage"
	r.OrgWide("GET", "/incidents", view, m.listIncidents)
	r.OrgWide("GET", "/incidents/{id}", view, m.getIncident)
	r.OrgWide("GET", "/maintenance", view, m.listWindows)
	r.OrgWide("POST", "/maintenance", manage, m.saveWindow)
	r.OrgWide("PUT", "/maintenance/{id}", manage, m.saveWindow)
	r.OrgWide("DELETE", "/maintenance/{id}", manage, m.deleteWindow)
}

type incidentJSON struct {
	ID          string     `json:"id"`
	Project     string     `json:"project"`
	MonitorID   string     `json:"monitorId"`
	MonitorName string     `json:"monitorName"`
	MonitorType string     `json:"monitorType"`
	Kind        string     `json:"kind"` // down | degraded
	Cause       string     `json:"cause"`
	StartedAt   time.Time  `json:"startedAt"`
	ResolvedAt  *time.Time `json:"resolvedAt"`
	DurationS   int        `json:"durationSeconds"` // until now while open
}

const incidentCols = `i.id::text, i.project_id::text, i.monitor_id::text, m.name, m.type, i.kind, i.cause, i.started_at, i.resolved_at,
	extract(epoch FROM coalesce(i.resolved_at, now()) - i.started_at)::int`

func (m *Module) queryIncidents(ctx context.Context, where string, args ...any) ([]incidentJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+incidentCols+` FROM uptime.incidents i JOIN uptime.monitors m ON m.id = i.monitor_id
		WHERE i.project_id = ANY($1)`+where+` ORDER BY i.started_at DESC LIMIT 200`, append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[incidentJSON])
	if err != nil {
		return nil, fmt.Errorf("list incidents: %w", err)
	}
	slugs := projectSlugs(ctx)
	for i := range list {
		list[i].Project = slugs[list[i].Project]
	}
	return list, nil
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
	list, err := m.queryIncidents(ctx, where, args...)
	if err != nil {
		return err
	}
	var open int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.incidents WHERE project_id = ANY($1) AND resolved_at IS NULL`,
		kernel.ProjectIDs(ctx)).Scan(&open); err != nil {
		return fmt.Errorf("count incidents: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"incidents": nonNil(list), "open": open})
	return nil
}

type timelineEntry struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`   // started | check | alert | resolved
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
	ID         string    `json:"id"`
	Project    string    `json:"project"`
	Title      string    `json:"title"`
	StartsAt   time.Time `json:"startsAt"`
	EndsAt     time.Time `json:"endsAt"`
	MonitorIDs []string  `json:"monitorIds"` // empty = every monitor of the project
	Active     bool      `json:"active"`
}

const windowCols = `id::text, project_id::text, title, starts_at, ends_at, monitor_ids::text[], starts_at <= now() AND ends_at > now()`

func (m *Module) loadWindows(ctx context.Context, where string, args ...any) ([]windowJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+windowCols+` FROM uptime.maintenance_windows WHERE project_id = ANY($1)`+where+
		` ORDER BY ends_at < now(), starts_at DESC LIMIT 200`, append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[windowJSON])
	if err != nil {
		return nil, fmt.Errorf("list windows: %w", err)
	}
	slugs := projectSlugs(ctx)
	for i := range list {
		list[i].Project = slugs[list[i].Project]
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
	Project    string    `json:"project"` // create only
	Title      string    `json:"title"`
	StartsAt   time.Time `json:"startsAt"`
	EndsAt     time.Time `json:"endsAt"`
	MonitorIDs []string  `json:"monitorIds"`
}

var errWindowMissing = kernel.Errorf(http.StatusNotFound, "not_found", "Maintenance window not found.")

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
	in.Title = strings.TrimSpace(in.Title)
	checkName(bad, "title", in.Title, 200)
	if in.StartsAt.IsZero() {
		bad["startsAt"] = "is required"
	}
	if in.EndsAt.IsZero() {
		bad["endsAt"] = "is required"
	} else if !in.EndsAt.After(in.StartsAt) {
		bad["endsAt"] = "must be after the start"
	} else if in.EndsAt.Sub(in.StartsAt) > 31*24*time.Hour {
		bad["endsAt"] = "a window can last at most 31 days"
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
	var id string
	var err error
	if cur == nil {
		err = m.deps.Pool.QueryRow(ctx, `INSERT INTO uptime.maintenance_windows (project_id, title, starts_at, ends_at, monitor_ids)
			VALUES ($1, $2, $3, $4, $5) RETURNING id::text`, projectID, in.Title, in.StartsAt, in.EndsAt, in.MonitorIDs).Scan(&id)
	} else {
		id = cur.ID
		_, err = m.deps.Pool.Exec(ctx, `UPDATE uptime.maintenance_windows SET title = $3, starts_at = $4, ends_at = $5, monitor_ids = $6
			WHERE id = $1 AND project_id = $2`, id, projectID, in.Title, in.StartsAt, in.EndsAt, in.MonitorIDs)
	}
	if err != nil {
		return fmt.Errorf("save window: %w", err)
	}
	action, status := "uptime.maintenance.updated", http.StatusOK
	if cur == nil {
		action, status = "uptime.maintenance.created", http.StatusCreated
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID,
		TargetType: "uptime_maintenance", TargetID: id, Meta: map[string]any{"title": in.Title, "startsAt": in.StartsAt, "endsAt": in.EndsAt, "monitors": len(in.MonitorIDs)}})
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
