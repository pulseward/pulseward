// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// What rows of telemetry repeat is stored once (migration 0019): a metric point has a series_id
// (metric_series: name, service, environment, attributes), a log and a span a resource_id (resources). Ingest
// looks the ids up (or creates them) before its transaction, so concurrent exports never wait for each
// other's COPY. last_day is at least the newest day of the rows using one; deleteUnused goes by it.

const (
	// pointsTable is metric_points with the columns of their series.
	pointsTable = `(SELECT s.project_id, s.name, s.service, s.environment, s.attributes, x.*
	FROM observe.metric_series s JOIN observe.metric_points x ON x.series_id = s.id)`
	// withResource joins the resource of logs or spans t as r.resource, for queries that need it of every row:
	// several times faster than resourceOf.
	withResource = " JOIN observe.resources r ON r.id = t.resource_id"
)

// resourceOf is the resource of log or span t.
func resourceOf(t string) string {
	return "(SELECT r.resource FROM observe.resources r WHERE r.id = " + t + ".resource_id)"
}

// resourceMatch is a query argument: the ids of the projects' resources that contain one of has (JSON), or
// have key, or whose value of key is a number for which op (an operator, never input) and num hold.
type resourceMatch struct {
	projects []string
	has      []string
	key, op  string
	num      float64
}

// resourceIs is the condition that the resource of log or span t matches x. m.db looks the ids up first: with
// a subquery instead, Postgres cannot tell how few rows match and does not use the logs' indexes.
func resourceIs(a *args, t string, x resourceMatch) string {
	return t + ".resource_id = ANY(" + a.add(x) + "::bigint[])"
}

// resolver replaces the resourceMatch arguments of queries by the ids.
type resolver struct{ querier }

func (r resolver) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	return r.querier.Query(ctx, sql, r.resolve(ctx, a)...)
}

func (r resolver) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	return r.querier.QueryRow(ctx, sql, r.resolve(ctx, a)...)
}

func (r resolver) resolve(ctx context.Context, a []any) []any {
	out := slices.Clone(a) // callers reuse theirs
	for i, v := range a {
		x, ok := v.(resourceMatch)
		if !ok {
			continue
		}
		cond, qa := "resource @> ANY($2::text[]::jsonb[])", []any{x.projects, x.has}
		if x.op != "" {
			cond, qa = "CASE WHEN resource->>$2 ~ "+numericText+" THEN (resource->>$2)::float8 "+x.op+" $3 END", []any{x.projects, x.key, x.num}
		} else if x.key != "" {
			cond, qa = "resource ? $2", []any{x.projects, x.key}
		}
		rows, _ := r.querier.Query(ctx, "SELECT id FROM observe.resources WHERE project_id = ANY($1::uuid[]) AND "+cond, qa...)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			out[i] = fmt.Errorf("find resources: %w", err) // no value of a query: it fails with this
			continue
		}
		out[i] = ids
	}
	return out
}

// shared is a table of values that rows refer to; key hashes cols of alias t.
type shared struct {
	table, key  string
	cols, types []string
}

var (
	seriesTable = shared{"observe.metric_series", "md5(jsonb_build_array(t.name, t.service, t.environment, t.attributes)::text)::uuid",
		[]string{"name", "service", "environment", "attributes"}, []string{"text", "text", "text", "jsonb"}}
	resourceTable = shared{"observe.resources", "md5(t.resource::text)::uuid", []string{"resource"}, []string{"jsonb"}}
)

// add inserts the rows of source (project_id, key, cols, day; distinct keys), or moves their last_day.
func (s shared) add(source string) string {
	cols := strings.Join(s.cols, ", ")
	return "INSERT INTO " + s.table + " AS s (project_id, key, " + cols + ", last_day) " + source +
		" ON CONFLICT (project_id, key) DO UPDATE SET last_day = GREATEST(s.last_day, EXCLUDED.last_day)"
}

// ids returns the id of each value of a project, creating the missing ones. vals has one slice per
// column, days the newest day each is used on.
func (s shared) ids(ctx context.Context, m *Module, projectID string, vals [][]string, days []time.Time) ([]int64, error) {
	if len(days) == 0 {
		return nil, nil
	}
	a := args{projectID, days}
	from := ""
	for i, v := range vals {
		from += a.add(v) + "::text[]::" + s.types[i] + "[], "
	}
	cols := strings.Join(s.cols, ", ")
	// Rows are written only for a new value or the first use on a day. Sorted: no deadlocks.
	rows, _ := m.deps.Pool.Query(ctx, `WITH x AS MATERIALIZED (SELECT t.*, `+s.key+` AS key FROM unnest(`+from+`$2::date[]) WITH ORDINALITY t(`+cols+`, day, i)),
		added AS (`+s.add(`SELECT DISTINCT ON (x.key) $1::uuid, x.key, x.`+strings.Join(s.cols, ", x.")+`, x.day FROM x
			WHERE NOT EXISTS (SELECT 1 FROM `+s.table+` h WHERE h.project_id = $1::uuid AND h.key = x.key AND h.last_day >= x.day) ORDER BY x.key, x.day DESC`)+`
			RETURNING s.id, s.key)
		SELECT COALESCE(added.id, h.id) FROM x LEFT JOIN added ON added.key = x.key LEFT JOIN `+s.table+` h ON h.project_id = $1::uuid AND h.key = x.key ORDER BY x.i`, a...)
	out, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("ids of %s: %w", s.table, err)
	}
	return out, nil
}

