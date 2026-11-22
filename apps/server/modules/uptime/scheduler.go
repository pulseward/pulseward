package uptime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/internal/notify"
)

// Scheduler: every second each instance claims due monitors (next_check_at <= now, not leased)
// with FOR UPDATE SKIP LOCKED and leases them (lease_until = now + timeout + 30s), at most as many
// as it has free worker slots (maxConcurrent). A leased monitor is never claimed again, so checks
// of one monitor never overlap, also across instances; a crashed worker's lease simply runs out.
// Recording the result clears the lease and sets the next due time: the interval with +-5%
// jitter, the retry delay (min(interval, 20s)) while failures are tolerated (retries), and an
// exponential backoff while down (interval x2, x4, x8, at most max(interval, 5 min)).
//
// State machine (transition): a failed check counts into fail_streak; more than `retries` failures
// in a row make the monitor down. A passing check makes it up, or degraded when it passed but was
// slow (maxResponseMs) or its certificate is about to expire. Entering down or degraded opens an
// incident (one open per monitor) with the check message as cause; leaving it resolves the
// incident. Opening sends a down/degraded alert, resolving into up a recovery alert, unless the
// monitor is in a maintenance window (the incident is still recorded).

const (
	maxConcurrent = 32
	schedulerTick = time.Second
	retryDelay    = 20 * time.Second
	maxBackoff    = 5 * time.Minute
)

