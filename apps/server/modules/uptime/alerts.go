// SPDX-License-Identifier: AGPL-3.0-only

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

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Alerts. Default channels: a project's rule (Project routes, uptime.settings.manage) or, for
// projects without a saved rule, the org's default rule (Org routes, uptime.defaults.manage). The
// rule that applies also decides degraded/recovery alerts and reminders. Each monitor picks a
// notify mode: default (the default channels), add (defaults + its channel_ids), only (just its
// channel_ids) or none (muted). Delivery is core/notify's job (kernel.Notifier skips unknown and
// disabled channels).
//
//	GET  /alerts                   -> {rule}                (project)
//	PUT  /alerts   RuleInput       -> {rule}                audit uptime.alert_rule.updated
//	DELETE /alerts                 -> 204                   (back to the org defaults) audit uptime.alert_rule.deleted
//	POST /alerts/test {channelIds} -> 202                   (a test notification)
//	GET  /alerts/default           -> {rule}                (org) uptime.defaults.manage
//	PUT  /alerts/default RuleInput -> {rule}                audit uptime.default_rule.updated
//
// Events: monitor.down, heartbeat.missed (a heartbeat's deadline passed), monitor.degraded,
// certificate.expiring (a certificate is within the monitor's warning days or expired),
// certificate.changed (another certificate than at the last check; no incident),
// content.changed (a change monitor saw new content; no incident), monitor.up
// (recovery, only for incidents that were alerted) and test. Reminders repeat monitor.down every
// remind_minutes while an incident stays open, and every resend_every down checks of a monitor
// (Data.reminder = true), both until the incident is acknowledged. Monitors in a maintenance window send nothing.
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "uptime.settings.manage"
	r.Project("GET", "/alerts", perm, m.getRule)
	r.Project("PUT", "/alerts", perm, m.putRule)
	r.Project("DELETE", "/alerts", perm, m.deleteRule)
	r.Project("POST", "/alerts/test", perm, m.testRule)
	r.Org("GET", "/alerts/default", "uptime.defaults.manage", m.getDefaultRule)
	r.Org("PUT", "/alerts/default", "uptime.defaults.manage", m.putDefaultRule)
}

// effectiveJSON tells the monitor detail who gets its alerts.
type effectiveJSON struct {
	Source   string   `json:"source"`   // project | org | none: where the default channels come from
	Defaults []string `json:"defaults"` // the default channels
	Channels []string `json:"channels"` // what the monitor's notify mode makes of them
}

// effectiveChannels resolves a monitor's notify mode against the default channels.
func effectiveChannels(defaults []string, mon monitor) []string {
	switch mon.NotifyMode {
	case "none":
		return []string{}
	case "only":
		return nonNil(mon.ChannelIDs)
	case "add":
		return slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(defaults), mon.ChannelIDs...))))
	}
	return nonNil(defaults)
}

// defaultRule is the rule that applies to a project: its own if saved, else the org's default.
func (m *Module) defaultRule(ctx context.Context, orgID, projectID string) (alertRule, string, error) {
	r, err := m.loadRule(ctx, projectID)
	if err != nil || r.UpdatedAt != nil {
		return r, "project", err
	}
	o, err := m.loadOrgRule(ctx, orgID)
	if err != nil || o.UpdatedAt != nil {
		return o, "org", err
	}
	return r, "none", nil
}

func projectIDOf(ctx context.Context, slug string) string {
	for _, p := range kernel.ProjectsFrom(ctx) {
		if p.Slug == slug {
			return p.ID
		}
	}
	return ""
}

func (m *Module) loadOrgRule(ctx context.Context, orgID string) (alertRule, error) {
	r := alertRule{ChannelIDs: []string{}, OnDegraded: true, OnRecovery: true}
	err := m.deps.Pool.QueryRow(ctx, `SELECT channel_ids, on_degraded, on_recovery, remind_minutes, updated_at FROM uptime.org_alert_rules
		WHERE org_id = $1`, orgID).Scan(&r.ChannelIDs, &r.OnDegraded, &r.OnRecovery, &r.RemindMinutes, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, nil
	}
	return r, err
}

