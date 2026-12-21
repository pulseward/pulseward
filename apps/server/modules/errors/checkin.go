// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Sentry Crons check-ins (envelope items of type check_in) become pings of Uptime heartbeat
// monitors (kernel.Heartbeats, wired in cmd/pulseward): monitor_slug names the project's
// heartbeat monitor (its name, or the name as a slug); status in_progress starts a run, ok
// succeeds, error fails. A check-in with monitor_config (the SDKs' monitor upserts) creates the
// monitor when none matches, with its crontab or interval, timezone and checkin_margin as grace,
// but only when the project opted in (errors.cron_settings, default off: a DSN is public, so
// anyone holding it could otherwise create alerting monitors). Off, monitor_config is dropped and
// check-ins only ping existing monitors. Check-ins without a matching monitor are dropped.
//
//	GET /crons  -> {createMonitors}                                      errors.settings.manage
//	PUT /crons  {createMonitors} -> {createMonitors}, audit errors.crons.updated  errors.settings.manage

// SetHeartbeats wires Uptime's heartbeat monitors; without it check-ins are dropped.
func (m *Module) SetHeartbeats(h kernel.Heartbeats) { m.heartbeats = h }

type checkInPayload struct {
	MonitorSlug   string   `json:"monitor_slug"`
	Status        string   `json:"status"`
	Duration      *float64 `json:"duration"` // seconds
	MonitorConfig *struct {
		Schedule struct {
			Type  string          `json:"type"` // crontab | interval
			Value json.RawMessage `json:"value"`
			Unit  string          `json:"unit"`
		} `json:"schedule"`
		CheckinMargin *float64 `json:"checkin_margin"` // minutes
		Timezone      string   `json:"timezone"`
	} `json:"monitor_config"`
}

var errBadCheckIn = errors.New("check-in without a valid monitor_slug and status")

var intervalUnits = map[string]int{"minute": 60, "hour": 3600, "day": 86400, "week": 7 * 86400, "month": 30 * 86400, "year": 365 * 86400}

// parseCheckIn turns a check_in item into a kernel.CheckIn. An unusable monitor_config is
// ignored (the monitor is then only matched, never created).
func parseCheckIn(payload []byte) (kernel.CheckIn, error) {
	var p checkInPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return kernel.CheckIn{}, errBadCheckIn
	}
	slug := strings.TrimSpace(p.MonitorSlug)
	if slug == "" || utf8.RuneCountInString(slug) > 100 || strings.ContainsFunc(slug, unicode.IsControl) ||
		(p.Status != "in_progress" && p.Status != "ok" && p.Status != "error") {
		return kernel.CheckIn{}, errBadCheckIn
	}
	in := kernel.CheckIn{Slug: slug, Status: p.Status}
	if d := p.Duration; d != nil && *d >= 0 && *d < 86400 {
		ms := int(math.Round(*d * 1000))
		in.DurationMs = &ms
	}
	if c := p.MonitorConfig; c != nil {
		job := kernel.CronJob{Timezone: strings.TrimSpace(c.Timezone)}
		if c.CheckinMargin != nil && *c.CheckinMargin >= 0 {
			job.MarginMinutes = int(min(*c.CheckinMargin, 1440))
		}
		switch c.Schedule.Type {
		case "crontab":
			_ = json.Unmarshal(c.Schedule.Value, &job.Crontab)
		case "interval":
			var n float64
			if json.Unmarshal(c.Schedule.Value, &n) == nil && n > 0 && n < 1e6 && intervalUnits[c.Schedule.Unit] > 0 {
				job.IntervalS = int(n) * intervalUnits[c.Schedule.Unit]
			}
		}
		if job.Crontab != "" || job.IntervalS > 0 {
			in.Schedule = &job
		}
	}
	return in, nil
}

// checkIn hands one check_in item to Uptime. Check-ins have their own rate limit bucket (same rate as
// events), so a flood of errors never drops the heartbeat of a healthy job.
func (m *Module) checkIn(w http.ResponseWriter, r *http.Request, payload []byte) error {
	if m.heartbeats == nil {
		return nil
	}
	if ok, wait := limits.Allow(kernel.ProjectFrom(r.Context()).ID+" check_in", 1, time.Now()); !ok {
		if w.Header().Get("X-Sentry-Rate-Limits") == "" {
			w.Header().Set("X-Sentry-Rate-Limits", ratelimit.RetryAfter(wait)+":monitor:organization")
		}
		return errRateLimited
	}
	in, err := parseCheckIn(payload)
	if err != nil {
		return err
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	if in.Schedule != nil {
		// ponytail: one primary key read per check-in with monitor_config; cache it like filters.go if it shows up.
		on, err := m.createMonitors(ctx, p.ID)
		if err != nil {
			return err
		}
		if !on {
			in.Schedule = nil
		}
	}
	_, err = m.heartbeats.CheckIn(ctx, kernel.OrgFrom(ctx), p, in)
	return err
}

// createMonitors reports whether check-ins of the project may create heartbeat monitors.
func (m *Module) createMonitors(ctx context.Context, projectID string) (bool, error) {
	var on bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT create_monitors FROM errors.cron_settings WHERE project_id = $1`, projectID).Scan(&on)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("load cron settings: %w", err)
	}
	return on, nil
}

func (m *Module) registerCrons(r *kernel.Router) {
	r.Project("GET", "/crons", "errors.settings.manage", m.getCrons)
	r.Project("PUT", "/crons", "errors.settings.manage", m.putCrons)
}

func (m *Module) getCrons(w http.ResponseWriter, r *http.Request) error {
	on, err := m.createMonitors(r.Context(), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"createMonitors": on})
	return nil
}

func (m *Module) putCrons(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CreateMonitors *bool `json:"createMonitors"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.CreateMonitors == nil {
		return kernel.Invalid(map[string]string{"createMonitors": "is required: true lets check-ins create missing heartbeat monitors, false only pings existing ones"})
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	on := *in.CreateMonitors
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.cron_settings (project_id, create_monitors) VALUES ($1, $2)
		ON CONFLICT (project_id) DO UPDATE SET create_monitors = $2, updated_at = now()`, p.ID, on); err != nil {
		return fmt.Errorf("save cron settings: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.crons.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"createMonitors": on}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"createMonitors": on})
	return nil
}
