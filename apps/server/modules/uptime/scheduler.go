// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Scheduler: every second each instance claims due monitors (next_check_at <= now, not leased)
// with FOR UPDATE SKIP LOCKED and leases them (lease_until = now + timeout + 30s), at most as many
// as it has free worker slots (maxConcurrent). A leased monitor is never claimed again, so checks
// of one monitor never overlap, also across instances; a crashed worker's lease simply runs out.
// Recording the result clears the lease and sets the next due time: the previous due time plus
// the interval while healthy (a fixed grid; from now with +-5% jitter when that has passed), the
// retry delay (min(interval, 20s)) while failures are tolerated (retries). A down monitor keeps its
// interval: uptime is the share of passed checks, so checking less often while down would hide
// downtime. Checks starting more than lateAfter past their due time are logged (warnLate). While
// more monitors are due than slots are free, each finished check claims the next one at once.
//
// State machine (transition): a failed check counts into fail_streak; more than `retries` failures
// in a row make the monitor down. A passing check makes it up, or degraded when it passed but was
// slow (maxResponseMs) or its certificate is about to expire. Entering down or degraded opens an
// incident (one open per monitor) with the check message as cause; leaving it resolves the
// incident. Opening sends a down/degraded alert, resolving into up a recovery alert (alerts.go), unless
// the monitor is in a maintenance window (the incident is still recorded; if it is still open when
// the window ends, the next check sends its alert; the recovery of an incident alerted before the
// window is sent).

const (
	maxConcurrent = 64
	maxTests      = 8
	schedulerTick = time.Second
	retryDelay    = 20 * time.Second
	lateAfter     = 10 * time.Second // a check starting later than this past its due time is logged (warnLate)
)

func (m *Module) runScheduler(ctx context.Context) {
	t := time.NewTicker(schedulerTick)
	defer t.Stop()
	for {
		if err := m.dispatch(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("uptime scheduler", "err", err)
		}
		var freed <-chan struct{} // nil (never ready) unless more monitors may be due
		if m.backlog.Load() {
			freed = m.freed
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-freed:
		}
	}
}

const isDue = `NOT paused AND type <> 'group' AND next_check_at <= now() AND (lease_until IS NULL OR lease_until < now())`

