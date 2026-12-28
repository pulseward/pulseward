// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// Metric rollups (migration 0018): metrics outlive the raw points as one row per series and
// rollupStep, for metricRetention days. A day is rolled up when its raw retention ends (until then late
// points can still arrive), right before its partitions are dropped (rollMetrics, called by
// partition.Set.Hold). metric_rollup_state.until divides the two: reads take rollups before it and raw
// points from then on, so a day that is in both (kept for the archive) never counts twice.
//
// Cumulative series are stored as deltas. The delta between a day's last point and the next day's
// first one goes into the day's last bucket: once the day is gone, that first point has no previous one.

const (
	rollupStep    = 5 * time.Minute
	rollupLock    = 7_311_046
	rollupAhead   = time.Hour          // how far into the next day the point after a day's last one is looked for
	rollupGrace   = 2 * 24 * time.Hour // a day that cannot be rolled up is kept this much longer, then dropped anyway
	metricDays    = 90                 // default of metricRetention
	projectSeries = "series_id IN (SELECT id FROM observe.metric_series WHERE project_id = "
)

var metricRollups = partition.Set{Schema: "observe", Tables: []string{"metric_rollups"}, Lock: rollupLock}

// rollupTable is metric_rollups with the columns of metric_points that filters and groups use.
const rollupTable = `(SELECT s.project_id, s.name, s.service, s.environment, s.attributes, x.*
	FROM observe.metric_series s JOIN observe.metric_rollups x ON x.series_id = s.id)`

// pointsSQL selects the points matching cond from table (alias t), each with the previous point of its
// series. cum says whether a point is a running total; cols adds columns of t.
func pointsSQL(table, cols, cum, cond string) string {
	return `SELECT t.time, ` + cols + `, t.value, t.count, t.sum, t.min, t.max, t.bucket_counts, t.explicit_bounds, t.quantiles, t.start_time, ` + cum + ` AS cum,
			lag(t.time) OVER w AS pt, lag(t.explicit_bounds) OVER w AS pbounds, lag(t.value) OVER w AS pv, lag(t.count) OVER w AS pc, lag(t.sum) OVER w AS ps, lag(t.bucket_counts) OVER w AS pb,
			lag(t.start_time) OVER w IS DISTINCT FROM t.start_time AS restart
		FROM ` + table + ` t WHERE ` + cond + ` WINDOW w AS (PARTITION BY t.series_id, ` + cum + ` ORDER BY t.time)`
}

// deltaSQL is the increase of col since the previous point of its series (cumulative), or col.
func deltaSQL(col, prev, reset string) string {
	return "CASE WHEN NOT r.cum THEN " + col + " WHEN " + prev + " IS NULL THEN NULL WHEN r.restart OR " + reset + " THEN " + col + " ELSE " + col + " - " + prev + " END"
}

// Over rows of pointsSQL (alias r).
var (
	valueDelta = deltaSQL("r.value", "r.pv", "r.value < r.pv")
	countDelta = deltaSQL("r.count", "r.pc", "r.count < r.pc")
	sumDelta   = deltaSQL("r.sum", "r.ps", "r.count < r.pc")
)

const (
	// bucketDelta is deltaSQL for histogram bucket u(c, i). Bounds that moved (an exponential histogram
	// that grew) have no matching previous buckets: that one interval is left out.
	bucketDelta = "CASE WHEN NOT r.cum THEN u.c WHEN r.pc IS NULL THEN NULL WHEN r.restart OR r.count < r.pc THEN u.c WHEN r.pbounds IS DISTINCT FROM r.explicit_bounds THEN NULL ELSE u.c - COALESCE(r.pb[u.i], 0) END"
	// coveredSQL is the seconds a point's delta covers.
	coveredSQL = "extract(epoch FROM r.time - CASE WHEN r.cum THEN r.pt ELSE r.start_time END)::float8"
)

// quantileSQL is a quantile a summary reported.
func quantileSQL(q string) string { return "(r.quantiles->>'" + q + "')::float8" }

// sqlTime is t as an SQL literal.
func sqlTime(t time.Time) string {
	return "'" + t.UTC().Format(time.RFC3339Nano) + "'::timestamptz"
}