func (m *Module) runScheduler(ctx context.Context) {
	t := time.NewTicker(schedulerTick)
	defer t.Stop()
	for {
		if err := m.dispatch(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("uptime scheduler", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dispatch claims due monitors for the free worker slots and starts their checks.
func (m *Module) dispatch(ctx context.Context) error {
	free := cap(m.slots) - len(m.slots)
	if free <= 0 {
		return nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.monitors m SET lease_until = now() + make_interval(secs => m.timeout_s + 30)
		FROM (SELECT id FROM uptime.monitors WHERE NOT paused AND next_check_at <= now() AND (lease_until IS NULL OR lease_until < now())
			ORDER BY next_check_at LIMIT $1 FOR UPDATE SKIP LOCKED) c
		WHERE m.id = c.id RETURNING `+monitorCols, free)
	mons, err := pgx.CollectRows(rows, pgx.RowToStructByPos[monitor])
	if err != nil {
		return fmt.Errorf("claim monitors: %w", err)
	}
	for _, mon := range mons {
		m.slots <- struct{}{}
		m.wg.Go(func() {
			defer func() { <-m.slots }()
			m.process(ctx, mon)
		})
	}
	return nil
}

// process runs one claimed monitor's check and records it.
func (m *Module) process(ctx context.Context, mon monitor) {
	src := srcCheck
	var r result
	if mon.Type == "heartbeat" {
		src, r = srcMissed, down("No ping received in time")
	} else {
		r = m.checks.run(ctx, mon)
	}
	cancelled := ctx.Err() != nil // shutting down: the failure is ours, not the target's
	ctx = context.WithoutCancel(ctx)
	if cancelled {
		_, _ = m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET lease_until = NULL WHERE id = $1`, mon.ID)
		return
	}
	if err := m.record(ctx, mon, r, src); err != nil {
		m.deps.Log.Error("record check", "monitor", mon.ID, "err", err)
		_, _ = m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET lease_until = NULL WHERE id = $1`, mon.ID)
	}
}

// Where a result comes from.
const (
	srcCheck  = "check"  // a scheduled check
	srcMissed = "missed" // a heartbeat deadline passed
	srcPing   = "ping"   // a heartbeat ping
	srcFail   = "fail"   // a heartbeat ping reporting failure
)

// transition is the state machine: the new status and fail streak after a check result.
func transition(status string, streak, retries, res int) (string, int) {
	switch res {
	case resDown:
		streak++
		if streak > retries {
			return "down", streak
		}
		return status, streak // tolerated; pending stays pending
	case resDegraded:
		return "degraded", 0
	}
	return "up", 0
}

// nextDelay is the time until the next check of a non-heartbeat monitor.
func nextDelay(mon monitor, status string, streak int) time.Duration {
	iv := time.Duration(mon.Interval) * time.Second
	d := iv
	switch {
	case status == "down":
		d = min(iv<<min(max(streak-mon.Retries-1, 0), 3), max(iv, maxBackoff))
	case streak > 0:
		d = min(iv, retryDelay)
	}
	return d + time.Duration(rand.Int64N(int64(d)/10+1)) - d/20
}

// nextExpected is when a heartbeat monitor expects its next ping after t (without grace).
func nextExpected(mon monitor, t time.Time) time.Time {
	if mon.Config.Cron != "" {
		loc, err := time.LoadLocation(cmp(mon.Config.Timezone, "UTC"))
		if err != nil {
			loc = time.UTC
		}
		if c, err := parseCron(mon.Config.Cron); err == nil {
			if n := c.next(t.In(loc)); !n.IsZero() {
				return n
			}
		}
		return t.Add(24 * time.Hour) // validated on save; only a broken stored row ends up here
	}
	return t.Add(time.Duration(mon.Interval) * time.Second)
}

func heartbeatDeadline(mon monitor, t time.Time) time.Time {
	return nextExpected(mon, t).Add(time.Duration(mon.Config.GraceS) * time.Second)
}

var statusCode = map[int]string{resDown: "down", resUp: "up", resDegraded: "degraded"}

// record stores a result and applies the state machine, incidents and alerts in one transaction.
func (m *Module) record(ctx context.Context, mon monitor, r result, src string) error {
	return pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var (
			status        string
			streak        int
			paused, maint bool
			due           time.Time
			lastStart     *time.Time
			now           = time.Now()
			releaseOnly   = func() error {
				_, err := tx.Exec(ctx, `UPDATE uptime.monitors SET lease_until = NULL WHERE id = $1`, mon.ID)
				return err
			}
			scheduled      = src == srcCheck || src == srcMissed
			openID, openKn string
		)
		err := tx.QueryRow(ctx, `SELECT m.status, m.fail_streak, m.paused, m.next_check_at, m.last_start_at,
				EXISTS (SELECT 1 FROM uptime.maintenance_windows w WHERE w.project_id = m.project_id AND w.starts_at <= now()
					AND w.ends_at > now() AND (cardinality(w.monitor_ids) = 0 OR m.id = ANY (w.monitor_ids)))
			FROM uptime.monitors m WHERE m.id = $1 FOR UPDATE OF m`, mon.ID).Scan(&status, &streak, &paused, &due, &lastStart, &maint)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted meanwhile
		}
		if err != nil {
			return fmt.Errorf("lock monitor: %w", err)
		}
		if paused && scheduled || src == srcMissed && due.After(now) {
			return releaseOnly() // paused during the check, or a ping arrived meanwhile
		}
		if src == srcPing && lastStart != nil && now.Sub(*lastStart) < 24*time.Hour {
			ms := int(now.Sub(*lastStart).Milliseconds())
			r.Ms = &ms
		}

		newStatus, newStreak := transition(status, streak, mon.Retries, r.Status)
		var msg *string
		if r.Status != resUp {
			msg = &r.Msg
		}
		if _, err := tx.Exec(ctx, `INSERT INTO uptime.check_results (monitor_id, checked_at, status, response_ms, message) VALUES ($1, $2, $3, $4, $5)`,
			mon.ID, now, r.Status, r.Ms, msg); err != nil {
			return fmt.Errorf("insert result: %w", err)
		}
		var timed, ms int
		if r.Ms != nil {
			timed, ms = 1, *r.Ms
		}
		if _, err := tx.Exec(ctx, `INSERT INTO uptime.daily_stats AS d (monitor_id, day, up, down, degraded, sum_ms, timed)
			VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, $3, $4, $5, $6, $7)
			ON CONFLICT (monitor_id, day) DO UPDATE SET up = d.up + EXCLUDED.up, down = d.down + EXCLUDED.down,
				degraded = d.degraded + EXCLUDED.degraded, sum_ms = d.sum_ms + EXCLUDED.sum_ms, timed = d.timed + EXCLUDED.timed`,
			mon.ID, now, b2i(r.Status == resUp), b2i(r.Status == resDown), b2i(r.Status == resDegraded), ms, timed); err != nil {
			return fmt.Errorf("daily stats: %w", err)
		}

		if newStatus != status {
			err := tx.QueryRow(ctx, `SELECT id::text, kind FROM uptime.incidents WHERE monitor_id = $1 AND resolved_at IS NULL`, mon.ID).Scan(&openID, &openKn)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("open incident: %w", err)
			}
			if openID != "" && newStatus != openKn {
				var started time.Time
				if err := tx.QueryRow(ctx, `UPDATE uptime.incidents SET resolved_at = $2 WHERE id = $1 RETURNING started_at`, openID, now).Scan(&started); err != nil {
					return fmt.Errorf("resolve incident: %w", err)
				}
				if newStatus == "up" && !maint {
					inc := incidentInfo{ID: openID, Kind: openKn, StartedAt: started, ResolvedAt: &now}
					if err := m.enqueue(ctx, tx, mon, "up", inc); err != nil {
						return err
					}
				}
				openID = ""
			}
			if (newStatus == "down" || newStatus == "degraded") && openID == "" {
				inc := incidentInfo{Kind: newStatus, Cause: r.Msg, StartedAt: now}
				if err := tx.QueryRow(ctx, `INSERT INTO uptime.incidents (project_id, monitor_id, kind, cause, started_at)
					VALUES ($1, $2, $3, $4, $5) RETURNING id::text`, mon.ProjectID, mon.ID, newStatus, r.Msg, now).Scan(&inc.ID); err != nil {
					return fmt.Errorf("open incident: %w", err)
				}
				if !maint {
					if err := m.enqueue(ctx, tx, mon, newStatus, inc); err != nil {
						return err
					}
				}
			}
		}

		next := now.Add(nextDelay(mon, newStatus, newStreak))
		if mon.Type == "heartbeat" {
			next = heartbeatDeadline(mon, now)
		}
		isPing := src == srcPing || src == srcFail
		if _, err := tx.Exec(ctx, `UPDATE uptime.monitors SET status = $2,
				status_since = CASE WHEN status <> $2 THEN $3 ELSE status_since END,
				fail_streak = $4, last_check_at = $3, last_response_ms = $5, last_message = $6,
				tls_expires_at = COALESCE($7, tls_expires_at), next_check_at = $8,
				lease_until = CASE WHEN $9 THEN NULL ELSE lease_until END,
				last_ping_at = CASE WHEN $10 THEN $3 ELSE last_ping_at END,
				last_start_at = CASE WHEN $10 THEN NULL ELSE last_start_at END
			WHERE id = $1`, mon.ID, newStatus, now, newStreak, r.Ms, r.Msg, r.TLSExpires, next, scheduled, isPing); err != nil {
			return fmt.Errorf("update monitor: %w", err)
		}
		return nil
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type incidentInfo struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Cause      string     `json:"cause"`
	StartedAt  time.Time  `json:"startedAt"`
	ResolvedAt *time.Time `json:"resolvedAt"`
}

// enqueue writes one delivery per enabled channel of the monitor's project (the outbox).
func (m *Module) enqueue(ctx context.Context, tx pgx.Tx, mon monitor, event string, inc incidentInfo) error {
	msg := m.alertMessage(mon, event, inc)
	if _, err := tx.Exec(ctx, `INSERT INTO uptime.alert_deliveries
			(project_id, channel_id, monitor_id, incident_id, event, channel_type, channel_host, payload)
		SELECT $1, id, $2, $3, $4, type, host, $5 FROM uptime.alert_channels WHERE project_id = $1 AND enabled`,
		mon.ProjectID, mon.ID, inc.ID, event, msg); err != nil {
		return fmt.Errorf("enqueue alerts: %w", err)
	}
	return nil
}

var eventHead = map[string]string{"down": "Monitor down", "degraded": "Monitor degraded", "up": "Monitor recovered",
	"reminder": "Monitor still down", "test": "Test alert"}
var eventTone = map[string]string{"down": "danger", "degraded": "warn", "up": "ok", "reminder": "danger", "test": "info"}

// alertPayload is the body sent to generic webhooks (the public contract, see AGENTS.md).
type alertPayload struct {
	Event    string        `json:"event"` // monitor.down | monitor.degraded | monitor.up | monitor.reminder | test
	Monitor  alertMonitor  `json:"monitor"`
	Incident *incidentInfo `json:"incident"`
	Project  string        `json:"project"` // slug
	Org      string        `json:"org"`     // slug
}

type alertMonitor struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Target string `json:"target"`
	URL    string `json:"url"` // dashboard link; "" without PULSEWARD_BASE_URL
}

func (m *Module) monitorURL(mon monitor) string {
	if m.baseURL == "" || mon.ID == "" {
		return ""
	}
	return m.baseURL + "/" + mon.OrgSlug + "/" + mon.ProjectSlug + "/uptime/monitors/" + mon.ID
}

// target describes what a monitor checks, e.g. its URL or host:port.
func target(mon monitor) string {
	c := mon.Config
	switch mon.Type {
	case "http":
		return c.URL
	case "tcp":
		return fmt.Sprintf("%s:%d", c.Host, c.Port)
	case "tls":
		return fmt.Sprintf("%s:%d", c.Host, cmpInt(c.Port, 443))
	case "dns":
		return c.RecordType + " " + c.Host
	}
	if c.Cron != "" {
		return "cron " + c.Cron
	}
	return fmt.Sprintf("every %s", time.Duration(mon.Interval)*time.Second)
}

func (m *Module) alertMessage(mon monitor, event string, inc incidentInfo) notify.Message {
	p := alertPayload{Event: "monitor." + event, Project: mon.ProjectSlug, Org: mon.OrgSlug, Incident: &inc,
		Monitor: alertMonitor{ID: mon.ID, Name: mon.Name, Type: mon.Type, Target: target(mon), URL: m.monitorURL(mon)}}
	if event == "test" {
		p.Event, p.Incident = "test", nil
	}
	generic, _ := json.Marshal(p)
	msg := notify.Message{Head: eventHead[event] + " in " + mon.ProjectSlug, Title: mon.Name, URL: p.Monitor.URL,
		Tone: eventTone[event], Time: time.Now(), Generic: generic,
		Facts: [][2]string{{"Type", mon.Type}, {"Target", notify.Cut(target(mon), 200)}}}
	switch event {
	case "up":
		if inc.ResolvedAt != nil {
			msg.Text = fmt.Sprintf("Back up after %s %s.", inc.ResolvedAt.Sub(inc.StartedAt).Round(time.Second), inc.Kind)
		}
	case "test":
		msg.Text = "This is a test alert from Pulseward Uptime."
	default:
		msg.Text = inc.Cause
		msg.Facts = append(msg.Facts, [2]string{"Since", inc.StartedAt.UTC().Format("2006-01-02 15:04 UTC")})
	}
	return msg
}
