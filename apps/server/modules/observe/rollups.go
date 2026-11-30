// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// RED rollups (migration 0013): per minute, project, service, environment, span name and kind,
// the span count, error count and a duration histogram of server and consumer spans; every other
// span of a service counts in one row of kind 0 and name ''. storeSpans writes them in the same
// transaction as the spans, so a committed export is in both; compactRollups merges the rows each
// export added per key. The Services list and page and the service map's nodes read them (red)
// for the whole minutes of a range, the raw server and consumer spans for its partial first and
// last minute (other spans count by their edge minutes' rollups), and only raw spans when the range
// starts before rollup_state.since (spans of earlier releases) or a chart bucket is shorter than a
// minute. Service map edges need the parent span and stay raw.
//
// Approximation: counts and error counts are exact. Percentiles come from the histogram: bucket i
// holds durations in (2^((i-1)/8), 2^(i/8)] ns (bucket 0: up to 1 ns), about 9 % wide, and a
// percentile interpolates linearly inside its bucket, so it lies within that bucket's width of the
// exact value (percentile_cont over the raw spans).

const rollupSub = 8 // histogram buckets per doubling of the duration

// durationBucket is the histogram bucket of a duration in ns (bucketSQL in SQL).
func durationBucket(ns int64) int16 {
	if ns <= 1 {
		return 0
	}
	return int16(min(math.Ceil(rollupSub*math.Log(float64(ns))/math.Ln2), 32000))
}

// bucketSQL is durationBucket of column col.
func bucketSQL(col string) string {
	return "CASE WHEN " + col + " <= 1 THEN 0 ELSE LEAST(ceil(8 * ln(" + col + "::float8) / ln(2)), 32000) END::smallint"
}

// histQuantile estimates the p quantile (0..1) of a duration histogram, in ms.
func histQuantile(h map[int16]int64, p float64) (float64, bool) {
	var total int64
	for _, n := range h {
		total += n
	}
	if total == 0 {
		return 0, false
	}
	rank, cum := p*float64(total), 0.0
	keys := slices.Sorted(maps.Keys(h))
	for _, i := range keys {
		c := float64(h[i])
		if cum+c >= rank && c > 0 {
			hi := math.Exp2(float64(i) / rollupSub)
			lo := 0.0
			if i > 0 {
				lo = math.Exp2(float64(i-1) / rollupSub)
			}
			return (lo + (hi-lo)*(rank-cum)/c) / 1e6, true
		}
		cum += c
	}
	return math.Exp2(float64(keys[len(keys)-1])/rollupSub) / 1e6, true
}

var rollupColumns = []string{"minute", "service", "environment", "name", "kind", "count", "errors", "buckets", "counts"}

// rollupRows aggregates span rows (spanColumns) into span_rollups rows (rollupColumns).
func rollupRows(rows [][]any) [][]any {
	type key struct {
		minute             time.Time
		service, env, name string
		kind               int16
	}
	type agg struct {
		count, errors int64
		hist          map[int16]int64
	}
	aggs := map[key]*agg{}
	for _, r := range rows {
		k := key{r[5].(time.Time).Truncate(time.Minute), r[10].(string), r[11].(string), r[3].(string), r[4].(int16)}
		red := k.kind == 2 || k.kind == 5
		if !red {
			k.name, k.kind = "", 0
		}
		a := aggs[k]
		if a == nil {
			a = &agg{}
			aggs[k] = a
		}
		a.count++
		if r[8].(int16) == 2 {
			a.errors++
		}
		if red {
			if a.hist == nil {
				a.hist = map[int16]int64{}
			}
			a.hist[durationBucket(r[7].(int64))]++
		}
	}
	out := make([][]any, 0, len(aggs))
	for k, a := range aggs {
		buckets := append([]int16{}, slices.Sorted(maps.Keys(a.hist))...) // never nil: the columns are NOT NULL
		counts := make([]int64, len(buckets))
		for i, b := range buckets {
			counts[i] = a.hist[b]
		}
		out = append(out, []any{k.minute, k.service, k.env, k.name, k.kind, a.count, a.errors, buckets, counts})
	}
	return out
}

// redStat is the RED of one group (and bucket): server and consumer spans (requests, errors, their
// duration histogram) and all spans.
type redStat struct {
	requests, errors, spans int64
	hist                    map[int16]int64
}

func (s *redStat) p95() float64 {
	v, _ := histQuantile(s.hist, 0.95)
	return v
}

type redKey struct {
	g1, g2 string
	t      int64 // bucket start (Unix seconds); 0 without bin
}