// rolledUntil is where the rollups end and the raw points begin, for a query reading from `from` on. It
// is never later than yesterday's start (the shortest raw retention), so recent ranges need no query.
func (m *Module) rolledUntil(ctx context.Context, from time.Time) (time.Time, error) {
	var until time.Time
	if !from.Before(day(time.Now()).AddDate(0, 0, -1)) {
		return until, nil
	}
	if err := m.db(ctx).QueryRow(ctx, "SELECT until FROM observe.metric_rollup_state").Scan(&until); err != nil {
		return until, fmt.Errorf("metric rollup state: %w", err)
	}
	return until, nil
}

// metricTable is where to look for points from `from` on (alias t) when only their series matter.
func (m *Module) metricTable(ctx context.Context, from time.Time) (string, error) {
	until, err := m.rolledUntil(ctx, from)
	if err != nil || !from.Before(until) {
		return pointsTable, err
	}
	const cols = "SELECT t.project_id, t.name, t.service, t.environment, t.attributes, t.time FROM "
	return "(" + cols + pointsTable + " t UNION ALL " + cols + rollupTable + " t)", nil
}

// rollMetrics rolls up the days before cutoff. It returns which of them must not be dropped yet: those
// it could not roll up, for rollupGrace and unless the disk is full (then only dropping helps).
func (m *Module) rollMetrics(ctx context.Context, cutoff time.Time) func(day time.Time) bool {
	extra := m.metricRetention.Get() - m.retention.Get()
	if extra <= 0 { // not kept longer than the raw points
		return nil
	}
	failed, err := m.rollUp(ctx, cutoff.AddDate(0, 0, -extra), cutoff)
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		m.deps.Log.Error("observe metric rollups", "day", failed.Format(time.DateOnly), "err", err)
	}
	if diskFull(err) {
		return nil
	}
	return func(d time.Time) bool { return !d.Before(failed) && !d.Before(cutoff.Add(-rollupGrace)) }
}

// rollUp rolls up the days from first to before cutoff, oldest first. On an error it returns the day that failed.
func (m *Module) rollUp(ctx context.Context, first, cutoff time.Time) (time.Time, error) {
	raw := partition.Set{Schema: "observe", Tables: []string{"metric_points"}}
	var have map[string]bool
	if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) (err error) {
		have, err = raw.Existing(ctx, tx)
		return err
	}); err != nil {
		return first, err
	}
	for d := first; d.Before(cutoff); d = d.AddDate(0, 0, 1) {
		if !have[partition.Name("metric_points", d)] {
			continue
		}
		if err := m.rollDay(ctx, d, have[partition.Name("metric_points", d.AddDate(0, 0, 1))]); err != nil {
			return d, err
		}
	}
	return cutoff, nil
}

// rollDay rolls up one day unless that was done, in one transaction. next: the next day's partition exists.
func (m *Module) rollDay(ctx context.Context, d time.Time, next bool) error {
	// Its own transaction: creating a partition locks the table against readers until the commit.
	if _, err := metricRollups.EnsureLocked(ctx, m.deps.Pool, d, d); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// One instance at a time; the row lock leaves reads of the state alone.
		var until time.Time
		if err := tx.QueryRow(ctx, "SELECT until FROM observe.metric_rollup_state FOR UPDATE").Scan(&until); err != nil {
			return fmt.Errorf("metric rollup state: %w", err)
		}
		if d.Before(until) {
			return nil
		}
		type metric struct{ Project, Name, Type, Temporality string }
		rows, _ := tx.Query(ctx, "SELECT project_id::text, name, type, temporality FROM observe.metrics ORDER BY 1, 2")
		metrics, err := pgx.CollectRows(rows, pgx.RowToStructByPos[metric])
		if err != nil {
			return fmt.Errorf("list metrics: %w", err)
		}
		// Per metric: small sorts, and each statement reads one index range.
		for _, x := range metrics {
			if _, err := tx.Exec(ctx, rollSQL(d, next, x.Type == "sum", x.Temporality == "cumulative"), x.Project, x.Name); err != nil {
				return fmt.Errorf("roll up metric %s: %w", x.Name, err)
			}
		}
		_, err = tx.Exec(ctx, "UPDATE observe.metric_rollup_state SET until = $1", d.AddDate(0, 0, 1))
		return err
	})
}

