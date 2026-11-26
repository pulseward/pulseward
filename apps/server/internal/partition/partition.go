// Package partition manages day partitions <table>_pYYYYMMDD (UTC days) of range-partitioned
// tables. Each module keeps its own schema, tables, lock key and schedule.
package partition

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Set is one module's partitioned tables. Schema and Tables are constants, never input.
type Set struct {
	Schema string
	Tables []string
	Lock   int64 // advisory lock key for the *Locked methods: one instance manages partitions at a time
}

// Name is the partition of table for day d.
func Name(table string, d time.Time) string { return table + "_p" + d.Format("20060102") }

// IsMissing reports a row whose time has no partition yet (first start, or Run has not caught up).
func IsMissing(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23514" && strings.Contains(pe.Message, "no partition")
}

// Existing returns the partition names of the set's tables.
func (s Set) Existing(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	rows, _ := tx.Query(ctx, `SELECT c.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent
		JOIN pg_namespace n ON n.oid = p.relnamespace
		WHERE n.nspname = $1 AND p.relname = ANY($2)`, s.Schema, s.Tables)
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

// Ensure creates the missing partitions of every day from first to last (UTC midnights, inclusive).
func (s Set) Ensure(ctx context.Context, tx pgx.Tx, first, last time.Time) (int, error) {
	have, err := s.Existing(ctx, tx)
	if err != nil {
		return 0, err
	}
	created := 0
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		for _, t := range s.Tables {
			name := Name(t, d)
			if have[name] {
				continue
			}
			// Names and bounds come from constants and dates, never from input.
			sql := fmt.Sprintf("CREATE TABLE %s.%s PARTITION OF %s.%s FOR VALUES FROM ('%s') TO ('%s')",
				s.Schema, name, s.Schema, t, d.Format(time.RFC3339), d.AddDate(0, 0, 1).Format(time.RFC3339))
			if _, err := tx.Exec(ctx, sql); err != nil {
				return created, fmt.Errorf("create partition %s: %w", name, err)
			}
			created++
		}
	}
	return created, nil
}

// Drop drops the partitions of days before cutoff.
// ponytail: DROP takes a short exclusive lock on the parent, waiting for running queries; switch
// to DETACH PARTITION CONCURRENTLY first if that wait ever shows up in ingest latency.
func (s Set) Drop(ctx context.Context, tx pgx.Tx, cutoff time.Time) (int, error) {
	have, err := s.Existing(ctx, tx)
	if err != nil {
		return 0, err
	}
	limit := Name("", cutoff)
	dropped := 0
	for name := range have {
		i := strings.LastIndex(name, "_p")
		if i < 0 || name[i:] >= limit { // "_pYYYYMMDD" compares like the date
			continue
		}
		if _, err := tx.Exec(ctx, "DROP TABLE "+s.Schema+"."+pgx.Identifier{name}.Sanitize()); err != nil {
			return dropped, fmt.Errorf("drop partition %s: %w", name, err)
		}
		dropped++
	}
	return dropped, nil
}

// locked runs fn in a transaction holding the set's advisory lock.
func (s Set) locked(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (int, error)) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", s.Lock); err != nil {
			return err
		}
		var err error
		n, err = fn(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// EnsureLocked is Ensure in its own transaction under the set's lock.
func (s Set) EnsureLocked(ctx context.Context, pool *pgxpool.Pool, first, last time.Time) (int, error) {
	return s.locked(ctx, pool, func(tx pgx.Tx) (int, error) { return s.Ensure(ctx, tx, first, last) })
}

// DropLocked is Drop in its own transaction under the set's lock.
func (s Set) DropLocked(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (int, error) {
	return s.locked(ctx, pool, func(tx pgx.Tx) (int, error) { return s.Drop(ctx, tx, cutoff) })
}

// Run ensures the partitions from first to last (as bounds returns them for now) and drops those
// before first, at once and then every interval, until ctx ends.
func (s Set) Run(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, every time.Duration, bounds func(now time.Time) (first, last time.Time)) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		first, last := bounds(time.Now())
		created, err := s.EnsureLocked(ctx, pool, first, last)
		var dropped int
		if err == nil {
			dropped, err = s.DropLocked(ctx, pool, first)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Error(s.Schema+" partitions", "err", err)
		} else if created+dropped > 0 {
			log.Info(s.Schema+" partitions", "created", created, "dropped", dropped)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
