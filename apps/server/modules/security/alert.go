// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Alerts: a rule per project notifies its channels (the org's notification channels, delivered by
// core/notify through Deps.Notify) of the finding events it selects (alertEvents) at or above its
// minimum severity, noting automatic blocks. A finding spanning several projects notifies the
// matching rules of every project involved, each channel once. Notifications never carry the IP or
// account of the subject, only the link.

var notifySeverity = map[string]kernel.Severity{
	"critical": kernel.SeverityCritical, "high": kernel.SeverityError, "medium": kernel.SeverityWarning,
	"low": kernel.SeverityInfo, "info": kernel.SeverityInfo,
}

// alertEvents are the finding events a rule can select; a new rule gets defaultAlertEvents.
var (
	alertEvents        = []string{"finding.opened", "finding.escalated", "finding.resolved"}
	defaultAlertEvents = []string{"finding.opened", "finding.escalated"}
)

// reopenedEvent is internal to notifyFinding: no rule can select it, it goes out as finding.opened.
const reopenedEvent = "finding.reopened"

func findingURL(org, project, id string) string {
	if b := config.BaseURL(); b != "" {
		return b + "/" + org + "/security/findings/" + id + "?project=" + url.QueryEscape(project)
	}
	return ""
}

// notifyFinding notifies the channels of the matching rules of every project of the finding about
// event (after commit). proj is the finding's project (the one that raised it). Failures are logged.
// Rules with skip_auto_handled are left out while the finding is auto_handled, and notified as opened
// once it is open again (alert_skipped); reopenedEvent checks for only that.
func (m *Module) notifyFinding(ctx context.Context, org kernel.Org, proj kernel.Project, findingID, event string, autoBlocked bool) {
	var f struct {
		Title, Rule, Severity, SubjectKind, Country, ProjectID string
		EventCount                                             int
		Number                                                 int64
		Projects                                               []string
		Status                                                 string
		Skipped                                                bool
	}
	if err := m.deps.Pool.QueryRow(ctx, `SELECT title, rule, severity, subject_kind, country, project_id::text, event_count, number, projects::text[], `+statusSQL+`, alert_skipped
		FROM security.findings WHERE id = $1 AND org_id = $2`, findingID, org.ID).Scan(&f.Title, &f.Rule, &f.Severity, &f.SubjectKind, &f.Country,
		&f.ProjectID, &f.EventCount, &f.Number, &f.Projects, &f.Status, &f.Skipped); err != nil {
		m.deps.Log.Error("security notify: load finding", "finding", findingID, "err", err)
		return
	}
	// The short ID names the raising project; another project's check escalating it (proj) has another slug.
	// ponytail: such an escalation goes out with the UUID only, which is resolved like the short ID.
	ref := findingID
	if f.ProjectID == proj.ID {
		ref = kernel.ShortID(proj.Slug, shortTag, f.Number)
	}
	if !slices.Contains(f.Projects, proj.ID) {
		f.Projects = append(f.Projects, proj.ID)
	}
	reopened := false
	if f.Skipped && f.Status == "open" && event != "finding.resolved" {
		// Claimed, so concurrent checks notify once.
		tag, err := m.deps.Pool.Exec(ctx, `UPDATE security.findings SET alert_skipped = false WHERE id = $1 AND alert_skipped`, findingID)
		if err != nil {
			m.deps.Log.Error("security notify: claim skipped alert", "finding", findingID, "err", err)
			return
		}
		reopened = tag.RowsAffected() == 1
	}
	// The finding's projects all belong to org (events are stored per org), so these rules do too.
	// A channel is skipped when every matching rule with it skips.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT channel, bool_and(skip_auto_handled) FROM security.alert_rules, unnest(channels) AS channel
		WHERE project_id = ANY($1::uuid[]) AND enabled
			AND ($2 = ANY(events) OR ($5 AND skip_auto_handled AND events && ARRAY['finding.opened', 'finding.escalated']))
			AND array_position($3::text[], $4) >= array_position($3::text[], min_severity)
		GROUP BY channel`, f.Projects, event, severities, f.Severity, reopened)
	var channels []string
	var channel string
	var skip, skipped bool
	_, err := pgx.ForEachRow(rows, []any{&channel, &skip}, func() error {
		if skip && f.Status == "auto_handled" {
			skipped = true
		} else {
			channels = append(channels, channel)
		}
		return nil
	})
	if err != nil {
		m.deps.Log.Error("security notify: load rules", "finding", findingID, "err", err)
		return
	}
	if skipped {
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE security.findings SET alert_skipped = true WHERE id = $1`, findingID); err != nil {
			m.deps.Log.Error("security notify: mark skipped alert", "finding", findingID, "err", err)
		}
	}
	if len(channels) == 0 {
		return
	}
	slices.Sort(channels)
	var title, body string
	sev := notifySeverity[f.Severity]
	switch event {
	case "finding.escalated":
		title = f.Title + " escalated to " + f.Severity
		body = fmt.Sprintf("The open finding's severity was raised to %s: rule %s matched %d events for one %s.", f.Severity, f.Rule, f.EventCount, f.SubjectKind)
	case "finding.resolved":
		title, sev = "Resolved: "+f.Title, kernel.SeverityResolved
		body = fmt.Sprintf("The finding of rule %s (%d events for one %s) was resolved.", f.Rule, f.EventCount, f.SubjectKind)
	case reopenedEvent:
		event, title = "finding.opened", f.Title+" is open again"
		body = fmt.Sprintf("The finding was handled automatically, but the %s went on and is no longer blocked: rule %s matched %d events.", f.SubjectKind, f.Rule, f.EventCount)
	default:
		title = f.Title
		body = fmt.Sprintf("Rule %s matched %d events for one %s in %s.", f.Rule, f.EventCount, f.SubjectKind, proj.Slug)
	}
	if autoBlocked {
		body += " The subject was blocked automatically (temporary, revocable)."
	}
	fields := [][2]string{{"Finding", ref}, {"Severity", f.Severity}, {"Rule", f.Rule}, {"Subject", f.SubjectKind}, {"Events", strconv.Itoa(f.EventCount)}}
	if len(f.Projects) > 1 {
		fields = append(fields, [2]string{"Projects", strconv.Itoa(len(f.Projects))})
	}
	if f.Country != "" {
		fields = append(fields, [2]string{"Country", f.Country})
	}
	n := kernel.Notification{Source: "security", Event: event, Severity: sev,
		Title: title, Body: body, URL: findingURL(org.Slug, proj.Slug, ref), Fields: fields, Project: &proj,
		Data: map[string]any{"finding": map[string]any{"id": findingID, "shortId": ref, "title": f.Title, "rule": f.Rule, "severity": f.Severity,
			"subjectKind": f.SubjectKind, "country": f.Country, "eventCount": f.EventCount, "projects": len(f.Projects), "autoBlocked": autoBlocked}},
		DedupKey: "security:finding:" + findingID}
	if err := m.deps.Notify.Notify(ctx, org, channels, n); err != nil {
		m.deps.Log.Error("security notify", "finding", findingID, "err", err)
	}
}

