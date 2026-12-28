// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// A day of metrics answers the same from its rollups as from its raw points, for every type and
// aggregation, over midnight and mixed with the raw points of the next day; nothing counts twice while
// both exist; other projects' metrics never show.
func TestMetricRollups(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p, other := e.project(), e.project()
	d := day(time.Now()).AddDate(0, 0, -5)
	end := d.AddDate(0, 0, 1)
	t.Cleanup(func() { // the database is shared with the other tests
		_, _ = e.pool.Exec(context.Background(), `UPDATE observe.metric_rollup_state SET until = 'epoch'`)
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM observe.metric_series`)
		_, _ = e.pool.Exec(context.Background(), `DROP TABLE IF EXISTS observe.`+partition.Name("metric_rollups", d))
	})

	// Two hosts, a point every 30 s from 20:00 to 04:00, a restart in between.
	start, restart := end.Add(-4*time.Hour), end.Add(-90*time.Minute)
	ms := func(host string, k int) []*metricspb.Metric {
		attr := str("host.name", host)
		var gauge, cum, del []*metricspb.NumberDataPoint
		var hist, histDelta []*metricspb.HistogramDataPoint
		var exp []*metricspb.ExponentialHistogramDataPoint
		var summary []*metricspb.SummaryDataPoint
		n := int64(0)
		for i := range 960 {
			at := start.Add(time.Duration(i) * 30 * time.Second)
			began := start.Add(-time.Hour)
			if !at.Before(restart) {
				began = restart
			}
			if at.Equal(restart) {
				n = 0
			}
			n += int64(1 + (i*k)%7)
			num := func(v float64, st time.Time) *metricspb.NumberDataPoint {
				return &metricspb.NumberDataPoint{TimeUnixNano: ns(at), StartTimeUnixNano: ns(st), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: kvs(attr)}
			}
			gauge = append(gauge, num(float64((i*13*k)%101), began))
			cum = append(cum, num(float64(n), began))
			del = append(del, num(float64(1+i%5), at.Add(-30*time.Second)))
			u, sum, lo, hi := uint64(n), float64(n)*3, float64(i%4), float64(50+i%9)
			hist = append(hist, &metricspb.HistogramDataPoint{TimeUnixNano: ns(at), StartTimeUnixNano: ns(began), Count: 6 * u, Sum: &sum, Min: &lo, Max: &hi,
				BucketCounts: []uint64{u, 2 * u, 3 * u}, ExplicitBounds: []float64{10, 20 * float64(k)}, Attributes: kvs(attr)})
			histDelta = append(histDelta, &metricspb.HistogramDataPoint{TimeUnixNano: ns(at), StartTimeUnixNano: ns(at.Add(-30 * time.Second)), Count: 4, Sum: &sum,
				BucketCounts: []uint64{1, uint64(i % 3), 3}, ExplicitBounds: []float64{1, 2}, Attributes: kvs(attr)})
			x := &metricspb.ExponentialHistogramDataPoint{TimeUnixNano: ns(at), StartTimeUnixNano: ns(began), Count: u, Sum: &sum, Attributes: kvs(attr),
				Positive: &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: 3, BucketCounts: []uint64{u}}}
			if i%200 > 100 { // the bounds move back and forth
				x.Positive = &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: 2, BucketCounts: []uint64{0, u}}
			}
			exp = append(exp, x)
			summary = append(summary, &metricspb.SummaryDataPoint{TimeUnixNano: ns(at), StartTimeUnixNano: ns(began), Count: u, Sum: sum, Attributes: kvs(attr),
				QuantileValues: []*metricspb.SummaryDataPoint_ValueAtQuantile{{Quantile: 0.5, Value: lo}, {Quantile: 0.99, Value: hi}}})
		}
		return []*metricspb.Metric{
			{Name: "g", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: gauge}}},
			{Name: "mysql_up", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: withInstance(gauge, host)}}},
			{Name: "c", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true, AggregationTemporality: cumulative, DataPoints: cum}}},
			{Name: "d", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true, AggregationTemporality: delta, DataPoints: del}}},
			{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{AggregationTemporality: cumulative, DataPoints: hist}}},
			{Name: "hd", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{AggregationTemporality: delta, DataPoints: histDelta}}},
			{Name: "e", Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{AggregationTemporality: cumulative, DataPoints: exp}}},
			{Name: "s", Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: summary}}},
		}
	}
	key := e.key(p, "observe")
	for i, host := range []string{"web-1", "web-2"} {
		for _, x := range ms(host, i+1) { // one export per metric: the body limits
			e.export("/v1/metrics", key, metricsOf("api", x))
		}
	}
	e.export("/v1/metrics", e.key(other, "observe"), metricsOf("api", ms("stranger", 3)[0]))

	at := rangeQS(start, end.Add(4*time.Hour)) // 10-minute buckets
	queries := []string{}
	for name, aggs := range map[string]string{"g": "avg sum min max", "c": "rate increase avg max", "d": "rate increase sum", "h": "avg p50 p95 count rate sum min max",
		"hd": "p50 p99 count avg", "e": "p50 p95 count", "s": "avg p50 p99 count"} {
		for _, agg := range strings.Fields(aggs) {
			q := "/metrics/query?name=" + name + "&agg=" + agg + at
			queries = append(queries, q, q+"&groupBy=host.name", q+"&attr=host.name!=web-1")
		}
	}
	read := func() map[string]MetricSeries {
		out := map[string]MetricSeries{}
		for _, q := range queries {
			out[q] = get[MetricSeries](e, p, q)
		}
		return out
	}
	same := func(label string, want, got map[string]MetricSeries) {
		t.Helper()
		for q, w := range want {
			g := got[q]
			if len(g.Series) != len(w.Series) || g.Interval != 600 {
				t.Errorf("%s: %s: %d series, interval %d, want %d", label, q, len(g.Series), g.Interval, len(w.Series))
				continue
			}
			for i, s := range w.Series {
				seen, total, wantTotal := 0, 0.0, 0.0
				for j, pt := range s.Points {
					x := g.Series[i].Points[j]
					if pt.Value != nil && x.Value != nil {
						total, wantTotal = total+*x.Value, wantTotal+*pt.Value
					}
					// The delta over midnight moves from the next day's first bucket to this day's last.
					if pt.T.Equal(end) || pt.T.Equal(end.Add(-10*time.Minute)) {
						continue
					}
					if (pt.Value == nil) != (x.Value == nil) || (x.Value != nil && math.Abs(*x.Value-*pt.Value) > 1e-6*(1+math.Abs(*pt.Value))) {
						t.Fatalf("%s: %s at %v: %v, want %v", label, q, pt.T, val(x.Value), val(pt.Value))
					}
					if x.Value != nil {
						seen++
					}
				}
				if seen < 40 {
					t.Errorf("%s: %s: only %d points", label, q, seen)
				}
				if adds := strings.Contains(q, "agg=increase") || strings.Contains(q, "agg=count") || strings.Contains(q, "agg=rate"); adds && math.Abs(total-wantTotal) > 1e-6*(1+wantTotal) {
					t.Errorf("%s: %s: total %v, want %v", label, q, total, wantTotal)
				}
			}
		}
	}

	raw := read()
	first, cutoff := d, end
	if at, err := e.mod.rollUp(ctx, first, cutoff); err != nil {
		t.Fatal(at, err)
	}
	same("both", raw, read())
	if n, m := e.count(`SELECT count(*) FROM observe.metric_points WHERE time < $1 AND `+projectSeries+`$2)`, end, p.id),
		e.count(`SELECT count(*) FROM observe.metric_rollups WHERE time < $1 AND `+projectSeries+`$2)`, end, p.id); n != 8*2*480 || m < 8*2*48 || m > 8*2*48+30 {
		t.Errorf("%d points became %d rollups", n, m)
	}
	before := e.count(`SELECT count(*) FROM observe.metric_rollups`)
	if _, err := e.mod.rollUp(ctx, first, cutoff); err != nil || e.count(`SELECT count(*) FROM observe.metric_rollups`) != before {
		t.Error("rolled up twice", err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM observe.metric_points WHERE time < $1`, end); err != nil {
		t.Fatal(err)
	}
	same("rolled", raw, read())

	if s := get[MetricSeries](e, other, "/metrics/query?name=g&groupBy=host.name"+at); len(s.Series) != 1 || *s.Series[0].Group != "stranger" {
		t.Errorf("other project: %+v", s.Series)
	}
	// Buckets are never shorter than the rollups', and a long range is allowed.
	if s := get[MetricSeries](e, p, "/metrics/query?name=g&compare=previous"+rangeQS(start, start.Add(30*time.Minute))); s.Interval != 300 || len(s.Previous) != 1 {
		t.Errorf("interval %d", s.Interval)
	}
	if s := get[MetricSeries](e, p, "/metrics/query?name=c&agg=increase"+rangeQS(end.AddDate(0, 0, -80), end.AddDate(0, 0, 4))); s.Interval != 86400 {
		t.Errorf("interval %d", s.Interval)
	}
	for _, q := range []string{"name=h&agg=p95", "name=h&agg=rate", "name=s&agg=p50"} { // rollups only
		if s := get[MetricSeries](e, p, "/metrics/query?"+q+rangeQS(start, start.Add(time.Hour))); len(s.Series) != 1 || s.Series[0].Points[1].Value == nil {
			t.Errorf("%s: %+v", q, s.Series)
		}
	}
	dash := get[struct {
		Dashboards []struct {
			ID        string
			Instances []DashInstance
		}
	}](e, p, "/dashboards?x="+rangeQS(start, end.Add(-time.Hour)))
	if len(dash.Dashboards) != 1 || len(dash.Dashboards[0].Instances) != 2 {
		t.Errorf("dashboards of a rolled up range: %+v", dash)
	}

	// The project's page counts and deletes them.
	kinds, err := e.mod.Stored(ctx, p.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range kinds {
		if s.Kind == "metric_rollups" && (s.Rows < 8*2*48 || s.Bytes == 0) {
			t.Errorf("stored %+v", s)
		}
	}
	if n, err := e.mod.Purge(ctx, p.id, "metric_rollups", end); err != nil || n == 0 {
		t.Error("purge", n, err)
	}
	if e.count(`SELECT count(*) FROM observe.metric_rollups WHERE `+projectSeries+`$1)`, other.id) == 0 {
		t.Error("purged another project's")
	}
	// Series stay as long as a day that may use them, then go.
	unused := func() int {
		if err := e.mod.deleteUnused(ctx); err != nil {
			t.Fatal(err)
		}
		return e.count(`SELECT count(*) FROM observe.metric_series WHERE project_id = $1 AND attributes->>'host.name' = 'old'`, p.id)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO observe.metric_series (project_id, key, name, service, environment, attributes, last_day)
		VALUES ($1, gen_random_uuid(), 'g', 'api', '', '{"host.name": "old"}', $2)`, p.id, e.mod.window(time.Now()).cutoff); err != nil {
		t.Fatal(err)
	}
	if n := unused(); n != 1 {
		t.Error("deleted a series in use")
	}
	if _, err := e.pool.Exec(ctx, `UPDATE observe.metric_series SET last_day = '2020-01-01' WHERE attributes->>'host.name' = 'old'`); err != nil {
		t.Fatal(err)
	}
	if n := unused(); n != 0 {
		t.Error("old series left")
	}
}

// A day that cannot be rolled up stays for the grace period, then goes.
func TestMetricRollupFails(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.mod.ensurePartitions(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM observe.metric_rollup_state`); err != nil {
		t.Fatal(err)
	}
	cutoff := day(time.Now()).AddDate(0, 0, -5)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `INSERT INTO observe.metric_rollup_state VALUES ('epoch')`)
		rows, _ := e.pool.Query(context.Background(), `SELECT c.oid::regclass::text FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE i.inhparent = 'observe.metric_rollups'::regclass`)
		var names []string
		var n string
		for rows.Next() {
			_ = rows.Scan(&n)
			names = append(names, n)
		}
		for _, n := range names {
			_, _ = e.pool.Exec(context.Background(), "DROP TABLE "+n)
		}
		_, _ = e.mod.ensurePartitions(context.Background(), time.Now())
	})
	hold := e.mod.rollMetrics(ctx, cutoff)
	if hold == nil || !hold(cutoff.AddDate(0, 0, -1)) || !hold(cutoff.AddDate(0, 0, -2)) || hold(cutoff.AddDate(0, 0, -3)) {
		t.Fatal("hold")
	}
	s := partitions
	s.Hold = e.mod.rollMetrics
	if _, err := s.DropLocked(ctx, e.pool, cutoff); err != nil {
		t.Fatal(err)
	}
	for ago, want := range map[int]int{1: 1, 2: 1, 3: 0} {
		if n := e.count(`SELECT count(*) FROM pg_class WHERE oid = to_regclass($1)`, "observe."+partition.Name("metric_points", cutoff.AddDate(0, 0, -ago))); n != want {
			t.Errorf("%d days past: %d partitions, want %d", ago, n, want)
		}
	}
	e.mod.metricRetention.Set(5)
	if e.mod.rollMetrics(ctx, cutoff) != nil {
		t.Error("metrics are not kept longer: nothing to roll up")
	}
}

func val(v *float64) string {
	if v == nil {
		return "nil"
	}
	return fmt.Sprint(*v)
}

func kvs(a ...*commonpb.KeyValue) []*commonpb.KeyValue { return a }

// withInstance is ps as sent by the server `name`.
func withInstance(ps []*metricspb.NumberDataPoint, name string) (out []*metricspb.NumberDataPoint) {
	for _, x := range ps {
		out = append(out, &metricspb.NumberDataPoint{TimeUnixNano: x.TimeUnixNano, Value: x.Value, Attributes: kvs(str("service.instance.id", name))})
	}
	return out
}
