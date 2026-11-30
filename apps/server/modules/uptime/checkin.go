// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Sentry Crons check-ins, handed over by Errors (kernel.Heartbeats, wired in cmd/pulseward). A
// check-in pings the project's heartbeat monitor whose name equals the monitor slug (ignoring
// case) or reads as it once slugified ("Nightly backup" = nightly-backup): in_progress = start,
// ok = success, error = fail. Without such a monitor, a check-in carrying monitor_config creates
// one named after the slug, with the crontab and timezone or the interval, and checkin_margin as
// grace (default 1 minute), within the project's and org's monitor limits and at most
// checkInCreatesPerHour per project and hour on each instance (a DSN is public: random slugs must
// not fill a project with alerting monitors); audited uptime.monitor.created, actor = the ingest key.

// matchSlug is the SQL condition (on uptime.monitors m) for project $1 and slug $2.
const matchSlug = `m.project_id = $1 AND (lower(m.name) = lower($2) OR trim(both '-' from regexp_replace(lower(m.name), '[^a-z0-9]+', '-', 'g')) = lower($2))
	ORDER BY m.created_at, m.id LIMIT 1`

const checkInCreatesPerHour = 10

var checkInKinds = map[string]string{"in_progress": "start", "ok": "success", "error": "fail"}

var _ kernel.Heartbeats = (*Module)(nil)

// CheckIn implements kernel.Heartbeats.
func (m *Module) CheckIn(ctx context.Context, org kernel.Org, p kernel.Project, in kernel.CheckIn) (bool, error) {
	kind, ok := checkInKinds[in.Status]
	if !ok {
		return false, fmt.Errorf("check-in status %q", in.Status)
	}
	hb, err := m.findHeartbeat(ctx, matchSlug, p.ID, in.Slug)
	if errors.Is(err, errNoMonitor) && in.Schedule != nil {
		if err = m.createFromCheckIn(ctx, org, p, in); err == nil {
			hb, err = m.findHeartbeat(ctx, matchSlug, p.ID, in.Slug)
		}
	}
	if errors.Is(err, errNoMonitor) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	msg := "Sentry check-in"
	if in.Status == "error" {
		msg = "The job reported an error (Sentry check-in)"
	}
	_, err = m.applyPing(ctx, hb, kind, nil, in.DurationMs, msg, "", "POST")
	return true, err
}

// createFromCheckIn creates the heartbeat monitor of a check-in's monitor_config unless another
// check-in created it meanwhile.
func (m *Module) createFromCheckIn(ctx context.Context, org kernel.Org, p kernel.Project, in kernel.CheckIn) error {
	s := in.Schedule
	input := monitorInput{Name: in.Slug, Type: "heartbeat", Interval: s.IntervalS}
	input.Config.GraceS = 60
	if s.MarginMinutes > 0 {
		input.Config.GraceS = min(s.MarginMinutes*60, 86400)
	}
	if s.Crontab != "" {
		input.Config.Cron, input.Config.Timezone, input.Interval = s.Crontab, s.Timezone, 0
	}
	mon, bad, err := m.validate(ctx, input, nil)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if !m.checkInCreates.allow(p.ID, time.Now()) {
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "At most %d heartbeat monitors per project and hour are created from check-ins.", checkInCreatesPerHour)
	}
	if err := m.checkMonitorQuota(ctx, org.ID, "heartbeat", 0); err != nil {
		return err
	}
	var id string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('uptime.checkin:' || $1 || ':' || lower($2), 0))`, p.ID, in.Slug); err != nil {
			return fmt.Errorf("lock check-in monitor: %w", err)
		}
		var exists, full bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM uptime.monitors m WHERE m.type = 'heartbeat' AND `+matchSlug+`),
				(SELECT count(*) FROM uptime.monitors WHERE project_id = $1) >= $3`, p.ID, in.Slug, maxMonitors).Scan(&exists, &full); err != nil {
			return fmt.Errorf("find check-in monitor: %w", err)
		}
		if exists {
			return nil
		}
		if full {
			return kernel.Invalid(map[string]string{"name": fmt.Sprintf("a project can have at most %d monitors", maxMonitors)})
		}
		token := newToken()
		return tx.QueryRow(ctx, `INSERT INTO uptime.monitors (project_id, org_slug, project_slug, name, type, config, interval_s, timeout_s,
				retries, heartbeat_token, next_check_at, org_id, notify_mode)
			VALUES ($1, $2, $3, $4, 'heartbeat', $5, $6, $7, 0, $8, $9, $10, 'default') RETURNING id::text`,
			p.ID, org.Slug, p.Slug, mon.Name, mon.Config, mon.Interval, mon.Timeout, token, heartbeatDeadline(mon, time.Now()), org.ID).Scan(&id)
	})
	if err != nil || id == "" {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.monitor.created", OrgID: org.ID, ProjectID: p.ID, TargetType: "uptime_monitor",
		TargetID: id, Meta: map[string]any{"name": mon.Name, "type": mon.Type, "target": target(mon), "source": "sentry_check_in"}})
	m.deps.Log.Info("heartbeat monitor created from a Sentry check-in", "monitor", id, "project", p.ID)
	return nil
}