// internBytes is how much of the values intern holds before it looks up their ids.
const internBytes = 8 << 20

// intern returns the id of every row's shared value: texts are its columns but the last, obj the last one, an
// attribute map, at the row's time. A request's points may repeat large attributes 100000 times: only
// distinct values are held, by their hash once their ids are known.
func (s shared) intern(ctx context.Context, m *Module, projectID string, rows [][]any, value func(row []any) (texts []string, obj map[string]any, at time.Time)) ([]int64, error) {
	index := map[[sha256.Size]byte]int{} // to days and ids
	same := map[uintptr]int{}            // rows of one resource share its map, which is then encoded once
	var ids []int64
	var days []time.Time
	vals, size := make([][]string, len(s.cols)), 0
	flush := func() error {
		got, err := s.ids(ctx, m, projectID, vals, days[len(ids):])
		if err != nil {
			return err
		}
		ids = append(ids, got...)
		vals, size = make([][]string, len(s.cols)), 0
		return nil
	}
	pos := make([]int, len(rows))
	for i, row := range rows {
		texts, obj, at := value(row)
		ptr := reflect.ValueOf(obj).Pointer() // the rows keep the maps alive: no address is reused
		n, ok := same[ptr]
		if !ok || len(texts) > 0 || (n < len(ids) && day(at).After(days[n])) {
			b, err := json.Marshal(obj)
			if err != nil {
				return nil, fmt.Errorf("encode attributes: %w", err)
			}
			texts = append(texts, string(b))
			h := sha256.New()
			for _, v := range texts {
				_, _ = io.WriteString(h, v+"\x00") // texts hold no NUL (clean)
			}
			k := [sha256.Size]byte(h.Sum(nil))
			// A value looked up already is looked up again for a later day: that moves its last_day.
			if n, ok = index[k]; !ok || (n < len(ids) && day(at).After(days[n])) {
				n = len(days)
				index[k] = n
				days = append(days, day(at))
				for c, v := range texts {
					vals[c] = append(vals[c], v)
					size += len(v)
				}
			}
			same[ptr] = n
		}
		days[n] = maxTime(days[n], day(at))
		pos[i] = n
		if size > internBytes {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	out := make([]int64, len(rows))
	for i, n := range pos {
		out[i] = ids[n]
	}
	return out, nil
}

// deleteUnused deletes series and resources last used before the oldest day still stored.
func (m *Module) deleteUnused(ctx context.Context) error {
	for _, x := range []struct {
		of     shared
		tables []string
	}{{seriesTable, []string{"metric_points", "metric_rollups", "metric_points_old"}}, {resourceTable, []string{"logs", "logs_old", "spans", "spans_old"}}} {
		var have map[string]bool
		if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
			have, err = partition.Set{Schema: "observe", Tables: x.tables}.Existing(ctx, tx)
			return err
		}); err != nil {
			return err
		}
		var oldest time.Time
		for name := range have {
			if d, ok := partition.DayOf(name); ok && (oldest.IsZero() || d.Before(oldest)) {
				oldest = d
			}
		}
		if oldest.IsZero() {
			continue
		}
		if _, err := m.deps.Pool.Exec(ctx, "DELETE FROM "+x.of.table+" WHERE last_day < $1", oldest); err != nil {
			return fmt.Errorf("delete unused rows of %s: %w", x.of.table, err)
		}
	}
	return nil
}