// Alert rule API (security.alerts.manage), per project.
//
//	GET    /alerts/rules                  -> {rules: AlertRule[]}
//	POST   /alerts/rules       RuleInput  -> 201 {rule}     audit security.alert_rule.created
//	PUT    /alerts/rules/{id}  RuleInput  -> {rule}         audit security.alert_rule.updated
//	DELETE /alerts/rules/{id}             -> 204            audit security.alert_rule.deleted
//	POST   /alerts/test {channels}        -> 204            sends a test notification
//
// RuleInput is {name, enabled, minSeverity, events?: [finding.opened | finding.escalated |
// finding.resolved] (default opened and escalated), skipAutoHandled?: bool (default false),
// channels: [channel ID]}.
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "security.alerts.manage"
	r.Project("GET", "/alerts/rules", perm, m.listRules)
	r.Project("POST", "/alerts/rules", perm, m.saveRule)
	r.Project("PUT", "/alerts/rules/{id}", perm, m.saveRule)
	r.Project("DELETE", "/alerts/rules/{id}", perm, m.deleteRule)
	r.Project("POST", "/alerts/test", perm, m.testChannels)
}

type alertRule struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Enabled     bool      `json:"enabled"`
	MinSeverity string    `json:"minSeverity"`
	Events      []string  `json:"events"`
	Channels    []string  `json:"channels"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// SkipAutoHandled: no alert for findings that were handled automatically (status auto_handled).
	SkipAutoHandled bool `json:"skipAutoHandled"`
}

const ruleCols = `id::text, name, enabled, min_severity, events, channels, created_at, updated_at, skip_auto_handled`

func (r *alertRule) meta() map[string]any {
	return map[string]any{"name": r.Name, "enabled": r.Enabled, "minSeverity": r.MinSeverity, "events": r.Events, "channels": r.Channels,
		"skipAutoHandled": r.SkipAutoHandled}
}

var errRuleNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")

// checkChannels validates channel IDs against the org's channels.
func (m *Module) checkChannels(ctx context.Context, ids []string, bad map[string]string) error {
	if len(ids) == 0 {
		bad["channels"] = "choose at least one channel"
		return nil
	}
	if len(ids) > 20 {
		bad["channels"] = "at most 20 channels"
		return nil
	}
	unknown, err := m.deps.Notify.ValidChannels(ctx, kernel.OrgFrom(ctx), ids)
	if err != nil {
		return fmt.Errorf("validate channels: %w", err)
	}
	if len(unknown) > 0 {
		bad["channels"] = "unknown channels: " + strings.Join(unknown, ", ")
	}
	return nil
}

func (m *Module) loadRule(ctx context.Context, id string) (alertRule, error) {
	if !uuidRe.MatchString(id) {
		return alertRule{}, errRuleNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM security.alert_rules WHERE project_id = $1 AND id = $2`, kernel.ProjectFrom(ctx).ID, id)
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errRuleNotFound
	}
	if err != nil {
		return r, fmt.Errorf("load rule: %w", err)
	}
	return r, nil
}