// rollSQL is the statement that rolls up a day of metric $2 of project $1. It reads the partitions
// themselves: a long read of the parent table would keep others from being created and dropped. Names and
// times are constants and dates, never input.
func rollSQL(d time.Time, next, isSum, cumulative bool) string {
	end := d.AddDate(0, 0, 1)
	table := "observe." + partition.Name("metric_points", d)
	points := table
	if next {
		const cols = "SELECT series_id, time, start_time, value, count, sum, min, max, bucket_counts, explicit_bounds, quantiles, cumulative FROM "
		points = "(" + cols + table + " UNION ALL " + cols + "observe." + partition.Name("metric_points", end) + " WHERE time < " + sqlTime(end.Add(rollupAhead)) + ")"
	}
	points = "(SELECT s.project_id, s.name, x.* FROM observe.metric_series s JOIN " + points + " x ON x.series_id = s.id)"
	cum := "COALESCE(t.cumulative, " + strconv.FormatBool(cumulative) + ")"
	increase := "NULL::float8"
	if isSum {
		increase = valueDelta
	}
	step := strconv.Itoa(int(rollupStep.Seconds()))
	// r: the day's points (own) and each series' first one after it, which only adds its delta.
	// Then per histogram bucket (a point's other values go with its first bucket, or none), then per series and time.
	return `INSERT INTO observe.metric_rollups (time, series_id, points, covered, value_sum, value_min, value_max, increase, count, sum, min, max, p50, p95, p99, bounds, buckets)
		SELECT b.at, b.series_id, b.points, b.covered, b.value_sum, b.value_min, b.value_max, b.increase, b.count, b.sum, b.min, b.max, b.p50, b.p95, b.p99, b.bounds, b.buckets
		FROM (
			SELECT series_id, at, bounds, COALESCE(sum(points), 0) AS points, max(covered) AS covered,
				sum(value_sum) AS value_sum, min(value_min) AS value_min, max(value_max) AS value_max, sum(increase) AS increase,
				sum(count) AS count, sum(sum) AS sum, min(min) AS min, max(max) AS max, avg(p50) AS p50, avg(p95) AS p95, avg(p99) AS p99,
				array_agg(COALESCE(c, 0)::bigint ORDER BY i) FILTER (WHERE i IS NOT NULL) AS buckets
			FROM (
				SELECT r.series_id, r.at, r.explicit_bounds AS bounds, u.i, sum(` + bucketDelta + `) AS c,
					count(*) FILTER (WHERE r.own AND COALESCE(u.i, 1) = 1) AS points, max(` + coveredSQL + `) AS covered,
					sum(r.value) FILTER (WHERE r.own) AS value_sum, min(r.value) FILTER (WHERE r.own) AS value_min, max(r.value) FILTER (WHERE r.own) AS value_max,
					sum(` + increase + `) AS increase, sum(` + countDelta + `) FILTER (WHERE COALESCE(u.i, 1) = 1) AS count, sum(` + sumDelta + `) FILTER (WHERE COALESCE(u.i, 1) = 1) AS sum,
					min(r.min) FILTER (WHERE r.own) AS min, max(r.max) FILTER (WHERE r.own) AS max,
					avg(` + quantileSQL("0.5") + `) FILTER (WHERE r.own) AS p50, avg(` + quantileSQL("0.95") + `) FILTER (WHERE r.own) AS p95, avg(` + quantileSQL("0.99") + `) FILTER (WHERE r.own) AS p99
				FROM (
					SELECT r.*, r.time < ` + sqlTime(end) + ` AS own, date_bin('` + step + ` s', LEAST(r.time, ` + sqlTime(end.Add(-time.Second)) + `), 'epoch') AS at
					FROM (` + pointsSQL(points, "t.series_id", cum, "t.project_id = $1 AND t.name = $2") + `) r
				) r LEFT JOIN LATERAL unnest(r.bucket_counts) WITH ORDINALITY u(c, i) ON true
				WHERE r.own OR (r.cum AND r.pt < ` + sqlTime(end) + `)
				GROUP BY 1, 2, 3, 4
			) c GROUP BY 1, 2, 3
		) b
		ORDER BY b.series_id, b.at`
}

