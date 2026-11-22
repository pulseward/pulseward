package observe

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Day partitions <table>_pYYYYMMDD (UTC days). ensurePartitions creates every day from the
// retention cutoff to two days ahead; dropPartitions drops days before the cutoff. Ingestion
// rejects timestamps before the cutoff, so every accepted row has a partition.

var partitioned = []string{"logs", "spans", "metric_points"}

const (
	partitionsAhead = 2
	partitionEvery  = time.Hour
	partitionLock   = 7_311_043 // advisory lock key: one instance manages partitions at a time
)

func (m *Module) runPartitions(ctx context.Context) error {
	t := time.NewTicker(partitionEvery)
	defer t.Stop()
	for {
		now := time.Now()
		created, err := m.ensurePartitions(ctx, now)
		var dropped int
		if err == nil {
			dropped, err = m.dropPartitions(ctx, now)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			m.deps.Log.Error("observe partitions", "err", err)
		} else if created+dropped > 0 {
			m.deps.Log.Info("observe partitions", "created", created, "dropped", dropped)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func partitionName(table string, d time.Time) string { return table + "_p" + d.Format("20060102") }

// existing returns the partition names of the partitioned tables.
func existing(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	rows, _ := tx.Query(ctx, `SELECT c.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent
		JOIN pg_namespace n ON n.oid = p.relnamespace
		WHERE n.nspname = 'observe' AND p.relname = ANY($1)`, partitioned)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list partitions: %w", err)
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

func (m *Module) ensurePartitions(ctx context.Context, now time.Time) (int, error) {
	created := 0
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", partitionLock); err != nil {
			return err
		}
		have, err := existing(ctx, tx)
		if err != nil {
			return err
		}
		last := day(now).AddDate(0, 0, partitionsAhead)
		for d := m.window(now).cutoff; !d.After(last); d = d.AddDate(0, 0, 1) {
			for _, t := range partitioned {
				name := partitionName(t, d)
				if have[name] {
					continue
				}
				// Names and bounds come from constants and dates, never from input.
				sql := fmt.Sprintf("CREATE TABLE observe.%s PARTITION OF observe.%s FOR VALUES FROM ('%s') TO ('%s')",
					name, t, d.Format(time.RFC3339), d.AddDate(0, 0, 1).Format(time.RFC3339))
				if _, err := tx.Exec(ctx, sql); err != nil {
					return fmt.Errorf("create partition %s: %w", name, err)
				}
				created++
			}
		}
		return nil
	})
	return created, err
}

// dropPartitions drops partitions of days before the retention cutoff.
// ponytail: DROP takes a short exclusive lock on the parent, waiting for running queries; switch
// to DETACH PARTITION CONCURRENTLY first if that wait ever shows up in ingest latency.
func (m *Module) dropPartitions(ctx context.Context, now time.Time) (int, error) {
	cutoff := partitionName("", m.window(now).cutoff)
	dropped := 0
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", partitionLock); err != nil {
			return err
		}
		have, err := existing(ctx, tx)
		if err != nil {
			return err
		}
		for name := range have {
			i := strings.LastIndex(name, "_p")
			if i < 0 || name[i:] >= cutoff { // "_pYYYYMMDD" compares like the date
				continue
			}
			if _, err := tx.Exec(ctx, "DROP TABLE observe."+pgx.Identifier{name}.Sanitize()); err != nil {
				return fmt.Errorf("drop partition %s: %w", name, err)
			}
			dropped++
		}
		return nil
	})
	return dropped, err
}