func (m *Module) getDefaultRule(w http.ResponseWriter, r *http.Request) error {
	rule, err := m.loadOrgRule(r.Context(), kernel.OrgFrom(r.Context()).ID)
	if err != nil {
		return fmt.Errorf("load default rule: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rule": rule})
	return nil
}

func (m *Module) putDefaultRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	o := kernel.OrgFrom(ctx)
	in, err := m.ruleInput(w, r)
	if err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO uptime.org_alert_rules (org_id, channel_ids, on_degraded, on_recovery, remind_minutes)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (org_id) DO UPDATE SET channel_ids = $2, on_degraded = $3, on_recovery = $4,
		remind_minutes = $5, updated_at = now()`, o.ID, in.ChannelIDs, in.OnDegraded, in.OnRecovery, in.RemindMinutes); err != nil {
		return fmt.Errorf("save default rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.default_rule.updated", OrgID: o.ID, TargetType: "uptime_alert_rule",
		TargetID: o.ID, Meta: map[string]any{"channels": in.ChannelIDs, "onDegraded": in.OnDegraded, "onRecovery": in.OnRecovery, "remindMinutes": in.RemindMinutes}})
	return m.getDefaultRule(w, r)
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.alert_rules WHERE project_id = $1`, p.ID); err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.alert_rule.deleted", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "uptime_alert_rule", TargetID: p.ID})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ruleInput decodes and validates a rule body.
func (m *Module) ruleInput(w http.ResponseWriter, r *http.Request) (alertRule, error) {
	var in alertRule
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return in, err
	}
	in.ChannelIDs = nonNil(slices.Compact(slices.Sorted(slices.Values(in.ChannelIDs))))
	bad := map[string]string{}
	if in.RemindMinutes < 0 || in.RemindMinutes > 1440 {
		bad["remindMinutes"] = "must be between 0 (off) and 1440"
	}
	if err := m.checkChannels(r.Context(), in.ChannelIDs, bad); err != nil {
		return in, err
	}
	if len(bad) > 0 {
		return in, kernel.Invalid(bad)
	}
	return in, nil
}

type alertRule struct {
	ChannelIDs    []string   `json:"channelIds"`
	OnDegraded    bool       `json:"onDegraded"`
	OnRecovery    bool       `json:"onRecovery"`
	RemindMinutes int        `json:"remindMinutes"`
	UpdatedAt     *time.Time `json:"updatedAt"` // null = never saved (defaults)
}

func (m *Module) loadRule(ctx context.Context, projectID string) (alertRule, error) {
	r := alertRule{ChannelIDs: []string{}, OnDegraded: true, OnRecovery: true}
	err := m.deps.Pool.QueryRow(ctx, `SELECT channel_ids, on_degraded, on_recovery, remind_minutes, updated_at FROM uptime.alert_rules
		WHERE project_id = $1`, projectID).Scan(&r.ChannelIDs, &r.OnDegraded, &r.OnRecovery, &r.RemindMinutes, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, nil
	}
	return r, err
}

func (m *Module) getRule(w http.ResponseWriter, r *http.Request) error {
	rule, err := m.loadRule(r.Context(), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return fmt.Errorf("load rule: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rule": rule})
	return nil
}

// checkChannels validates channel IDs against the org's channels.
func (m *Module) checkChannels(ctx context.Context, ids []string, bad map[string]string) error {
	if len(ids) > 20 {
		bad["channelIds"] = "at most 20 channels"
		return nil
	}
	if len(ids) == 0 {
		return nil
	}
	unknown, err := m.deps.Notify.ValidChannels(ctx, kernel.OrgFrom(ctx), ids)
	if err != nil {
		return fmt.Errorf("validate channels: %w", err)
	}
	if len(unknown) > 0 {
		bad["channelIds"] = "unknown notification channels: " + strings.Join(unknown, ", ")
	}
	return nil
}

