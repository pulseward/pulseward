package uptime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Housekeeping, every minute and under an advisory lock (one instance at a time): day partitions
// of check_results from the retention cutoff to two days ahead, dropping older ones; response time
// percentiles of today and yesterday into daily_stats; cleanup of old daily stats; the next
// occurrence of recurring maintenance windows; push ping cleanup. Then reminders
// for monitors still down (alerts.go, claimed per incident).

const (
	housekeepEvery  = time.Minute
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
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", housekeepLock).Scan(&ok); err != nil || !ok {
			return err
		}
		now := time.Now().UTC()
		if err := m.partitions(ctx, tx, now); err != nil {
			return err
		}
		if err := percentiles(ctx, tx, now); err != nil {
			return err
		}
		if err := m.refreshOccurrences(ctx, tx, now); err != nil {
			return err
		}
		// Push pings: the retention period, at most 1000 per monitor.
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.pings WHERE received_at < $1`, now.AddDate(0, 0, -m.retention)); err != nil {
			return fmt.Errorf("ping cleanup: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.pings p USING (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY monitor_id
				ORDER BY received_at DESC) AS n FROM uptime.pings) x WHERE n > 1000) old WHERE p.id = old.id`); err != nil {
			return fmt.Errorf("ping cap: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.daily_stats WHERE day < $1`, now.AddDate(0, 0, -statsHistory)); err != nil {
			return fmt.Errorf("stats cleanup: %w", err)
		}
		return nil
	})
	if err == nil {
		err = m.remind(ctx)
	}
	if err != nil && ctx.Err() == nil {
		m.deps.Log.Error("uptime housekeeping", "err", err)
	}
}

func day(t time.Time) time.Time {
	y, mo, d := t.UTC().Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
}

func partitionName(d time.Time) string { return "check_results_p" + d.Format("20060102") }

// partitions creates missing day partitions up to two days ahead and drops those before the cutoff.
// ponytail: DROP takes a short exclusive lock on the parent; switch to DETACH CONCURRENTLY if it shows.
func (m *Module) partitions(ctx context.Context, tx pgx.Tx, now time.Time) error {
	rows, _ := tx.Query(ctx, `SELECT c.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent
		JOIN pg_namespace n ON n.oid = p.relnamespace WHERE n.nspname = 'uptime' AND p.relname = 'check_results'`)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list partitions: %w", err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	cutoff := day(now).AddDate(0, 0, -m.retention)
	for d := cutoff; !d.After(day(now).AddDate(0, 0, partitionsAhead)); d = d.AddDate(0, 0, 1) {
		if name := partitionName(d); !have[name] {
			// Names and bounds come from dates, never from input.
			if _, err := tx.Exec(ctx, fmt.Sprintf("CREATE TABLE uptime.%s PARTITION OF uptime.check_results FOR VALUES FROM ('%s') TO ('%s')",
				name, d.Format(time.RFC3339), d.AddDate(0, 0, 1).Format(time.RFC3339))); err != nil {
				return fmt.Errorf("create partition %s: %w", name, err)
			}
		}
	}
	for name := range have {
		if strings.HasPrefix(name, "check_results_p") && name < partitionName(cutoff) {
			if _, err := tx.Exec(ctx, "DROP TABLE uptime."+pgx.Identifier{name}.Sanitize()); err != nil {
				return fmt.Errorf("drop partition %s: %w", name, err)
			}
		}
	}
	return nil
}

// percentiles recomputes the response time percentiles of today and yesterday from raw results.
func percentiles(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE uptime.daily_stats d SET p50_ms = x.p50, p95_ms = x.p95, p99_ms = x.p99
		FROM (SELECT monitor_id, (checked_at AT TIME ZONE 'UTC')::date AS day,
				percentile_disc(0.5) WITHIN GROUP (ORDER BY response_ms) AS p50,
				percentile_disc(0.95) WITHIN GROUP (ORDER BY response_ms) AS p95,
				percentile_disc(0.99) WITHIN GROUP (ORDER BY response_ms) AS p99
			FROM uptime.check_results WHERE checked_at >= $1 AND response_ms IS NOT NULL GROUP BY 1, 2) x
		WHERE d.monitor_id = x.monitor_id AND d.day = x.day`, day(now).AddDate(0, 0, -1))
	if err != nil {
		return fmt.Errorf("percentiles: %w", err)
	}
	return nil
}