// redOpts says what red aggregates.
type redOpts struct {
	groups []string           // up to two expressions on t: service, name, kind or t.project_id::text
	bin    bool               // per bucket of the query
	hist   bool               // with the duration histogram
	top    int                // > 0 (without bin and hist): only the top groups by requests
	extra  func(*args) string // more conditions on t, over columns both tables have (service, name, kind)
}

// maxRedRows bounds red's result rows (groups x buckets x histogram buckets); beyond it red fails
// with errRedTooLarge rather than return cut histograms.
const maxRedRows = 200000

var errRedTooLarge = kernel.Errorf(http.StatusUnprocessableEntity, "query_too_large", "Too many services or operations in this range: narrow the time range or add filters.")

// red aggregates the spans of q's projects, range and environment per group (and bucket). It reads
// rollups where they cover the range (see the top of the file): the whole minutes [lo, hi) from
// them, and at the partial edge minutes the server and consumer spans from the raw spans (index
// spans_red_idx); other spans count by the rollups of the edge minutes, so Spans may include up to
// a minute beyond each edge.
func (m *Module) red(ctx context.Context, q *query, o redOpts) (map[redKey]*redStat, error) {
	lo, hi, roll, err := m.rollupRange(ctx, q, o.bin)
	if err != nil {
		return nil, err
	}
	g := []string{"''", "''"}
	copy(g, o.groups)
	var a args
	cols := func(timeCol string) string {
		b := "NULL::timestamptz"
		if o.bin {
			b = q.bin(&a, "t."+timeCol)
		}
		return g[0] + ", " + g[1] + ", " + b
	}
	where := func(col string, from, to time.Time) string {
		qq := *q
		qq.from, qq.to = from, to
		if o.extra == nil {
			return qq.base(&a, col)
		}
		return qq.base(&a, col) + o.extra(&a)
	}
	const isRed = "t.kind IN (2, 5)"
	bucket := "NULL::smallint"
	if o.hist {
		bucket = "CASE WHEN " + isRed + " THEN " + bucketSQL("t.duration_ns") + " END"
	}
	// Every part's columns: g1, g2, t, i (histogram bucket), n (spans in i), requests, errors, spans.
	raw := func(from, to time.Time, cond string) string {
		return "SELECT " + cols("start_time") + ", " + bucket + ", count(*) FILTER (WHERE " + isRed + "), count(*) FILTER (WHERE " + isRed + "), count(*) FILTER (WHERE " +
			isRed + " AND t.status_code = 2), count(*) FROM observe.spans t WHERE " + where("start_time", from, to) + cond + " GROUP BY 1, 2, 3, 4"
	}
	var parts []string
	if !roll {
		parts = append(parts, raw(q.from, q.to, ""))
	} else {
		if q.from.Before(lo) {
			parts = append(parts, raw(q.from, lo, " AND "+isRed))
		}
		if hi.Before(q.to) {
			parts = append(parts, raw(hi, q.to, " AND "+isRed))
		}
		parts = append(parts, "SELECT "+cols("minute")+", NULL::smallint, 0::bigint, sum(t.count) FILTER (WHERE "+isRed+"), sum(t.errors) FILTER (WHERE "+isRed+"), sum(t.count)"+
			" FROM observe.span_rollups t WHERE "+where("minute", q.from.Truncate(time.Minute), q.to)+" AND (t.kind = 0 OR (t.minute >= "+a.add(lo)+" AND t.minute < "+a.add(hi)+"))"+
			" GROUP BY 1, 2, 3")
		if o.hist {
			parts = append(parts, "SELECT "+cols("minute")+", u.i, sum(u.n), 0, 0, 0 FROM observe.span_rollups t, unnest(t.buckets, t.counts) u(i, n) WHERE "+
				where("minute", lo, hi)+" AND "+isRed+" GROUP BY 1, 2, 3, 4")
		}
	}
	sql := "SELECT g1, g2, t, i, COALESCE(sum(n), 0)::bigint, COALESCE(sum(req), 0)::bigint, COALESCE(sum(err), 0)::bigint, COALESCE(sum(spans), 0)::bigint FROM ((" +
		strings.Join(parts, ") UNION ALL (") + ")) u(g1, g2, t, i, n, req, err, spans) GROUP BY 1, 2, 3, 4"
	if o.top > 0 {
		sql += " ORDER BY 6 DESC, 1, 2 LIMIT " + strconv.Itoa(o.top)
	} else {
		sql += " LIMIT " + strconv.Itoa(maxRedRows+1)
	}
	rows, _ := m.db(ctx).Query(ctx, sql, a...)
	out := map[redKey]*redStat{}
	var g1, g2 string
	var t *time.Time
	var i *int16
	var n, req, errs, spans int64
	count := 0
	_, err = pgx.ForEachRow(rows, []any{&g1, &g2, &t, &i, &n, &req, &errs, &spans}, func() error {
		if count++; count > maxRedRows {
			return errRedTooLarge
		}
		k := redKey{g1: g1, g2: g2}
		if t != nil {
			k.t = t.Unix()
		}
		s := out[k]
		if s == nil {
			s = &redStat{hist: map[int16]int64{}}
			out[k] = s
		}
		s.requests += req
		s.errors += errs
		s.spans += spans
		if i != nil {
			s.hist[*i] += n
		}
		return nil
	})
	if errors.Is(err, errRedTooLarge) {
		m.deps.Log.Warn("observe red query too large", "rows", maxRedRows)
		return nil, errRedTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("query red: %w", err)
	}
	return out, nil
}