func (m *Module) putRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	in, err := m.ruleInput(w, r)
	if err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO uptime.alert_rules (project_id, channel_ids, on_degraded, on_recovery, remind_minutes)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (project_id) DO UPDATE SET channel_ids = $2, on_degraded = $3, on_recovery = $4,
		remind_minutes = $5, updated_at = now()`, p.ID, in.ChannelIDs, in.OnDegraded, in.OnRecovery, in.RemindMinutes); err != nil {
		return fmt.Errorf("save rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.alert_rule.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "uptime_alert_rule",
		TargetID: p.ID, Meta: map[string]any{"channels": in.ChannelIDs, "onDegraded": in.OnDegraded, "onRecovery": in.OnRecovery, "remindMinutes": in.RemindMinutes}})
	return m.getRule(w, r)
}

func (m *Module) testRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		ChannelIDs []string `json:"channelIds"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	if len(in.ChannelIDs) == 0 {
		bad["channelIds"] = "choose at least one channel"
	} else if err := m.checkChannels(ctx, in.ChannelIDs, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	p, o := kernel.ProjectFrom(ctx), kernel.OrgFrom(ctx)
	mon := monitor{Name: "Example monitor", Type: "http", OrgID: o.ID, OrgSlug: o.Slug, ProjectID: p.ID, ProjectSlug: p.Slug, Config: config{URL: "https://example.com/health"}}
	if err := m.deps.Notify.Notify(ctx, o, in.ChannelIDs, m.notification(mon, "test", incidentInfo{})); err != nil {
		return fmt.Errorf("test notification: %w", err)
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

// pendingAlert is an alert decided inside record's transaction, sent after the commit.
type pendingAlert struct {
	event string // down | degraded | up | eased (down became degraded) | reminder | cert_changed | content_changed
	inc   incidentInfo
}

const missedMsg = "No ping received in time"

// alert sends decided alerts to the monitor's channels (its own selection, else the project's
// rule) and notes them on the incidents.
func (m *Module) alert(ctx context.Context, mon monitor, alerts []pendingAlert) {
	if len(alerts) == 0 {
		return
	}
	rule, _, err := m.defaultRule(ctx, mon.OrgID, mon.ProjectID)
	if err != nil {
		m.deps.Log.Error("load alert rule", "project", mon.ProjectID, "err", err)
		return
	}
	channels := effectiveChannels(rule.ChannelIDs, mon)
	if len(channels) == 0 {
		return
	}
	for _, a := range alerts {
		if a.event == "eased" {
			if rule.OnDegraded {
				continue // the degraded alert says it
			}
			a.event = "up" // degraded is muted: the down alert still gets its recovery notice
		}
		switch {
		case a.event == "degraded" && !rule.OnDegraded:
			continue
		case a.event == "up":
			// Only incidents that were alerted get a recovery notice.
			if !rule.OnRecovery {
				continue
			}
			var notified bool
			if err := m.deps.Pool.QueryRow(ctx, `SELECT notified_at IS NOT NULL FROM uptime.incidents WHERE id = $1`, a.inc.ID).Scan(&notified); err != nil || !notified {
				continue
			}
		}
		opening := a.event == "down" || a.event == "degraded"
		if opening {
			// Claimed first, so pings failing at the same time alert once; given back when sending fails.
			tag, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.incidents SET notified_at = now(), last_notified_at = now() WHERE id = $1 AND notified_at IS NULL`, a.inc.ID)
			if err != nil {
				m.deps.Log.Error("claim alert", "incident", a.inc.ID, "err", err)
				continue
			}
			if tag.RowsAffected() == 0 {
				continue
			}
		}
		if err := m.deps.Notify.Notify(ctx, kernel.Org{ID: mon.OrgID, Slug: mon.OrgSlug}, channels, m.notification(mon, a.event, a.inc)); err != nil {
			m.deps.Log.Error("notify", "monitor", mon.ID, "err", err)
			if opening {
				if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.incidents SET notified_at = NULL, last_notified_at = NULL WHERE id = $1`, a.inc.ID); err != nil {
					m.deps.Log.Error("release alert", "incident", a.inc.ID, "err", err)
				}
			}
			continue
		}
		var q string
		switch a.event {
		case "up":
			q = `UPDATE uptime.incidents SET recovery_notified = true WHERE id = $1`
		case "reminder":
			q = `UPDATE uptime.incidents SET last_notified_at = now(), reminders = reminders + 1 WHERE id = $1`
		default:
			continue
		}
		if _, err := m.deps.Pool.Exec(ctx, q, a.inc.ID); err != nil {
			m.deps.Log.Error("note alert", "incident", a.inc.ID, "err", err)
		}
	}
}