func (m *Module) listRules(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+ruleCols+` FROM security.alert_rules WHERE project_id = $1 ORDER BY name, id`,
		kernel.ProjectFrom(r.Context()).ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": rules})
	return nil
}

func (m *Module) saveRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var cur alertRule
	if id := r.PathValue("id"); id != "" {
		var err error
		if cur, err = m.loadRule(ctx, id); err != nil {
			return err
		}
	}
	var in struct {
		Name        string   `json:"name"`
		Enabled     bool     `json:"enabled"`
		MinSeverity string   `json:"minSeverity"`
		Events      []string `json:"events"`
		Channels    []string `json:"channels"`

		SkipAutoHandled bool `json:"skipAutoHandled"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		bad["name"] = "is required"
	} else if utf8.RuneCountInString(in.Name) > 100 {
		bad["name"] = "must be at most 100 characters"
	}
	if !slices.Contains(severities, in.MinSeverity) {
		bad["minSeverity"] = "must be info, low, medium, high or critical"
	}
	if in.Events == nil {
		in.Events = defaultAlertEvents
	}
	in.Events = slices.Compact(slices.Sorted(slices.Values(in.Events)))
	if len(in.Events) == 0 {
		bad["events"] = "choose at least one event"
	}
	for _, e := range in.Events {
		if !slices.Contains(alertEvents, e) {
			bad["events"] = "must be finding.opened, finding.escalated or finding.resolved"
		}
	}
	in.Channels = slices.Compact(slices.Sorted(slices.Values(in.Channels)))
	if err := m.checkChannels(ctx, in.Channels, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var rows pgx.Rows
	action, status := "security.alert_rule.created", http.StatusCreated
	if cur.ID == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO security.alert_rules (project_id, name, enabled, min_severity, channels, events, skip_auto_handled)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+ruleCols, p.ID, in.Name, in.Enabled, in.MinSeverity, in.Channels, in.Events, in.SkipAutoHandled)
	} else {
		action, status = "security.alert_rule.updated", http.StatusOK
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE security.alert_rules SET name = $2, enabled = $3, min_severity = $4, channels = $5,
			events = $7, skip_auto_handled = $8, updated_at = now() WHERE project_id = $1 AND id = $6 RETURNING `+ruleCols, p.ID, in.Name, in.Enabled, in.MinSeverity, in.Channels, cur.ID, in.Events, in.SkipAutoHandled)
	}
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuleNotFound
	}
	if err != nil {
		return fmt.Errorf("save rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule", TargetID: rule.ID, Meta: rule.meta()})
	kernel.WriteJSON(w, status, map[string]any{"rule": rule})
	return nil
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rule, err := m.loadRule(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM security.alert_rules WHERE project_id = $1 AND id = $2`, p.ID, rule.ID); err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.alert_rule.deleted", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule", TargetID: rule.ID, Meta: rule.meta()})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) testChannels(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		Channels []string `json:"channels"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	if err := m.checkChannels(ctx, in.Channels, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	org, p := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	if err := m.deps.Notify.Notify(ctx, org, in.Channels, kernel.Notification{Source: "security", Event: "test", Severity: kernel.SeverityInfo,
		Title: "Test alert from Pulseward Security", Body: "This is what a security finding alert looks like.", Project: &p,
		Fields: [][2]string{{"Severity", "high"}, {"Rule", "brute_force_account"}}}); err != nil {
		return fmt.Errorf("test notification: %w", err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
