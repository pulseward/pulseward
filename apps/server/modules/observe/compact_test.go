// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

func gaugeAt(name string, at time.Time, v float64) *metricspb.Metric {
	return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
		{TimeUnixNano: ns(at), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: kvs(str("host.name", "a"))}}}}}
}

// Equal values are stored once per project, also by concurrent exports, and last_day only moves forward.
func TestSharedValues(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key, now := e.key(p, "observe"), time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			e.export("/v1/metrics", key, metricsOf("api", gaugeAt("g", now, 1), gaugeAt("g", now.Add(-time.Second), 2), gaugeAt("h", now, 3)))
			e.export("/v1/logs", key, logsOf("api", "prod", logRecord(now, 9, "x", nil), logRecord(now, 9, "y", nil)))
		})
	}
	wg.Wait()
	e.export("/v1/metrics", key, metricsOf("api", gaugeAt("g", now.AddDate(0, 0, -3), 4)))
	e.export("/v1/metrics", e.key(other, "observe"), metricsOf("api", gaugeAt("g", now, 9)))
	if n := e.count(`SELECT count(*) FROM observe.metric_series WHERE project_id = $1 AND last_day = $2::date`, p.id, day(now)); n != 2 {
		t.Errorf("%d series, want 2", n)
	}
	if n := e.count(`SELECT count(*) FROM observe.resources WHERE project_id = $1`, p.id); n != 1 {
		t.Errorf("%d resources, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM observe.metric_points WHERE `+projectSeries+`$1)`, p.id); n != 13 {
		t.Errorf("%d points, want 13", n)
	}
	if s := get[MetricSeries](e, p, "/metrics/query?name=g&agg=max"+rangeQS(now.Add(-time.Hour), now.Add(time.Minute))); len(s.Series) != 1 {
		t.Errorf("series %+v", s.Series)
	} else {
		for _, pt := range s.Series[0].Points {
			if pt.Value != nil && *pt.Value > 2 {
				t.Errorf("another project's value %v", *pt.Value)
			}
		}
	}
}

