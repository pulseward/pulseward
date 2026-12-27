// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// Housekeeping, every minute and under an advisory lock (one instance at a time): day partitions
// of check_results from the retention cutoff to two days ahead, dropping older ones; the next
// occurrence of recurring maintenance windows; once an hour (cleanupEvery) the cleanup of old daily
// stats, push pings and unconfirmed subscribers. Then reminders for monitors still down (alerts.go,
// claimed per incident) and status page status mails to subscribers (subscribers.go, claimed per
// page). daily_stats.p50_ms/p95_ms/p99_ms are no longer filled: nothing read them.

const (
	housekeepEvery  = time.Minute
	cleanupEvery    = time.Hour // the cleanup deletes scan whole tables
	partitionsAhead = 2
	housekeepLock   = 7_311_087 // advisory lock key
	statsHistory    = 400       // days of daily_stats
)

func (m *Module) runHousekeeping(ctx context.Context) {
	t := time.NewTicker(housekeepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.housekeep(ctx)
	}
}

func (m *Module) housekeep(ctx context.Context) {
	// In a transaction of its own, before anything is created: on a full disk only this frees space.
	if _, err := checkResults.DropLocked(ctx, m.deps.Pool, m.cutoff(time.Now())); err != nil && ctx.Err() == nil {
		m.deps.Log.Error("uptime partitions", "err", err)
	}
	cleaned := false
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", housekeepLock).Scan(&ok); err != nil || !ok {
			return err
		}
		now := time.Now().UTC()
		if err := m.partitions(ctx, tx, now); err != nil {
			return err
		}
		if err := m.refreshOccurrences(ctx, tx, now); err != nil {
			return err
		}
		if time.Since(m.cleanedAt) < cleanupEvery {
			return nil
		}
		// Push pings: the retention period, at most 1000 per monitor.
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.pings WHERE received_at < $1`, now.AddDate(0, 0, -m.retention.Get())); err != nil {
			return fmt.Errorf("ping cleanup: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.pings p USING (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY monitor_id
				ORDER BY received_at DESC) AS n FROM uptime.pings) x WHERE n > 1000) old WHERE p.id = old.id`); err != nil {
			return fmt.Errorf("ping cap: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.daily_stats WHERE day < $1`, now.AddDate(0, 0, -statsHistory)); err != nil {
			return fmt.Errorf("stats cleanup: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.status_subscribers WHERE confirmed_at IS NULL AND created_at < now() - $1::interval`, unconfirmedTTL); err != nil {
			return fmt.Errorf("subscriber cleanup: %w", err)
		}
		cleaned = true
		return nil
	})
	if err == nil && cleaned {
		m.cleanedAt = time.Now() // a failed or skipped (lock held elsewhere) run is retried next minute
	}
	if err == nil {
		err = m.remind(ctx)
	}
	if err == nil {
		err = m.statusMails(ctx)
	}
	if err == nil && time.Since(m.orgRetainAt) >= orgRetentionEvery {
		if err = m.orgRetention(ctx, time.Now()); err == nil {
			m.orgRetainAt = time.Now() // a failed run is retried on the next round
		}
	}
	if err != nil && ctx.Err() == nil {
		m.deps.Log.Error("uptime housekeeping", "err", err)
	}
}

func day(t time.Time) time.Time {
	y, mo, d := t.UTC().Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
}

var checkResults = partition.Set{Schema: "uptime", Tables: []string{"check_results"}, Lock: 7_311_045}

func (m *Module) cutoff(now time.Time) time.Time { return day(now).AddDate(0, 0, -m.retention.Get()) }

// partitions creates missing day partitions up to two days ahead.
func (m *Module) partitions(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, err := checkResults.Ensure(ctx, tx, m.cutoff(now), day(now).AddDate(0, 0, partitionsAhead))
	return err
}
