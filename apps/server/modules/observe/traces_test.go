// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func TestTraceRootsAndSpanFilters(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-20 * time.Minute)

	// A trace with its root: api server span -> api client span -> db server span (failing).
	full := randID(16)
	root := span(full, nil, "GET /cart", tracepb.Span_SPAN_KIND_SERVER, t0, 200*time.Millisecond, false)
	call := span(full, root.SpanId, "GET db", tracepb.Span_SPAN_KIND_CLIENT, t0.Add(time.Millisecond), 100*time.Millisecond, false)
	dbSpan := span(full, call.SpanId, "query", tracepb.Span_SPAN_KIND_SERVER, t0.Add(2*time.Millisecond), 90*time.Millisecond, true)
	e.export("/v1/traces", key, spansOfRes("api", "prod", root, call))
	e.export("/v1/traces", key, spansOfRes("db", "prod", dbSpan))
	// An orphan trace: the caller's span never arrives, so the earliest server span is its root.
	orphan := randID(16)
	missing := randID(8)
	entry := span(orphan, missing, "POST /pay", tracepb.Span_SPAN_KIND_SERVER, t0.Add(time.Minute), 50*time.Millisecond, true)
	inner := span(orphan, entry.SpanId, "charge", tracepb.Span_SPAN_KIND_INTERNAL, t0.Add(time.Minute+time.Millisecond), 10*time.Millisecond, false)
	later := span(orphan, missing, "POST /pay/retry", tracepb.Span_SPAN_KIND_SERVER, t0.Add(time.Minute+20*time.Millisecond), 5*time.Millisecond, false)
	e.export("/v1/traces", key, spansOfRes("api", "prod", entry, inner, later))

	ids := func(qs string) string {
		var out []string
		for _, tr := range get[tracePage](e, p, "/traces"+qs).Traces {
			out = append(out, tr.RootName)
		}
		return strings.Join(out, ",")
	}
	if got := ids(""); got != "POST /pay,GET /cart" {
		t.Fatalf("traces %q", got)
	}
	all := get[tracePage](e, p, "/traces").Traces
	if o := all[0]; o.TraceID != hex.EncodeToString(orphan) || o.SpanCount != 3 || o.ErrorCount != 1 || o.DurationMs != 50 {
		t.Errorf("orphan trace %+v", o)
	}
	// Pages of one trace each still list both, newest first, without overlap.
	pg := get[tracePage](e, p, "/traces?limit=1")
	if len(pg.Traces) != 1 || pg.Traces[0].RootName != "POST /pay" || pg.NextCursor == nil {
		t.Fatalf("first page %+v", pg)
	}
	if got := ids("?limit=1&cursor=" + *pg.NextCursor); got != "GET /cart" {
		t.Errorf("second page %q", got)
	}

	for qs, want := range map[string]string{
		"?q=pay":                    "POST /pay",
		"?status=ok":                "",
		"?service=db":               "GET /cart",
		"?status=error&service=api": "POST /pay,GET /cart", // any span of the trace each
		// One span must match all: db's failing server span, api's server spans.
		"?service=db&spanKind=server&status=error":     "GET /cart",
		"?service=api&spanKind=server&status=error":    "POST /pay",
		"?service=api&spanName=GET+db":                 "GET /cart",
		"?service=api&spanName=GET+db&spanKind=server": "",
		"?spanKind=internal,client":                    "POST /pay,GET /cart",
		"?spanName=POST+/pay/retry&status=ok":          "POST /pay",
	} {
		if got := ids(qs); got != want {
			t.Errorf("%s: %q, want %q", qs, got, want)
		}
	}
	if code, _, _ := e.do("GET", p.api("/traces?spanKind=server,bogus"), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
		t.Errorf("bad spanKind: %d", code)
	}
	// Span by span for /spans/top and alert rules: api's server spans, one failing out of three.
	top := get[TopField](e, p, "/spans/top?field=name&service=api&spanKind=server")
	if top.Total != 3 {
		t.Errorf("top spans total %d", top.Total)
	}
	rule := AlertRule{ProjectID: p.id, Signal: "spans", Agg: "error_rate", Filters: "service=api&spanKind=server", WindowMinutes: 60}
	if v, err := e.mod.evaluate(context.Background(), rule, time.Now(), false); err != nil || v == nil || *v < 0.33 || *v > 0.34 {
		t.Errorf("error rate %v %v", v, err)
	}
	// root=true counts what the trace list lists by its received root: the q of the Traces page
	// on root spans only ("cart" also names no child), root=false the other spans.
	for filters, want := range map[string]float64{"root=true": 1, "root=true&q=cart": 1, "root=true&q=db": 0, "root=false&q=db": 1, "root=false": 5} {
		rule := AlertRule{ProjectID: p.id, Signal: "spans", Agg: "count", Filters: filters, WindowMinutes: 60}
		if v, err := e.mod.evaluate(context.Background(), rule, time.Now(), false); err != nil || v == nil || *v != want {
			t.Errorf("%s: %v %v, want %v", filters, v, err, want)
		}
	}
	if code, _, _ := e.do("GET", p.api("/spans/top?field=name&root=yes"), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
		t.Errorf("bad root: %d", code)
	}

	// Narrowing one trace: error spans only, a limit, and the total of the trace.
	type detail struct {
		Spans []Span
		Total int
	}
	d := get[detail](e, p, "/traces/"+hex.EncodeToString(full)+"?status=error")
	if len(d.Spans) != 1 || d.Spans[0].Name != "query" || d.Total != 3 {
		t.Errorf("error spans %+v", d)
	}
	d = get[detail](e, p, "/traces/"+hex.EncodeToString(full)+"?limit=2")
	if len(d.Spans) != 2 || d.Total != 3 {
		t.Errorf("limited %d of %d", len(d.Spans), d.Total)
	}
	if d = get[detail](e, p, "/traces/"+hex.EncodeToString(full)+"?spanName=nothing"); len(d.Spans) != 0 || d.Total != 3 {
		t.Errorf("no match %+v", d)
	}
	// Another project sees neither the orphan trace nor the narrowed detail.
	other := e.project()
	if got := get[tracePage](e, other, "/traces?spanKind=server").Traces; len(got) != 0 {
		t.Errorf("other project traces %+v", got)
	}
	if code, _, _ := e.do("GET", other.api("/traces/"+hex.EncodeToString(orphan)+"?status=error"), map[string]string{"X-Test-User": other.owner}, nil); code != 404 {
		t.Errorf("other project reads orphan trace: %d", code)
	}
	for _, bad := range []string{"?status=ok", "?limit=0", "?limit=10001"} {
		if code, _, _ := e.do("GET", p.api("/traces/"+hex.EncodeToString(full)+bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// The orphan search reads at most 20 server spans per trace asked for, whether they match the
// filters or not: a page cut by that cap ends at the last span read, and the next pages continue
// below it without gaps or duplicates.
func TestTraceOrphanProbeCap(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-20 * time.Minute)
	orphan := randID(16)
	e.export("/v1/traces", key, spansOfRes("api", "prod", span(orphan, randID(8), "POST /pay", tracepb.Span_SPAN_KIND_SERVER, t0, time.Millisecond, false)))
	// A trace with its root and 45 server spans after it, all newer than the orphan: limit=1 asks
	// for 2 traces, so 40 of them are probed and the root lies below the cut.
	full := randID(16)
	root := span(full, nil, "GET /cart", tracepb.Span_SPAN_KIND_CLIENT, t0.Add(time.Minute), time.Second, false)
	spans := []*tracepb.Span{root}
	for i := range 45 {
		spans = append(spans, span(full, root.SpanId, "cart", tracepb.Span_SPAN_KIND_SERVER, t0.Add(time.Minute+time.Duration(i+1)*time.Millisecond), time.Millisecond, false))
	}
	e.export("/v1/traces", key, spansOfRes("api", "prod", spans...))

	pages := func(qs string) (got []string, sizes []int) {
		path := "/traces?limit=1" + qs
		for range 5 {
			pg := get[tracePage](e, p, path)
			for _, tr := range pg.Traces {
				got = append(got, tr.RootName)
			}
			sizes = append(sizes, len(pg.Traces))
			if pg.NextCursor == nil {
				break
			}
			path = "/traces?limit=1" + qs + "&cursor=" + *pg.NextCursor
		}
		return got, sizes
	}
	if got, sizes := pages(""); strings.Join(got, ",") != "GET /cart,POST /pay" || sizes[0] != 0 {
		t.Errorf("pages %q %v", got, sizes)
	}
	// None of the 45 newer server spans matches q: the first page reads 40 of them and ends empty
	// at the cap, the second reads the rest and finds the orphan.
	if got, sizes := pages("&q=pay"); strings.Join(got, ",") != "POST /pay" || len(sizes) < 2 || sizes[0] != 0 {
		t.Errorf("filtered pages %q %v", got, sizes)
	}
}

// The catalog row of a metric is rewritten only for something new or once a minute, not on every
// export (senders repeat the same metrics every few seconds).
func TestMetricCatalogWrites(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Add(-5 * time.Minute)
	send := func(service string, at time.Time, attrs ...*commonpb.KeyValue) (version, keys string) {
		t.Helper()
		e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: testResource(service, "prod"),
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "queue.depth", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
				DataPoints: []*metricspb.NumberDataPoint{{TimeUnixNano: ns(at), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 1}, Attributes: attrs}}}}}}}},
		}}})
		if err := e.pool.QueryRow(t.Context(), `SELECT xmin::text, array_to_string(services, ',') || ' ' || array_to_string(attribute_keys, ',')
			FROM observe.metrics WHERE project_id = $1 AND name = 'queue.depth'`, p.id).Scan(&version, &keys); err != nil {
			t.Fatal(err)
		}
		return version, keys
	}
	v1, _ := send("api", now)
	if v2, _ := send("api", now.Add(10*time.Second)); v2 != v1 {
		t.Fatal("an unchanged metric rewrote its catalog row")
	}
	v3, keys := send("worker", now.Add(20*time.Second), str("queue", "mail"))
	if v3 == v1 || !strings.Contains(keys, "api,worker") || !strings.Contains(keys, "queue") {
		t.Fatalf("new service and attribute key not stored: %q", keys)
	}
	if v4, _ := send("api", now.Add(2*time.Minute)); v4 == v3 {
		t.Fatal("last_seen not moved after a minute")
	}
}