// remind sends reminders for open, unacknowledged down incidents whose last alert is older than the
// project's remind_minutes. The UPDATE claims them, so concurrent instances never remind twice.
func (m *Module) remind(ctx context.Context) error {
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.incidents i SET last_notified_at = now(), reminders = i.reminders + 1
		FROM uptime.monitors m
		WHERE m.id = i.monitor_id AND i.resolved_at IS NULL AND i.kind = 'down' AND NOT m.paused AND i.notified_at IS NOT NULL AND m.notify_mode <> 'none'
			AND i.acknowledged_at IS NULL
			AND i.last_notified_at < now() - make_interval(mins => greatest(1, coalesce(
				(SELECT r.remind_minutes FROM uptime.alert_rules r WHERE r.project_id = i.project_id),
				(SELECT o.remind_minutes FROM uptime.org_alert_rules o WHERE o.org_id = m.org_id), 0)))
			AND coalesce((SELECT r.remind_minutes FROM uptime.alert_rules r WHERE r.project_id = i.project_id),
				(SELECT o.remind_minutes FROM uptime.org_alert_rules o WHERE o.org_id = m.org_id), 0) > 0
			AND NOT `+inMaintenance+`
		RETURNING `+monitorCols+`, i.id::text, i.number, i.cause, i.started_at`)
	type due struct {
		mon monitor
		inc incidentInfo
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(append(monitorPtrs(&d.mon), &d.inc.ID, &d.inc.Number, &d.inc.Cause, &d.inc.StartedAt)...); err != nil {
			rows.Close()
			return fmt.Errorf("scan reminder: %w", err)
		}
		d.inc.Kind = "down"
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("claim reminders: %w", err)
	}
	ctx = context.WithoutCancel(ctx) // claimed: a shutdown now must not lose them
	for _, d := range list {
		rule, _, err := m.defaultRule(ctx, d.mon.OrgID, d.mon.ProjectID)
		if err != nil {
			m.deps.Log.Error("load alert rule", "project", d.mon.ProjectID, "err", err)
			continue
		}
		channels := effectiveChannels(rule.ChannelIDs, d.mon)
		if len(channels) == 0 {
			continue
		}
		if err := m.deps.Notify.Notify(ctx, kernel.Org{ID: d.mon.OrgID, Slug: d.mon.OrgSlug}, channels, m.notification(d.mon, "reminder", d.inc)); err != nil {
			m.deps.Log.Error("notify reminder", "monitor", d.mon.ID, "err", err)
		}
	}
	return nil
}

func (m *Module) monitorURL(mon monitor) string {
	if m.baseURL == "" || mon.ID == "" {
		return ""
	}
	return m.baseURL + "/" + mon.OrgSlug + "/uptime/monitors/" + mon.ID + "?project=" + mon.ProjectSlug
}

// notification builds the channel-independent notification of an alert event.
func (m *Module) notification(mon monitor, event string, inc incidentInfo) kernel.Notification {
	if inc.Number > 0 {
		inc.ShortID = kernel.ShortID(mon.ProjectSlug, shortTag, inc.Number)
	}
	n := kernel.Notification{Source: "uptime", Title: mon.Name, URL: m.monitorURL(mon), DedupKey: "uptime:monitor:" + mon.ID,
		Project: &kernel.Project{ID: mon.ProjectID, OrgID: mon.OrgID, Slug: mon.ProjectSlug},
		Fields:  [][2]string{{"Type", mon.Type}, {"Target", cut(target(mon), 200)}},
		Data: map[string]any{"monitor": map[string]any{"id": mon.ID, "name": mon.Name, "type": mon.Type, "target": target(mon)},
			"incident": inc, "project": mon.ProjectSlug}}
	if inc.ShortID != "" {
		n.Fields = append(n.Fields, [2]string{"Incident", inc.ShortID})
	}
	since := [2]string{"Since", inc.StartedAt.UTC().Format("2006-01-02 15:04 UTC")}
	switch event {
	case "down", "reminder":
		n.Event, n.Severity, n.Body, n.Title = "monitor.down", kernel.SeverityError, inc.Cause, "Down: "+mon.Name
		if mon.Type == "heartbeat" && inc.Cause == missedMsg {
			n.Event = "heartbeat.missed"
		}
		if event == "reminder" {
			n.Title, n.Data["reminder"] = "Still down: "+mon.Name, true
		}
		n.Fields = append(n.Fields, since)
	case "degraded":
		n.Event, n.Severity, n.Body, n.Title = "monitor.degraded", kernel.SeverityWarning, inc.Cause, "Degraded: "+mon.Name
		if strings.HasPrefix(inc.Cause, "Certificate expires") || strings.HasPrefix(inc.Cause, "Certificate expired") {
			n.Event, n.Title = "certificate.expiring", "Certificate expiring: "+mon.Name
		}
		n.Fields = append(n.Fields, since)
	case "cert_changed":
		n.Event, n.Severity, n.Body, n.Title = "certificate.changed", kernel.SeverityInfo, inc.Cause, "Certificate changed: "+mon.Name
		delete(n.Data, "incident")
	case "content_changed":
		n.Event, n.Severity, n.Body, n.Title = "content.changed", kernel.SeverityInfo, inc.Cause, "Content changed: "+mon.Name
		delete(n.Data, "incident")
	case "up":
		n.Event, n.Severity, n.Title = "monitor.up", kernel.SeverityResolved, "Recovered: "+mon.Name
		if inc.ResolvedAt != nil {
			d := humanDuration(inc.ResolvedAt.Sub(inc.StartedAt))
			n.Title = "Recovered after " + d + ": " + mon.Name
			n.Body = fmt.Sprintf("Back up after %s %s.", d, inc.Kind)
			n.Fields = append(n.Fields, [2]string{capitalize(inc.Kind) + " for", d}, since)
		}
	default:
		n.Event, n.Severity, n.Title, n.Body = "test", kernel.SeverityInfo, "Test alert from Pulseward Uptime", "Alerts of this project's monitors arrive like this."
		delete(n.Data, "incident")
	}
	return n
}

// humanDuration reads like "45s", "4m 12s", "2h 5m", "3d 4h": the largest unit and the next one.
func humanDuration(d time.Duration) string {
	s := int64(d.Round(time.Second) / time.Second)
	units := []int64{86400, 3600, 60, 1}
	names := []string{"d", "h", "m", "s"}
	for i, u := range units {
		if s >= u || u == 1 {
			out := fmt.Sprintf("%d%s", s/u, names[i])
			if i < 3 && s%u/units[i+1] > 0 {
				out += fmt.Sprintf(" %d%s", s%u/units[i+1], names[i+1])
			}
			return out
		}
	}
	return ""
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// nonNil returns s, or an empty slice for nil (JSON [] instead of null).
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// checkName validates a required display name of at most n characters.
func checkName(bad map[string]string, field, v string, n int) {
	if v == "" {
		bad[field] = "is required"
	} else if len([]rune(v)) > n {
		bad[field] = fmt.Sprintf("must be at most %d characters", n)
	}
}

var errNoKey = kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to store secrets.")