// metricSource is the FROM of a metric query (alias r) from `from` on: the raw points from `until` on and
// the rollups before it, as rows with the same columns. cond filters alias t of either, group is an
// expression over it.
type metricSource struct {
	group, cum, cond string
	from, to, until  time.Time
}

// sources are those of the two the range touches.
func (s metricSource) sources(raw, rolled string) (arms []string) {
	if s.until.Before(s.to) {
		arms = append(arms, raw)
	}
	if s.from.Before(s.until) {
		arms = append(arms, rolled)
	}
	return arms
}

func (s metricSource) union(raw, rolled string) string {
	return "(" + strings.Join(s.sources(raw, rolled), " UNION ALL ") + ") r"
}

func (s metricSource) points(cols string) string {
	return "(" + pointsSQL(pointsTable, s.group+" AS g"+cols, s.cum, s.cond+" AND t.time >= "+sqlTime(s.until)) + ") r"
}

func (s metricSource) rolled(cols string) string {
	return "SELECT t.time, " + s.group + " AS g, " + cols + " FROM " + rollupTable + " t WHERE " + s.cond +
		" AND t.time >= " + sqlTime(s.from) + " AND t.time < " + sqlTime(s.until)
}

// values has a row per point or rollup: n points, the sum v and range lo..hi of their values, their
// increase inc, count dc and sum ds, histogram min and max, summary quantiles and the seconds covered.
func (s metricSource) values() string {
	return s.union("SELECT r.time, r.g, 1 AS n, r.value AS v, r.value AS lo, r.value AS hi, "+valueDelta+" AS inc, "+countDelta+" AS dc, "+sumDelta+" AS ds, r.min, r.max, "+
		quantileSQL("0.5")+" AS p50, "+quantileSQL("0.95")+" AS p95, "+quantileSQL("0.99")+" AS p99, "+coveredSQL+" AS covered FROM "+s.points("")+" WHERE r.time >= "+sqlTime(s.from),
		s.rolled("t.points AS n, t.value_sum AS v, t.value_min AS lo, t.value_max AS hi, t.increase AS inc, t.count AS dc, t.sum AS ds, t.min, t.max, t.p50, t.p95, t.p99, GREATEST(t.covered, "+
			strconv.Itoa(int(rollupStep.Seconds()))+")::float8 AS covered"))
}

// buckets has a row per histogram bucket i (1-based) of each point or rollup: its count c, a hash of the
// layout's bounds (grouping by the arrays themselves took twice as long) and with bucket 1 the bounds. The
// sources come apart, for the caller to add up: Postgres reads a union in one process, not in parallel.
func (s metricSource) buckets() []string {
	raw := "SELECT r.time, r.g, u.i, " + bucketDelta + " AS c, r.layout, CASE WHEN u.i = 1 THEN r.explicit_bounds END AS bounds FROM " +
		s.points(", hash_array_extended(t.explicit_bounds, 0) AS layout") + ", unnest(r.bucket_counts) WITH ORDINALITY u(c, i) WHERE r.time >= " + sqlTime(s.from)
	// OFFSET 0: hash once per rollup, not once per bucket.
	return s.sources(raw, "SELECT r.time, r.g, u.i, u.c, r.layout, CASE WHEN u.i = 1 THEN r.bounds END AS bounds FROM ("+s.rolled("hash_array_extended(t.bounds, 0) AS layout, t.bounds, t.buckets")+" OFFSET 0) r, unnest(r.buckets) WITH ORDINALITY u(c, i)")
}

// groups has a row g per point or rollup.
func (s metricSource) groups() string {
	return s.union("SELECT "+s.group+" AS g FROM "+pointsTable+" t WHERE "+s.cond+" AND t.time >= "+sqlTime(s.until),
		"SELECT g FROM ("+s.rolled("1")+") r")
}
