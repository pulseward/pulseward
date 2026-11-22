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
// percentiles of today and yesterday into daily_stats; reminders for monitors still down; cleanup
// of old deliveries and daily stats.

const (
	housekeepEvery  = time.Minute
	partitionsAhead = 2
	housekeepLock   = 7_311_087 // advisory lock key
	deliveryHistory = 7 * 24 * time.Hour
	statsHistory    = 400 // days of daily_stats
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
		if err := m.reminders(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.alert_deliveries WHERE created_at < $1 AND status <> 'pending'`, now.Add(-deliveryHistory)); err != nil {
			return fmt.Errorf("delivery cleanup: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.daily_stats WHERE day < $1`, now.AddDate(0, 0, -statsHistory)); err != nil {
			return fmt.Errorf("stats cleanup: %w", err)
		}
		return nil
	})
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

// reminders enqueues a reminder per channel with remind_minutes for every open down incident
// (outside maintenance) whose last delivery to that channel is older than that.
func (m *Module) reminders(ctx context.Context, tx pgx.Tx) error {
	rows, _ := tx.Query(ctx, `SELECT `+monitorCols+`, i.id::text, i.cause, i.started_at, c.id::text
		FROM uptime.incidents i JOIN uptime.monitors m ON m.id = i.monitor_id
		JOIN uptime.alert_channels c ON c.project_id = i.project_id AND c.enabled AND c.remind_minutes > 0
		WHERE i.resolved_at IS NULL AND i.kind = 'down' AND NOT m.paused
			AND NOT EXISTS (SELECT 1 FROM uptime.maintenance_windows w WHERE w.project_id = m.project_id AND w.starts_at <= now()
				AND w.ends_at > now() AND (cardinality(w.monitor_ids) = 0 OR m.id = ANY (w.monitor_ids)))
			AND coalesce((SELECT max(d.created_at) FROM uptime.alert_deliveries d WHERE d.incident_id = i.id AND d.channel_id = c.id),
				i.started_at) < now() - make_interval(mins => c.remind_minutes)
		LIMIT 500`)
	type due struct {
		mon     monitor
		inc     incidentInfo
		channel string
	}
	var list []due
	for rows.Next() {
		var d due
		mo := &d.mon
		if err := rows.Scan(&mo.ID, &mo.ProjectID, &mo.OrgSlug, &mo.ProjectSlug, &mo.Name, &mo.Type, &mo.Config, &mo.Interval,
			&mo.Timeout, &mo.Retries, &d.inc.ID, &d.inc.Cause, &d.inc.StartedAt, &d.channel); err != nil {
			rows.Close()
			return fmt.Errorf("scan reminder: %w", err)
		}
		d.inc.Kind = "down"
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("find reminders: %w", err)
	}
	for _, d := range list {
		if _, err := tx.Exec(ctx, `INSERT INTO uptime.alert_deliveries
				(project_id, channel_id, monitor_id, incident_id, event, channel_type, channel_host, payload)
			SELECT project_id, id, $2, $3, 'reminder', type, host, $4 FROM uptime.alert_channels WHERE id = $1`,
			d.channel, d.mon.ID, d.inc.ID, m.alertMessage(d.mon, "reminder", d.inc)); err != nil {
			return fmt.Errorf("enqueue reminder: %w", err)
		}
	}
	return nil
}