// rollupRange is the part of q's range red reads from rollups: its whole minutes [lo, hi), when
// the range starts at or after rollup_state.since, holds a whole minute and (bin) its buckets are
// at least a minute long.
func (m *Module) rollupRange(ctx context.Context, q *query, bin bool) (lo, hi time.Time, ok bool, err error) {
	lo, hi = q.from.Truncate(time.Minute), q.to.Truncate(time.Minute)
	if lo.Before(q.from) {
		lo = lo.Add(time.Minute)
	}
	if !lo.Before(hi) || (bin && q.step < time.Minute) {
		return lo, hi, false, nil
	}
	var since time.Time
	if err := m.db(ctx).QueryRow(ctx, "SELECT since FROM observe.rollup_state").Scan(&since); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return lo, hi, false, fmt.Errorf("rollup state: %w", err)
	}
	return lo, hi, !since.IsZero() && !q.from.Before(since), nil
}

const (
	compactEvery = time.Minute
	compactFrom  = 2 * time.Hour // minutes this far back are compacted (later late spans stay as extra rows)
	compactTo    = 2 * time.Minute
	compactKeys  = 20000 // keys merged per run
	compactLock  = 7_311_044
)

// runCompaction merges rollup rows every compactEvery until ctx ends.
func (m *Module) runCompaction(ctx context.Context) {
	t := time.NewTicker(compactEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, err := m.compactRollups(ctx, time.Now()); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe rollup compaction", "err", err)
		}
	}
}

// compactRollups merges the rows of each key (project, minute, service, environment, name, kind)
// with more than one row in [now-compactFrom, now-compactTo) into one, at most compactKeys keys per
// run, on one instance at a time. Rows added meanwhile stay apart until the next run. Returns the
// merged keys.
func (m *Module) compactRollups(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", compactLock).Scan(&got); err != nil || !got {
			return err
		}
		tag, err := tx.Exec(ctx, `WITH k AS (
				SELECT project_id, minute, service, environment, name, kind FROM observe.span_rollups
				WHERE minute >= $1 AND minute < $2 GROUP BY 1, 2, 3, 4, 5, 6 HAVING count(*) > 1 LIMIT $3
			), d AS (
				DELETE FROM observe.span_rollups r USING k WHERE r.minute >= $1 AND r.minute < $2
					AND (r.project_id, r.minute, r.service, r.environment, r.name, r.kind) = (k.project_id, k.minute, k.service, k.environment, k.name, k.kind)
				RETURNING r.*
			), b AS ( -- per key and histogram bucket; each row's count and errors go with its first bucket (or none)
				SELECT d.project_id, d.minute, d.service, d.environment, d.name, d.kind, u.i, sum(u.n)::bigint AS n,
					sum(d.count) FILTER (WHERE u.o IS NULL OR u.o = 1) AS count, sum(d.errors) FILTER (WHERE u.o IS NULL OR u.o = 1) AS errors
				FROM d LEFT JOIN LATERAL unnest(d.buckets, d.counts) WITH ORDINALITY u(i, n, o) ON true GROUP BY 1, 2, 3, 4, 5, 6, 7
			)
			INSERT INTO observe.span_rollups (project_id, minute, service, environment, name, kind, count, errors, buckets, counts)
			SELECT project_id, minute, service, environment, name, kind, COALESCE(sum(count), 0), COALESCE(sum(errors), 0),
				COALESCE(array_agg(i ORDER BY i) FILTER (WHERE i IS NOT NULL), '{}'), COALESCE(array_agg(n ORDER BY i) FILTER (WHERE i IS NOT NULL), '{}')
			FROM b GROUP BY 1, 2, 3, 4, 5, 6`,
			now.Add(-compactFrom), now.Add(-compactTo), compactKeys)
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("compact rollups: %w", err)
	}
	return n, nil
}
