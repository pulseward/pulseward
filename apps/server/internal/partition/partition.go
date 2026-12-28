// SPDX-License-Identifier: AGPL-3.0-only

// Package partition manages day partitions <table>_pYYYYMMDD (UTC days) of range-partitioned
// tables. Each module keeps its own schema, tables, lock key and schedule.
package partition

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Set is one module's partitioned tables. Schema and Tables are constants, never input.
type Set struct {
	Schema string
	Tables []string
	Lock   int64 // advisory lock key for the *Locked methods: one instance manages partitions at a time
	// Archive is asked before retention (DropLocked, OrgRetention) deletes a day; its module is Schema. nil = not archived.
	Archive kernel.Archive
	// Hold is called before DropLocked drops the days before cutoff, to do what has to happen first. It
	// returns which days must stay for now (nil = none). nil = nothing to do.
	Hold func(ctx context.Context, cutoff time.Time) func(day time.Time) bool
}

// MaxDays bounds the retention an instance admin can set for partitioned data: every day is a table
// (with its indexes) per partitioned table, which each query without a time range has to open.
const MaxDays = 365

// maxPerTx partitions are created or dropped in one transaction: each holds several locks until it
// ends, and Postgres' lock table (max_locks_per_transaction) is shared by all connections.
const maxPerTx = 100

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
	return s.ensure(ctx, tx, first, last, math.MaxInt)
}