func TestMetricCatalogAggs(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Add(-5 * time.Minute)
	pt := []*metricspb.NumberDataPoint{{TimeUnixNano: ns(now), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 1}}}
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "queue.depth", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: pt}}},
			{Name: "http.requests", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true, DataPoints: pt,
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE}}},
		}}},
	}}})
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource:     testResource("worker", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "jobs.done", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: pt}}}}}},
	}}})
	cat := get[struct{ Metrics []MetricInfo }](e, p, "/metrics").Metrics
	aggs := map[string]string{}
	for _, m := range cat {
		aggs[m.Name] = strings.Join(m.Aggs, ",")
	}
	if aggs["queue.depth"] != "avg,sum,min,max" || aggs["http.requests"] != "rate,increase,avg,sum,min,max" {
		t.Errorf("aggs %v", aggs)
	}
	names := func(qs string) string {
		var out []string
		for _, m := range get[struct{ Metrics []MetricInfo }](e, p, "/metrics"+qs).Metrics {
			out = append(out, m.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names("?q=REQ"); got != "http.requests" {
		t.Errorf("q: %q", got)
	}
	if got := names("?service=worker"); got != "jobs.done" {
		t.Errorf("service: %q", got)
	}
	code, _, body := e.do("GET", p.api("/metrics/query?name=queue.depth&agg=p95"), map[string]string{"X-Test-User": p.owner}, nil)
	if code != 422 || !strings.Contains(string(body), "avg, sum, min, max") {
		t.Errorf("bad agg: %d %s", code, body)
	}
}

// "All projects" pages roots read per project in index order: interleaved roots of three projects
// come back newest first across them, every trace once, with nothing skipped between pages.
func TestTraceRootsAcrossProjects(t *testing.T) {
	e := newEnv(t)
	a := e.project()
	ps := []proj{a, e.sibling(a, "api"), e.sibling(a, "db")}
	t0 := time.Now().UTC().Add(-30 * time.Minute)
	var want []string
	for i := range 12 {
		p := ps[i%3]
		name := fmt.Sprintf("op-%02d", i)
		e.export("/v1/traces", e.key(p, "observe"), spansOfRes("svc", "prod", span(randID(16), nil, name, tracepb.Span_SPAN_KIND_SERVER, t0.Add(time.Duration(i)*time.Second), time.Millisecond, false)))
		want = append([]string{name}, want...)
	}
	var got []string
	path := "/traces?limit=5"
	for range 5 {
		code, _, b := e.do("GET", "/api/v1/orgs/"+a.org+"/observe"+path, map[string]string{"X-Test-User": a.owner}, nil)
		var pg tracePage
		if err := json.Unmarshal(b, &pg); code != 200 || err != nil {
			t.Fatalf("page %d %s", code, b)
		}
		for _, tr := range pg.Traces {
			got = append(got, tr.RootName)
		}
		if pg.NextCursor == nil {
			break
		}
		path = "/traces?limit=5&cursor=" + *pg.NextCursor
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("pages %v, want %v", got, want)
	}
}