// Rows from before migration 0019 answer the same once they are converted, next to newer ones of the same
// day; their day is neither archived nor dropped before that.
func TestConvertOld(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p := e.project()
	key := e.key(p, "observe")
	old := day(time.Now()).AddDate(0, 0, -2).Add(12 * time.Hour)
	exec := func(sql string, a ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatal(err)
		}
	}
	e.export("/v1/logs", key, logsOf("api", "prod", logRecord(old, 17, "broken", nil), logRecord(old.Add(time.Second), 9, "fine", nil)))
	e.export("/v1/traces", key, spansOfRes("api", "prod", span(randID(16), nil, "GET /old", tracepb.Span_SPAN_KIND_SERVER, old, 5*time.Millisecond, true, str("k", "v"))))
	e.export("/v1/metrics", key, metricsOf("api", gaugeAt("g", old, 1), gaugeAt("g", old.Add(time.Minute), 5)))
	queries := []string{"/logs?q=service.name=api" + rangeQS(old.Add(-time.Hour), old.Add(time.Hour)), "/metrics/query?name=g&agg=max" + rangeQS(old.Add(-time.Hour), old.Add(time.Hour))}
	read := func() (out []map[string]any) {
		for _, q := range queries {
			out = append(out, get[map[string]any](e, p, q))
		}
		return out
	}
	traces := get[tracePage](e, p, "/traces?attr=service.name=api"+rangeQS(old.Add(-time.Hour), old.Add(time.Hour)))
	if len(traces.Traces) != 1 {
		t.Fatalf("traces %+v", traces)
	}
	queries = append(queries, "/traces/"+traces.Traces[0].TraceID, "/traces?status=error&attr=service.name=api"+rangeQS(old.Add(-time.Hour), old.Add(time.Hour)),
		"/spans/top?field=deployment.environment.name"+rangeQS(old.Add(-time.Hour), old.Add(time.Hour)))
	want := read()

	logs, points := partition.Name("logs_old", old), partition.Name("metric_points_old", old)
	from, to := day(old).Format(time.RFC3339), day(old).AddDate(0, 0, 1).Format(time.RFC3339)
	exec(`DROP TABLE IF EXISTS observe.logs_old, observe.spans_old, observe.metric_points_old`)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DROP TABLE IF EXISTS observe.logs_old, observe.spans_old, observe.metric_points_old`)
	})
	// The columns of 0002, 0004 and 0015.
	exec(`CREATE TABLE observe.logs_old (id bigint, project_id uuid, timestamp timestamptz, observed_at timestamptz, severity_number smallint, severity_text text, body text, body_json jsonb,
		trace_id bytea, span_id bytea, service text, environment text, scope text, resource jsonb, attributes jsonb) PARTITION BY RANGE (timestamp)`)
	exec(`CREATE TABLE observe.metric_points_old (project_id uuid, name text, service text, environment text, time timestamptz, start_time timestamptz, attributes jsonb, value float8, count bigint,
		sum float8, min float8, max float8, bucket_counts bigint[], explicit_bounds float8[], quantiles jsonb, exemplars jsonb, cumulative boolean) PARTITION BY RANGE (time)`)
	exec(`CREATE TABLE observe.spans_old (project_id uuid, trace_id bytea, span_id bytea, parent_span_id bytea, name text, kind smallint, start_time timestamptz, end_time timestamptz, duration_ns bigint,
		status_code smallint, status_message text, service text, environment text, scope text, resource jsonb, attributes jsonb, events jsonb, links jsonb) PARTITION BY RANGE (start_time)`)
	exec(`CREATE TABLE observe.` + partition.Name("spans_old", old) + ` PARTITION OF observe.spans_old FOR VALUES FROM ('` + from + `') TO ('` + to + `')`)
	exec(`INSERT INTO observe.spans_old SELECT project_id, trace_id, span_id, parent_span_id, name, kind, start_time, end_time, duration_ns, status_code, status_message, service, environment, scope,
		`+resourceOf("t")+`, attributes, events, links FROM observe.spans t WHERE project_id = $1`, p.id)
	exec(`DELETE FROM observe.spans WHERE project_id = $1`, p.id)
	exec(`CREATE TABLE observe.` + logs + ` PARTITION OF observe.logs_old FOR VALUES FROM ('` + from + `') TO ('` + to + `')`)
	exec(`CREATE TABLE observe.` + points + ` PARTITION OF observe.metric_points_old FOR VALUES FROM ('` + from + `') TO ('` + to + `')`)
	exec(`INSERT INTO observe.logs_old SELECT t.id, t.project_id, t.timestamp, t.observed_at, t.severity_number, t.severity_text, t.body, t.body_json, t.trace_id, t.span_id, t.service, t.environment,
		t.scope, `+resourceOf("t")+`, t.attributes FROM observe.logs t WHERE project_id = $1`, p.id)
	exec(`INSERT INTO observe.metric_points_old SELECT project_id, name, service, environment, time, start_time, attributes, value, count, sum, min, max, bucket_counts, explicit_bounds, quantiles, exemplars,
		cumulative FROM `+pointsTable+` t WHERE project_id = $1 AND value = 1`, p.id) // the other one is a newer row of that day
	exec(`INSERT INTO observe.metric_points_old (project_id, name, service, environment, time, attributes) VALUES (gen_random_uuid(), 'gone', 'x', '', $1, '{}')`, old) // of a deleted project
	exec(`DELETE FROM observe.logs WHERE project_id = $1`, p.id)
	exec(`DELETE FROM observe.resources WHERE project_id = $1`, p.id)
	exec(`DELETE FROM observe.metric_points WHERE value = 1 AND `+projectSeries+`$1)`, p.id)

	var buf bytes.Buffer
	if n, err := e.mod.ArchiveDay(ctx, "", p.id, "logs", day(old), &buf); n != 0 || !errors.Is(err, kernel.ErrNotYet) {
		t.Errorf("archived a day before its conversion: %d, %v", n, err)
	}
	// An error keeps the old day, and holds the day that is due.
	exec(`ALTER TABLE observe.logs ADD CONSTRAINT refuse CHECK (body <> 'fine') NOT VALID`)
	hold := e.mod.beforeDrop(ctx, day(old).AddDate(0, 0, 1))
	exec(`ALTER TABLE observe.logs DROP CONSTRAINT refuse`)
	if hold == nil || !hold(day(old)) || e.count(`SELECT count(*) FROM observe.`+logs) != 2 {
		t.Fatal("a failed conversion must keep the day")
	}
	if _, err := e.mod.Purge(ctx, p.id, "logs", time.Now()); err == nil {
		t.Error("purged a project whose old rows would come back")
	}
	select {
	case <-e.mod.recentDone:
	default:
		t.Error("alert rules must not wait longer after a failure")
	}
	// On a full disk nothing is held, and the old day goes only once it is past the retention.
	exec(`CREATE OR REPLACE FUNCTION observe.test_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'full' USING ERRCODE = '53100'; END $$`)
	exec(`CREATE TRIGGER test_full BEFORE INSERT ON observe.` + partition.Name("logs", old) + ` FOR EACH ROW EXECUTE FUNCTION observe.test_full()`)
	hold = e.mod.beforeDrop(ctx, day(old))
	exec(`DROP FUNCTION observe.test_full() CASCADE`)
	if hold != nil || e.count(`SELECT count(*) FROM observe.`+logs) != 2 {
		t.Fatal("full disk")
	}
	if err := e.mod.convertOld(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Errorf("converted:\n%v\nwant\n%v", got, want)
	}
	if e.count(`SELECT count(*) FROM pg_class WHERE relname LIKE '%\_old%' AND relnamespace = 'observe'::regnamespace`) != 0 {
		t.Error("old tables left")
	}
	if err := e.mod.convertOld(ctx); err != nil {
		t.Fatal("nothing left to do:", err)
	}
}

// More distinct values than are held at once keep their ids, also when they come again on a later day.
func TestInternInParts(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	today := day(time.Now())
	big := strings.Repeat("x", internBytes/8)
	var rows [][]any
	for i := range 60 {
		at := today
		if i < 20 {
			at = today.AddDate(0, 0, -1)
		}
		rows = append(rows, []any{map[string]any{"k": fmt.Sprint(i%20, big)}, at})
	}
	ids, err := resourceTable.intern(t.Context(), e.mod, p.id, rows, func(row []any) ([]string, map[string]any, time.Time) {
		return nil, row[0].(map[string]any), row[1].(time.Time)
	})
	if err != nil {
		t.Fatal(err)
	}
	distinct := map[int64]bool{}
	for i, id := range ids {
		distinct[id] = true
		if id != ids[i%20] || e.count(`SELECT count(*) FROM observe.resources WHERE id = $1 AND resource->>'k' LIKE $2 AND last_day = $3::date`, id, fmt.Sprint(i%20)+"x%", today) != 1 {
			t.Fatalf("row %d has id %d", i, id)
		}
	}
	if len(distinct) != 20 {
		t.Errorf("%d ids", len(distinct))
	}
}