// ensure is Ensure for at most limit partitions, the newest first: those take the current data.
func (s Set) ensure(ctx context.Context, tx pgx.Tx, first, last time.Time, limit int) (int, error) {
	have, err := s.Existing(ctx, tx)
	if err != nil {
		return 0, err
	}
	created := 0
	for d := last; !d.Before(first); d = d.AddDate(0, 0, -1) {
		for _, t := range s.Tables {
			name := Name(t, d)
			if have[name] {
				continue
			}
			if created == limit {
				return created, nil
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

// drop drops at most limit partitions of days before cutoff, except those of held days ("_pYYYYMMDD").
// DROP takes a short exclusive lock on the parent and waits for running queries, at most lockWait.
func (s Set) drop(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int, held map[string]bool) (int, error) {
	have, err := s.Existing(ctx, tx)
	if err != nil {
		return 0, err
	}
	end := Name("", cutoff)
	dropped := 0
	for name := range have {
		i := strings.LastIndex(name, "_p")
		if i < 0 || name[i:] >= end || held[name[i:]] { // "_pYYYYMMDD" compares like the date
			continue
		}
		if dropped == limit {
			break
		}
		if _, err := tx.Exec(ctx, "DROP TABLE "+s.Schema+"."+pgx.Identifier{name}.Sanitize()); err != nil {
			return dropped, fmt.Errorf("drop partition %s: %w", name, err)
		}
		dropped++
	}
	return dropped, nil
}

const lockWait = 2 * time.Second

// locked runs fn in a transaction holding the set's advisory lock.
func (s Set) locked(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (int, error)) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", s.Lock); err != nil {
			return err
		}
		// Creating and dropping wait for the queries running on the parent, and every insert waits behind
		// them: give up early and try again on the next tick.
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = "+strconv.FormatInt(lockWait.Milliseconds(), 10)); err != nil {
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

// lockedAll repeats locked, with at most maxPerTx partitions each, until none is left.
func (s Set) lockedAll(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (int, error)) (int, error) {
	for total := 0; ; {
		n, err := s.locked(ctx, pool, fn)
		total += n
		if err != nil || n < maxPerTx {
			return total, err
		}
	}
}

// EnsureLocked is Ensure under the set's lock, in transactions of its own.
func (s Set) EnsureLocked(ctx context.Context, pool *pgxpool.Pool, first, last time.Time) (int, error) {
	return s.lockedAll(ctx, pool, func(tx pgx.Tx) (int, error) { return s.ensure(ctx, tx, first, last, maxPerTx) })
}

// DropLocked drops the partitions of days before cutoff under the set's lock, in transactions of its own.
func (s Set) DropLocked(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (int, error) {
	held, heldErr := s.held(ctx, pool, cutoff)
	if held == nil && heldErr != nil {
		return 0, heldErr // which days are held is unknown: drop nothing
	}
	n, err := s.lockedAll(ctx, pool, func(tx pgx.Tx) (int, error) { return s.drop(ctx, tx, cutoff, maxPerTx, held) })
	return n, errors.Join(heldErr, err)
}

// held returns the days before cutoff that Hold keeps or that are still to be archived. A day it cannot
// tell about counts as held.
func (s Set) held(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (map[string]bool, error) {
	var hold func(time.Time) bool
	if s.Hold != nil {
		hold = s.Hold(ctx, cutoff)
	}
	if s.Archive == nil && hold == nil {
		return nil, nil
	}
	var have map[string]bool
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		have, err = s.Existing(ctx, tx)
		return err
	}); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	var errs []error
	for name := range have {
		d, ok := DayOf(name)
		if _, asked := out[Name("", d)]; asked || !ok || !d.Before(cutoff) {
			continue
		}
		if hold != nil && hold(d) {
			out[Name("", d)] = true
			continue
		}
		if s.Archive == nil {
			continue
		}
		projects, err := s.Archive.Held(ctx, s.Schema, d, nil)
		out[Name("", d)] = err != nil || len(projects) > 0
		if err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// DayOf is the day of a partition's name.
func DayOf(name string) (time.Time, bool) {
	i := strings.LastIndex(name, "_p")
	if i < 0 {
		return time.Time{}, false
	}
	d, err := time.Parse("20060102", name[i+2:])
	return d, err == nil
}

// Run ensures the partitions from first to last (as bounds returns them for now) and drops those
// before first, at once and then every interval, until ctx ends.
func (s Set) Run(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, every time.Duration, bounds func(now time.Time) (first, last time.Time)) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		first, last := bounds(time.Now())
		// Dropping comes first and either runs without the other: on a full disk creating fails, and
		// only dropping frees space.
		dropped, dropErr := s.DropLocked(ctx, pool, first)
		created, err := s.EnsureLocked(ctx, pool, first, last)
		err = errors.Join(dropErr, err)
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

// DeleteRows deletes the rows matching filter (an SQL condition whose $1 is arg) from every
// existing partition of the set's days before cutoff, batch rows per statement, partition by
// partition (ctid is only unique within one). For per-org retention shorter than the global one:
// the day partitions still kept for others lose only that org's rows. Returns the deleted count.
func (s Set) DeleteRows(ctx context.Context, pool *pgxpool.Pool, filter string, arg any, cutoff time.Time, batch int) (int64, error) {
	return s.deleteRows(ctx, pool, filter, cutoff, batch, func(time.Time) (any, error) { return arg, nil })
}

// deleteRows is DeleteRows with an arg per day.
func (s Set) deleteRows(ctx context.Context, pool *pgxpool.Pool, filter string, cutoff time.Time, batch int, argOf func(day time.Time) (any, error)) (int64, error) {
	var have map[string]bool
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		have, err = s.Existing(ctx, tx)
		return err
	}); err != nil {
		return 0, err
	}
	limit := Name("", cutoff)
	var total int64
	for name := range have {
		i := strings.LastIndex(name, "_p")
		if i < 0 || name[i:] >= limit {
			continue
		}
		d, ok := DayOf(name)
		if !ok {
			continue
		}
		arg, err := argOf(d)
		if err != nil {
			return total, err
		}
		t := s.Schema + "." + pgx.Identifier{name}.Sanitize()
		for {
			tag, err := pool.Exec(ctx, "DELETE FROM "+t+" WHERE ctid = ANY(ARRAY(SELECT ctid FROM "+t+" WHERE "+filter+" LIMIT $2))", arg, batch)
			if err != nil {
				return total, fmt.Errorf("delete rows of %s: %w", name, err)
			}
			total += tag.RowsAffected()
			if tag.RowsAffected() < int64(batch) {
				break
			}
		}
	}
	return total, nil
}

// OrgRetention applies module's shorter per-org retentions (kernel.Usage.Retention below
// globalDays): DeleteRows with filter, whose $1 is the rule's project IDs (uuid[]), before the
// UTC day the rule's days back from now.
func (s Set) OrgRetention(ctx context.Context, pool *pgxpool.Pool, u kernel.Usage, module string, globalDays int, filter string, now time.Time) (int64, error) {
	rules, err := u.Retention(ctx, module, globalDays)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, r := range rules {
		y, m, d := now.UTC().Date()
		free := map[time.Time][]string{} // by day, which has a partition of every table
		n, err := s.deleteRows(ctx, pool, filter, time.Date(y, m, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -r.Days), retentionBatch, func(day time.Time) (any, error) {
			if s.Archive == nil {
				return r.ProjectIDs, nil
			}
			if ids, ok := free[day]; ok {
				return ids, nil
			}
			held, err := s.Archive.Held(ctx, s.Schema, day, r.ProjectIDs)
			free[day] = slices.DeleteFunc(slices.Clone(r.ProjectIDs), func(p string) bool { return slices.Contains(held, p) })
			return free[day], err
		})
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

const retentionBatch = 10000

// RunOrgRetention calls OrgRetention every `every` until ctx is done. Every instance runs it;
// the deletes are idempotent, so overlapping runs only repeat work.
func (s Set) RunOrgRetention(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, every time.Duration, u kernel.Usage, module string, globalDays func() int, filter string) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := s.OrgRetention(ctx, pool, u, module, globalDays(), filter, time.Now())
		if err != nil && ctx.Err() == nil {
			log.Error(s.Schema+" org retention", "err", err)
		} else if n > 0 {
			log.Info(s.Schema+" org retention", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
