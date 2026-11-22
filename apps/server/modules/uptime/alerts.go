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

// Alerts: one rule per project names the org's notification channels (core/notify) that get the
// alerts of the project's monitors; delivery is core/notify's job (kernel.Notifier). Per-project
// configuration, so Project routes with uptime.settings.manage:
//
//	GET  /alerts                   -> {rule}
//	PUT  /alerts   RuleInput       -> {rule}       audit uptime.alert_rule.updated
//	POST /alerts/test {channelIds} -> 202          (a test notification)
//
// Events: monitor.down, heartbeat.missed (a heartbeat's deadline passed), monitor.degraded,
// certificate.expiring (a certificate is within the monitor's warning days or expired),
// certificate.changed (another certificate than at the last check; no incident), monitor.up
// (recovery, only for incidents that were alerted) and test. Reminders repeat monitor.down every
// remind_minutes while an incident stays open, and every resend_every down checks of a monitor
// (Data.reminder = true). A monitor with its own channel_ids alerts those instead of the rule's
// channels (the rule's degraded/recovery/remind settings still apply). Monitors in a maintenance
// window send nothing.
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "uptime.settings.manage"
	r.Project("GET", "/alerts", perm, m.getRule)
	r.Project("PUT", "/alerts", perm, m.putRule)
	r.Project("POST", "/alerts/test", perm, m.testRule)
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
	var in alertRule
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.ChannelIDs = slices.Compact(slices.Sorted(slices.Values(nonNil(in.ChannelIDs))))
	bad := map[string]string{}
	if in.RemindMinutes < 0 || in.RemindMinutes > 1440 {
		bad["remindMinutes"] = "must be between 0 (off) and 1440"
	}
	if err := m.checkChannels(ctx, in.ChannelIDs, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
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
	event string // down | degraded | up | reminder | cert_changed
	inc   incidentInfo
}

const missedMsg = "No ping received in time"

// alert sends decided alerts to the monitor's channels (its own selection, else the project's
// rule) and notes them on the incidents.
func (m *Module) alert(ctx context.Context, mon monitor, alerts []pendingAlert) {
	if len(alerts) == 0 {
		return
	}
	rule, err := m.loadRule(ctx, mon.ProjectID)
	if err != nil {
		m.deps.Log.Error("load alert rule", "project", mon.ProjectID, "err", err)
		return
	}
	channels := rule.ChannelIDs
	if mon.ChannelIDs != nil {
		channels = mon.ChannelIDs
	}
	if len(channels) == 0 {
		return
	}
	for _, a := range alerts {
		switch {
		case a.event == "degraded" && !rule.OnDegraded:
			continue
		case a.event == "up":
			// Only incidents that were alerted get a recovery notice.
			var notified bool
			if err := m.deps.Pool.QueryRow(ctx, `SELECT notified_at IS NOT NULL FROM uptime.incidents WHERE id = $1`, a.inc.ID).Scan(&notified); err != nil || !notified || !rule.OnRecovery {
				continue
			}
		}
		if err := m.deps.Notify.Notify(ctx, kernel.Org{ID: mon.OrgID, Slug: mon.OrgSlug}, channels, m.notification(mon, a.event, a.inc)); err != nil {
			m.deps.Log.Error("notify", "monitor", mon.ID, "err", err)
			continue
		}
		var q string
		switch a.event {
		case "up":
			q = `UPDATE uptime.incidents SET recovery_notified = true WHERE id = $1`
		case "reminder":
			q = `UPDATE uptime.incidents SET last_notified_at = now(), reminders = reminders + 1 WHERE id = $1`
		case "down", "degraded":
			q = `UPDATE uptime.incidents SET notified_at = coalesce(notified_at, now()), last_notified_at = now() WHERE id = $1`
		default:
			continue
		}
		if _, err := m.deps.Pool.Exec(ctx, q, a.inc.ID); err != nil {
			m.deps.Log.Error("note alert", "incident", a.inc.ID, "err", err)
		}
	}
}

// remind sends reminders for open down incidents whose last alert is older than the project's
// remind_minutes. The UPDATE claims them, so concurrent instances never remind twice.
func (m *Module) remind(ctx context.Context) error {
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.incidents i SET last_notified_at = now(), reminders = i.reminders + 1
		FROM uptime.monitors m, uptime.alert_rules r
		WHERE m.id = i.monitor_id AND r.project_id = i.project_id AND i.resolved_at IS NULL AND i.kind = 'down' AND NOT m.paused
			AND r.remind_minutes > 0 AND cardinality(coalesce(m.channel_ids, r.channel_ids)) > 0 AND i.notified_at IS NOT NULL
			AND i.last_notified_at < now() - make_interval(mins => r.remind_minutes) AND NOT `+inMaintenance+`
		RETURNING `+monitorCols+`, i.id::text, i.cause, i.started_at`)
	type due struct {
		mon monitor
		inc incidentInfo
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(append(monitorPtrs(&d.mon), &d.inc.ID, &d.inc.Cause, &d.inc.StartedAt)...); err != nil {
			rows.Close()
			return fmt.Errorf("scan reminder: %w", err)
		}
		d.inc.Kind = "down"
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("claim reminders: %w", err)
	}
	for _, d := range list {
		rule, err := m.loadRule(ctx, d.mon.ProjectID)
		if err != nil {
			m.deps.Log.Error("load alert rule", "project", d.mon.ProjectID, "err", err)
			continue
		}
		channels := rule.ChannelIDs
		if d.mon.ChannelIDs != nil {
			channels = d.mon.ChannelIDs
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
	n := kernel.Notification{Source: "uptime", Title: mon.Name, URL: m.monitorURL(mon), DedupKey: "uptime:monitor:" + mon.ID,
		Project: &kernel.Project{ID: mon.ProjectID, OrgID: mon.OrgID, Slug: mon.ProjectSlug},
		Fields:  [][2]string{{"Type", mon.Type}, {"Target", cut(target(mon), 200)}},
		Data: map[string]any{"monitor": map[string]any{"id": mon.ID, "name": mon.Name, "type": mon.Type, "target": target(mon)},
			"incident": inc, "project": mon.ProjectSlug}}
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
	case "up":
		n.Event, n.Severity, n.Title = "monitor.up", kernel.SeverityResolved, "Recovered: "+mon.Name
		if inc.ResolvedAt != nil {
			n.Body = fmt.Sprintf("Back up after %s %s.", inc.ResolvedAt.Sub(inc.StartedAt).Round(time.Second), inc.Kind)
		}
	default:
		n.Event, n.Severity, n.Title, n.Body = "test", kernel.SeverityInfo, "Test alert from Pulseward Uptime", "Alerts of this project's monitors arrive like this."
		delete(n.Data, "incident")
	}
	return n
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