// dispatch claims due monitors for the free worker slots and starts their checks. The organization
// with the fewest running checks comes first, so one with many timing-out targets delays only itself.
func (m *Module) dispatch(ctx context.Context) error {
	free := cap(m.slots) - len(m.slots)
	if free <= 0 {
		return nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.monitors m SET lease_until = now() + make_interval(secs => m.timeout_s + 30)
		FROM (SELECT id, next_check_at FROM uptime.monitors WHERE `+isDue+` AND id IN (SELECT id FROM (
				SELECT m.id, m.next_check_at, coalesce(b.n, 0) + row_number() OVER (PARTITION BY m.org_id ORDER BY m.next_check_at) AS turn
				FROM uptime.monitors m LEFT JOIN (SELECT org_id, count(*) AS n FROM uptime.monitors WHERE lease_until > now() GROUP BY org_id) b ON b.org_id = m.org_id
				WHERE `+isDue+`) q ORDER BY turn, next_check_at LIMIT $1)
			FOR UPDATE SKIP LOCKED) c
		WHERE m.id = c.id RETURNING `+monitorCols+`, extract(epoch FROM now() - c.next_check_at)::float8, c.next_check_at, m.updated_at`, free)
	claimed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		monitor
		Late       float64 // seconds past its due time
		Due, Saved time.Time
	}])
	m.backlog.Store(err == nil && len(claimed) == free)
	if err != nil {
		return fmt.Errorf("claim monitors: %w", err)
	}
	now := time.Now()
	if now.Sub(m.lastClaim) > lateAfter {
		m.resumedAt = now
	}
	m.lastClaim = now
	late, worst := 0, 0.0
	for _, c := range claimed {
		if c.Late > lateAfter.Seconds() {
			late, worst = late+1, max(worst, c.Late)
		}
	}
	m.warnLate(late, worst)
	resumed := m.resumedAt
	for _, c := range claimed {
		mon := c.monitor
		mon.claimedDue, mon.claimedSaved = c.Due, c.Saved
		m.slots <- struct{}{}
		m.wg.Go(func() {
			defer func() {
				<-m.slots
				select {
				case m.freed <- struct{}{}:
				default:
				}
			}()
			if mon.Type == "heartbeat" && mon.claimedDue.Before(resumed) {
				m.excuse(ctx, mon)
				return
			}
			m.process(ctx, mon)
		})
	}
	return nil
}

// excuse gives a heartbeat a new deadline: its last one passed while Pulseward (or its database) was
// down, when no ping could arrive, so a missing one says nothing about the job.
func (m *Module) excuse(ctx context.Context, mon monitor) {
	if _, err := m.deps.Pool.Exec(context.WithoutCancel(ctx), `UPDATE uptime.monitors SET lease_until = NULL, next_check_at = $2
		WHERE id = $1 AND next_check_at = $3`, mon.ID, heartbeatDeadline(mon, time.Now()), mon.claimedDue); err != nil {
		m.deps.Log.Error("excuse heartbeat", "monitor", mon.ID, "err", err)
	}
}

// warnLate logs, at most once a minute, that claimed checks started more than lateAfter past their
// due time: the worker slots cannot keep up (many slow or timing-out checks), so every monitor's
// checks drift. Add instances or shorten timeouts.
func (m *Module) warnLate(late int, worst float64) {
	now := time.Now().Unix()
	if late == 0 || now-m.lateWarn.Load() < 60 || !m.lateWarn.CompareAndSwap(m.lateWarn.Load(), now) {
		return
	}
	m.deps.Log.Warn("uptime checks started late: worker slots busy, or no instance was running", "late", late, "worstSeconds", int(worst),
		"busySlots", len(m.slots), "slots", maxConcurrent)
}

// process runs one claimed monitor's check and records it.
func (m *Module) process(ctx context.Context, mon monitor) {
	src := srcCheck
	var r result
	if mon.Type == "heartbeat" {
		src, r = srcMissed, down(missedMsg)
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
	case streak > 0 && mon.RetryInterval > 0:
		d = time.Duration(mon.RetryInterval) * time.Second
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

var statusCode = map[int]string{resDown: "down", resUp: "up", resDegraded: "degraded", resPending: "pending"}

// selfAndGroups is the uuid array of the monitor aliased m and every group above it (UNION, not
// UNION ALL: ends even if concurrent edits made a cycle).
const selfAndGroups = `ARRAY(WITH RECURSIVE up (id, parent_id) AS (SELECT m.id, m.parent_id
	UNION SELECT g.id, g.parent_id FROM up JOIN uptime.monitors g ON g.id = up.parent_id) SELECT id FROM up)`

// inMaintenance is true for the monitor aliased m while a maintenance window covers it (directly,
// through a group above it, or as one of all the project's monitors).
const inMaintenance = `EXISTS (SELECT 1 FROM uptime.maintenance_windows w WHERE w.project_id = m.project_id AND w.occ_start <= now()
	AND w.occ_end > now() AND (cardinality(w.monitor_ids) = 0 OR w.monitor_ids && ` + selfAndGroups + `))`

// record stores a result and applies the state machine, incidents and alerts in one transaction.
func (m *Module) record(ctx context.Context, mon monitor, r result, src string) error {
	// What the target sent must not fail the statements below: the failure would never be recorded.
	r.Msg = cleanText(r.Msg)
	if r.TLS != nil {
		t := *r.TLS
		t.Subject, t.Issuer, t.Error, t.DNSNames = cleanText(t.Subject), cleanText(t.Issuer), cleanText(t.Error), slices.Clone(t.DNSNames)
		for i := range t.DNSNames {
			t.DNSNames[i] = cleanText(t.DNSNames[i])
		}
		r.TLS = &t
	}
	var alerts []pendingAlert
	var checked, statusChanged bool // a result row was stored; the monitor's status changed
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var (
			status        string
			streak        int
			paused, maint bool
			due, saved    time.Time
			lastStart     *time.Time
			oldPrint      string
			now           = time.Now()
			releaseOnly   = func() error {
				_, err := tx.Exec(ctx, `UPDATE uptime.monitors SET lease_until = NULL WHERE id = $1`, mon.ID)
				return err
			}
			scheduled        = src == srcCheck || src == srcMissed
			openID, openKn   string
			oldHash, oldText *string
		)
		err := tx.QueryRow(ctx, `SELECT m.status, m.fail_streak, m.paused, m.next_check_at, m.last_start_at, coalesce(m.tls_info->>'fingerprint', ''),
				`+inMaintenance+`, m.content_hash, m.content, m.updated_at
			FROM uptime.monitors m WHERE m.id = $1 FOR UPDATE OF m`, mon.ID).Scan(&status, &streak, &paused, &due, &lastStart, &oldPrint, &maint, &oldHash, &oldText, &saved)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted meanwhile
		}
		if err != nil {
			return fmt.Errorf("lock monitor: %w", err)
		}
		if paused && scheduled || src == srcMissed && due.After(now) {
			return releaseOnly() // paused during the check, or a ping arrived meanwhile
		}
		if scheduled && !mon.claimedSaved.IsZero() && !saved.Equal(mon.claimedSaved) {
			return releaseOnly() // edited during the check: the result is of the old settings, the new ones are due
		}
		if src == srcPing && r.Ms == nil && lastStart != nil && now.Sub(*lastStart) < 24*time.Hour {
			ms := int(now.Sub(*lastStart).Milliseconds())
			r.Ms = &ms
		}

		newStatus, newStreak := transition(status, streak, mon.Retries, r.Status)
		var msg *string
		if r.Status != resUp {
			msg = &r.Msg
		}
		stored := r.Status
		if r.Status == resDown && newStreak <= mon.Retries && status != "down" {
			stored = resPending // tolerated by the retries: not down (in uptime, bars and charts)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO uptime.check_results (monitor_id, checked_at, status, response_ms, message) VALUES ($1, $2, $3, $4, $5)`,
			mon.ID, now, stored, r.Ms, msg); err != nil {
			return fmt.Errorf("insert result: %w", err)
		}
		checked = true
		var timed, ms int
		if r.Ms != nil {
			timed, ms = 1, *r.Ms
		}
		if _, err := tx.Exec(ctx, `INSERT INTO uptime.daily_stats AS d (monitor_id, day, up, down, degraded, sum_ms, timed, min_ms, max_ms)
			VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, $3, $4, $5, $6, $7, $8, $8)
			ON CONFLICT (monitor_id, day) DO UPDATE SET up = d.up + EXCLUDED.up, down = d.down + EXCLUDED.down,
				degraded = d.degraded + EXCLUDED.degraded, sum_ms = d.sum_ms + EXCLUDED.sum_ms, timed = d.timed + EXCLUDED.timed,
				min_ms = LEAST(d.min_ms, EXCLUDED.min_ms), max_ms = GREATEST(d.max_ms, EXCLUDED.max_ms)`,
			mon.ID, now, b2i(stored == resUp || stored == resPending), b2i(stored == resDown), b2i(stored == resDegraded), ms, timed, r.Ms); err != nil {
			return fmt.Errorf("daily stats: %w", err)
		}

		if newStatus != status {
			err := tx.QueryRow(ctx, `SELECT id::text, kind FROM uptime.incidents WHERE monitor_id = $1 AND resolved_at IS NULL`, mon.ID).Scan(&openID, &openKn)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("open incident: %w", err)
			}
			if openID != "" && newStatus != openKn {
				var started time.Time
				var number int64
				if err := tx.QueryRow(ctx, `UPDATE uptime.incidents SET resolved_at = $2 WHERE id = $1 RETURNING started_at, number`, openID, now).Scan(&started, &number); err != nil {
					return fmt.Errorf("resolve incident: %w", err)
				}
				inc := incidentInfo{ID: openID, Number: number, Kind: openKn, StartedAt: started, ResolvedAt: &now}
				// The recovery is sent in a maintenance window too, for an incident alerted before it (alert
				// checks that): whoever got the alert must not go on believing it. Nothing announces a
				// degraded state there, so easing into it counts as recovery.
				if newStatus == "up" || openKn == "down" && maint {
					alerts = append(alerts, pendingAlert{"up", inc})
				} else if openKn == "down" {
					alerts = append(alerts, pendingAlert{"eased", inc})
				}
				openID = ""
			}
			if (newStatus == "down" || newStatus == "degraded") && openID == "" {
				inc := incidentInfo{Kind: newStatus, Cause: r.Msg, StartedAt: now}
				if err := tx.QueryRow(ctx, `WITH n AS (INSERT INTO uptime.incident_counters (project_id, last_number) VALUES ($1, 1)
						ON CONFLICT (project_id) DO UPDATE SET last_number = uptime.incident_counters.last_number + 1 RETURNING last_number)
					INSERT INTO uptime.incidents (project_id, monitor_id, kind, cause, started_at, number)
					SELECT $1, $2, $3, $4, $5, last_number FROM n RETURNING id::text, number`, mon.ProjectID, mon.ID, newStatus, r.Msg, now).Scan(&inc.ID, &inc.Number); err != nil {
					return fmt.Errorf("open incident: %w", err)
				}
				if !maint {
					alerts = append(alerts, pendingAlert{newStatus, inc})
				}
			}
		} else if (status == "down" && r.Status == resDown || status == "degraded" && r.Status == resDegraded) && !maint {
			// Still down or degraded, unless acknowledged: send the alert the incident has not had yet (it
			// opened in a maintenance window, or sending failed), else repeat a down alert every
			// ResendEvery down checks.
			inc := incidentInfo{Kind: status}
			var notified bool
			err := tx.QueryRow(ctx, `SELECT id::text, number, cause, started_at, notified_at IS NOT NULL FROM uptime.incidents
				WHERE monitor_id = $1 AND resolved_at IS NULL AND acknowledged_at IS NULL`,
				mon.ID).Scan(&inc.ID, &inc.Number, &inc.Cause, &inc.StartedAt, &notified)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("open incident: %w", err)
			}
			k := newStreak - mon.Retries - 1
			switch {
			case inc.ID == "":
			case !notified:
				alerts = append(alerts, pendingAlert{status, inc})
			case status == "down" && mon.ResendEvery > 0 && k > 0 && k%mon.ResendEvery == 0:
				alerts = append(alerts, pendingAlert{"reminder", inc})
			}
		}
		if r.TLS != nil && oldPrint != "" && r.TLS.Fingerprint != oldPrint && scheduled && !maint {
			alerts = append(alerts, pendingAlert{"cert_changed", incidentInfo{Cause: fmt.Sprintf("New certificate for %s issued by %s, valid until %s",
				cmp(r.TLS.Subject, tlsHost(mon)), r.TLS.Issuer, r.TLS.NotAfter.UTC().Format(time.DateOnly)), StartedAt: now}})
		}

		if r.Content != nil && r.Status != resDown && scheduled {
			a, err := noteChange(ctx, tx, mon, oldHash, oldText, r.Content, now)
			if err != nil {
				return err
			}
			if a != nil && !maint {
				alerts = append(alerts, *a)
			}
		}

		next := now.Add(nextDelay(mon, newStatus, newStreak))
		// A healthy or down monitor keeps its grid (due + interval), so check duration and the scheduler
		// tick do not add up; when that point has passed already, it starts again from now.
		if grid := due.Add(time.Duration(mon.Interval) * time.Second); src == srcCheck && (newStreak == 0 || newStatus == "down") && grid.After(now) {
			next = grid
		}
		if src == srcCheck && !mon.claimedDue.IsZero() && !due.Equal(mon.claimedDue) && due.Before(next) {
			next = due // "Check now" during the check
		}
		if mon.Type == "heartbeat" {
			next = heartbeatDeadline(mon, now)
		}
		var expires *time.Time
		if r.TLS != nil {
			expires = &r.TLS.NotAfter
		}
		isPing := src == srcPing || src == srcFail
		if _, err := tx.Exec(ctx, `UPDATE uptime.monitors SET status = $2,
				status_since = CASE WHEN status <> $2 THEN $3 ELSE status_since END,
				fail_streak = $4, last_check_at = $3, last_response_ms = $5, last_message = $6,
				tls_expires_at = COALESCE($7, tls_expires_at), tls_info = COALESCE($11, tls_info), next_check_at = $8,
				lease_until = CASE WHEN $9 THEN NULL ELSE lease_until END,
				last_ping_at = CASE WHEN $10 THEN $3 ELSE last_ping_at END,
				last_start_at = CASE WHEN $10 THEN NULL ELSE last_start_at END
			WHERE id = $1`, mon.ID, newStatus, now, newStreak, r.Ms, r.Msg, expires, next, scheduled, isPing, r.TLS); err != nil {
			return fmt.Errorf("update monitor: %w", err)
		}
		statusChanged = newStatus != status
		if statusChanged && mon.ParentID != nil {
			return rollup(ctx, tx, *mon.ParentID)
		}
		return nil
	})
	if err == nil {
		if statusChanged {
			m.counts.drop(mon.ID)
		}
		m.alert(ctx, mon, alerts) // after the commit: Notify only enqueues, but a rollback must not alert
		if checked {
			m.deps.Usage.Record(mon.OrgID, mon.ProjectID, "uptime", kernel.UnitChecks, 1)
		}
	}
	return err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type incidentInfo struct {
	ID         string     `json:"id"`
	ShortID    string     `json:"shortId,omitempty"` // set by notification from Number
	Number     int64      `json:"-"`
	Kind       string     `json:"kind"`
	Cause      string     `json:"cause"`
	StartedAt  time.Time  `json:"startedAt"`
	ResolvedAt *time.Time `json:"resolvedAt"`
}

// target describes what a monitor checks, e.g. its URL or host:port (never secrets).
func target(mon monitor) string {
	c := mon.Config
	switch mon.Type {
	case "http", "websocket", "change":
		return c.URL
	case "tcp", "grpc", "smtp", "postgres", "mysql", "redis":
		return fmt.Sprintf("%s:%d", c.Host, c.Port)
	case "tls":
		return fmt.Sprintf("%s:%d", c.Host, cmpInt(c.Port, 443))
	case "ping":
		return c.Host
	case "dns":
		t := c.RecordType + " " + c.Host
		if c.Resolver != "" {
			t += " @" + c.Resolver
		}
		return t
	case "group":
		return "group"
	}
	if c.Cron != "" {
		return "cron " + c.Cron
	}
	return "every " + strings.TrimSuffix(strings.TrimSuffix((time.Duration(mon.Interval)*time.Second).String(), "0s"), "0m") // 2m, 1h
}