// oldTables are the tables from before migration 0019: rows copies partition %[1]s into %[2]s (s is the
// shared value; it is NOT NULL there, so a missing one is an error, never a lost row), values selects the
// shared values it uses. Points without a catalog row belong to a deleted project.
var oldTables = []struct {
	table        string
	of           shared
	values, rows string
}{
	{"logs", resourceTable, "SELECT DISTINCT project_id, resource FROM %[1]s",
		`INSERT INTO %[2]s (id, project_id, timestamp, observed_at, resource_id, severity_number, severity_text, body, body_json, trace_id, span_id, service, environment, scope, attributes)
			SELECT t.id, t.project_id, t.timestamp, t.observed_at, s.id, t.severity_number, t.severity_text, t.body, t.body_json, t.trace_id, t.span_id, t.service, t.environment, t.scope, t.attributes FROM %[1]s t`},
	{"spans", resourceTable, "SELECT DISTINCT project_id, resource FROM %[1]s",
		`INSERT INTO %[2]s (project_id, trace_id, span_id, parent_span_id, name, kind, start_time, end_time, duration_ns, status_code, status_message, service, environment, scope, resource_id, attributes, events, links)
			SELECT t.project_id, t.trace_id, t.span_id, t.parent_span_id, t.name, t.kind, t.start_time, t.end_time, t.duration_ns, t.status_code, t.status_message, t.service, t.environment, t.scope, s.id, t.attributes, t.events, t.links FROM %[1]s t`},
	{"metric_points", seriesTable, "SELECT DISTINCT project_id, name, service, environment, attributes FROM %[1]s JOIN observe.metrics USING (project_id, name)",
		`INSERT INTO %[2]s (time, series_id, start_time, value, count, sum, min, max, bucket_counts, explicit_bounds, quantiles, exemplars, cumulative)
			SELECT t.time, s.id, t.start_time, t.value, t.count, t.sum, t.min, t.max, t.bucket_counts, t.explicit_bounds, t.quantiles, t.exemplars, t.cumulative FROM %[1]s t JOIN observe.metrics c ON c.project_id = t.project_id AND c.name = t.name`},
}

const convertLock = 7_311_047

// oldSet are the partitions of the tables from before 0019; those of days past retention that cannot be
// converted are dropped like others, once their archive has them or has given up.
func (m *Module) oldSet() partition.Set {
	s := partition.Set{Schema: "observe", Lock: partitions.Lock, Archive: m.deps.Archive}
	for _, o := range oldTables {
		s.Tables = append(s.Tables, o.table+"_old")
	}
	return s
}

// convertOld moves the days of the old tables into the new ones, the newest first, each in one
// transaction with the drop of the old day: a crash or an error loses and doubles nothing, and the next
// run goes on. Until its day has moved, a row is not found by queries. A full disk ends the run.
func (m *Module) convertOld(ctx context.Context) error {
	defer m.recent() // also when there is nothing to do or it fails: alert rules do not wait longer
	left, err := m.converting(ctx)
	if err != nil || !left {
		return err
	}
	if _, err := m.ensurePartitions(ctx, time.Now()); err != nil {
		return err
	}
	var have map[string]bool
	if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
		have, err = m.oldSet().Existing(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	var days []time.Time
	for name := range have {
		if d, ok := partition.DayOf(name); ok && !slices.Contains(days, d) {
			days = append(days, d)
		}
	}
	slices.SortFunc(days, func(a, b time.Time) int { return b.Compare(a) })
	var errs []error
	for _, d := range days {
		if d.Before(day(time.Now()).AddDate(0, 0, -1)) {
			m.recent()
		}
		for _, o := range oldTables {
			if !have[partition.Name(o.table+"_old", d)] {
				continue
			}
			start := time.Now()
			from, to := "observe."+partition.Name(o.table+"_old", d), "observe."+partition.Name(o.table, d) // constants and dates
			err := m.convertDay(ctx, d, o.table, from, o.of, fmt.Sprintf(o.values, from), fmt.Sprintf(o.rows, from, to))
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("convert %s: %w", from, err))
				if diskFull(err) {
					return errors.Join(errs...)
				}
				continue
			}
			m.deps.Log.Info("observe converted", "table", o.table, "day", d.Format(time.DateOnly), "ms", time.Since(start).Milliseconds())
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	_, err = m.deps.Pool.Exec(ctx, "DROP TABLE IF EXISTS observe.logs_old, observe.spans_old, observe.metric_points_old")
	return err
}

// converting reports whether tables from before 0019 are left.
func (m *Module) converting(ctx context.Context) (left bool, err error) {
	err = m.deps.Pool.QueryRow(ctx, "SELECT to_regclass('observe.logs_old') IS NOT NULL").Scan(&left)
	return left, err
}

func diskFull(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "53100"
}

func (m *Module) convertDay(ctx context.Context, d time.Time, table, from string, of shared, values, rows string) error {
	// A day kept beyond the retention has no new partition yet.
	if _, err := (partition.Set{Schema: "observe", Tables: []string{table}, Lock: partitions.Lock}).EnsureLocked(ctx, m.deps.Pool, d, d); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var left bool
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", convertLock); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", from).Scan(&left); err != nil || !left {
			return err // another instance did it
		}
		// Committed on its own: ingest would wait for the rows of a long transaction.
		if _, err := m.deps.Pool.Exec(ctx, of.add("SELECT t.project_id, "+of.key+" AS key, t."+strings.Join(of.cols, ", t.")+", '"+d.Format(time.DateOnly)+"'::date FROM ("+values+") t ORDER BY key")); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, rows+" LEFT JOIN "+of.table+" s ON s.project_id = t.project_id AND s.key = "+of.key); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DROP TABLE "+from)
		return err
	})
}
