// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	cumulative = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE
	delta      = metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA
)

func metricsOf(service string, ms ...*metricspb.Metric) *metricspb.MetricsData {
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: testResource(service, "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: ms}}}}}
}

func rangeQS(from, to time.Time) string {
	return "&from=" + from.UTC().Format(time.RFC3339) + "&to=" + to.UTC().Format(time.RFC3339)
}

// Bodies of empty messages decode to hundreds of times their size: they are refused before
// decoding, over every OTLP encoding, and what is let through costs no more than it was charged.
func TestDecodeCost(t *testing.T) {
	empty := func(n int) []byte { // a LogsData with n empty log records
		recs := bytes.Repeat([]byte{0x12, 0}, n)
		return msgField(nil, 1, msgField(nil, 2, recs))
	}
	e := newEnv(t)
	key := e.key(e.project(), "observe")
	js := []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Repeat("{},", 300000) + `{}]}]}]}`)
	frame := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(empty(300000))))
	for _, c := range []struct {
		path, typ string
		body      []byte
	}{
		{"/ingest/observe/v1/logs", "application/x-protobuf", empty(300000)},
		{"/ingest/observe/v1/logs", "application/json", js},
		{grpcServices["/v1/logs"], "application/grpc", append(frame, empty(300000)...)},
	} {
		code, h, b := e.do("POST", c.path, map[string]string{"Authorization": "Bearer " + key, "Content-Type": c.typ}, c.body)
		if c.typ == "application/grpc" {
			if got := h.Get(http.TrailerPrefix + "Grpc-Status"); got != "3" {
				t.Errorf("grpc status %q", got)
			}
		} else if code != 413 {
			t.Errorf("%s: %d %s", c.typ, code, b[:min(len(b), 100)])
		}
	}
	if len(e.mod.projectMem) != 0 {
		t.Errorf("memory still charged: %v", e.mod.projectMem)
	}

	// Ordinary records stay within what their bytes are charged, so full-size bodies still pass.
	rec := &logspb.LogRecord{TimeUnixNano: ns(testNow), SeverityNumber: 9, SeverityText: "INFO",
		Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "GET /api/products/12 200 in 12ms"}},
		Attributes: []*commonpb.KeyValue{str("http.route", "/api/products/:id"), str("http.method", "GET"), str("user.id", "u-12"), str("k8s.pod.name", "api-1")}}
	msg := logsOf("api", "prod", slices.Repeat([]*logspb.LogRecord{rec}, 5000)...)
	md := msg.ProtoReflect().Descriptor()
	pb, _ := proto.Marshal(msg)
	jb, _ := protojson.Marshal(msg)
	if got := decodeCost(md, pb, maxMessageDepth); got > int64(len(pb))*protoFactor || got == 0 {
		t.Errorf("protobuf cost %d for %d bytes", got, len(pb))
	}
	if got := jsonCost(jb); got > int64(len(jb))*jsonFactor || got == 0 {
		t.Errorf("JSON cost %d for %d bytes", got, len(jb))
	}
	if raceEnabled {
		return
	}
	attrs := func(n int) []byte { // records with 100 empty attributes each
		return msgField(nil, 1, msgField(nil, 2, bytes.Repeat(msgField(nil, 2, bytes.Repeat([]byte{0x32, 0}, 100)), n/100)))
	}
	for name, body := range map[string][]byte{"records": empty(50000), "attributes": attrs(300000)} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)(body, false, testWindow()); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		got, cost := int64(after.TotalAlloc-before.TotalAlloc), decodeCost(md, body, maxMessageDepth)
		t.Logf("%s: allocated %d, charged %d", name, got, cost)
		if got > cost*5/4 {
			t.Errorf("%s: allocated %d, charged %d", name, got, cost)
		}
	}
	// Nesting beyond protobuf's own limit neither crashes the count nor decodes.
	deep := []byte{}
	for range 12000 {
		deep = msgField(nil, 1, msgField(nil, 5, deep)) // AnyValue.array_value.values
	}
	if err := proto.Unmarshal(deep, &commonpb.ArrayValue{}); err == nil {
		t.Error("deep value decoded")
	}
	decodeCost((&commonpb.ArrayValue{}).ProtoReflect().Descriptor(), deep, maxMessageDepth)
}

// A database failure answers a status exporters retry; data the database refuses does not.
func TestStoreFailure(t *testing.T) {
	e := newEnv(t)
	key := e.key(e.project(), "observe")
	msg := logsOf("api", "prod", logRecord(time.Now(), 9, "x", nil))
	pb, _ := proto.Marshal(msg)
	post := func(path, typ string, body []byte) (int, http.Header) {
		code, h, _ := e.do("POST", path, map[string]string{"Authorization": "Bearer " + key, "Content-Type": typ}, body)
		return code, h
	}
	live := e.mod.deps.Pool
	down, err := pgxpool.New(context.Background(), live.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	down.Close()
	for _, step := range []string{"redaction rules", "rows"} { // the second round has the rules cached
		e.mod.deps.Pool = down
		if code, h := post("/ingest/observe/v1/logs", "application/x-protobuf", pb); code != 503 || h.Get("Retry-After") == "" {
			t.Errorf("%s: %d %v", step, code, h)
		}
		frame := append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(pb))), pb...)
		if _, h := post(grpcServices["/v1/logs"], "application/grpc", frame); h.Get(http.TrailerPrefix+"Grpc-Status") != "14" {
			t.Errorf("%s: grpc %v", step, h)
		}
		e.mod.deps.Pool = live
		if code, _ := post("/ingest/observe/v1/logs", "application/x-protobuf", pb); code != 200 {
			t.Errorf("%s: after recovery %d", step, code)
		}
	}
	if _, err := live.Exec(context.Background(), `ALTER TABLE observe.logs ADD CONSTRAINT refuse CHECK (body <> 'refused') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	defer live.Exec(context.Background(), `ALTER TABLE observe.logs DROP CONSTRAINT refuse`) //nolint:errcheck
	pb, _ = proto.Marshal(logsOf("api", "prod", logRecord(time.Now(), 9, "refused", nil)))
	if code, _ := post("/ingest/observe/v1/logs", "application/x-protobuf", pb); code != 500 {
		t.Errorf("refused data: %d", code)
	}
}

// A long service name is cut instead of failing the whole batch at the index row limit, and too
// many JSON objects are refused, not cut silently.
func TestIngestBounds(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	long := ""
	for len(long) < 3500 {
		long += uniq()
	}
	e.export("/v1/logs", key, logsOf(long, "prod", logRecord(time.Now(), 9, "long", nil)))
	if got := get[struct{ Logs []LogRecord }](e, p, "/logs?q=long").Logs; len(got) != 1 || got[0].Service != long[:256] {
		t.Errorf("logs %+v", got)
	}
	for n, want := range map[int]error{maxLineObjects: nil, maxLineObjects + 1: errTooManyEntries} {
		for _, body := range []string{strings.Repeat("{}\n", n), "[" + strings.Repeat("{},", n-1) + "{}]"} {
			seen := 0
			if err := eachObject([]byte(body), func(map[string]any) { seen++ }); err != want || (err == nil && seen != n) {
				t.Errorf("%d objects: %d read, %v", n, seen, err)
			}
		}
	}
}

// A trace that crosses projects is one row with the figures of all its spans; filters match any
// project's spans; without a visible root it is still listed, once.
func TestTraceAcrossProjects(t *testing.T) {
	e := newEnv(t)
	web := e.project()
	api := e.sibling(web, "api")
	db := e.sibling(web, "db")
	t0 := time.Now().UTC().Add(-10 * time.Minute)
	server, clientKind := tracepb.Span_SPAN_KIND_SERVER, tracepb.Span_SPAN_KIND_CLIENT
	id, lost := randID(16), randID(16)
	root := span(id, nil, "GET /shop", server, t0, time.Second, false)
	call := span(id, root.SpanId, "fetch", clientKind, t0.Add(time.Millisecond), 500*time.Millisecond, false)
	e.export("/v1/traces", e.key(web, "observe"), spansOfRes("web", "prod", root, call, span(randID(16), nil, "GET /other", server, t0.Add(-time.Minute), time.Second, false)))
	entry := span(lost, randID(8), "GET /lost", server, t0.Add(2*time.Second), time.Second, false)
	e.export("/v1/traces", e.key(api, "observe"), spansOfRes("api", "prod", span(id, call.SpanId, "GET /api", server, t0.Add(10*time.Millisecond), 100*time.Millisecond, true), entry))
	e.export("/v1/traces", e.key(db, "observe"), spansOfRes("db", "prod", span(lost, entry.SpanId, "query", server, t0.Add(3*time.Second), time.Second, false)))
	list := func(qs string) string {
		code, _, b := e.do("GET", "/api/v1/orgs/"+web.org+"/observe/traces?"+qs, map[string]string{"X-Test-User": web.owner}, nil)
		var pg tracePage
		if err := json.Unmarshal(b, &pg); code != 200 || err != nil {
			t.Fatalf("%s: %d %s", qs, code, b)
		}
		var out []string
		for _, tr := range pg.Traces {
			out = append(out, fmt.Sprintf("%s:%d:%d:%s", tr.RootName, tr.SpanCount, tr.ErrorCount, strings.Join(tr.Services, "+")))
		}
		return strings.Join(out, " ")
	}
	const shop, lostRow = "GET /shop:3:1:api+web", "GET /lost:2:0:api+db"
	for qs, want := range map[string]string{
		"":                                 lostRow + " " + shop + " GET /other:1:0:web",
		"service=api":                      lostRow + " " + shop,
		"service=api&spanKind=server":      lostRow + " " + shop,
		"status=error":                     shop,
		"project=api":                      "GET /lost:1:0:api GET /api:1:1:api", // the root's project is not in view
		"service=api&project=web":          "",
		"attr=service.name%3Ddb":           lostRow,
		"spanName=GET+%2Fapi&status=error": shop,
	} {
		if got := list(qs); got != want {
			t.Errorf("%q: %q, want %q", qs, got, want)
		}
	}
	// Two root spans of one trace: both rows carry the trace's figures.
	twice := randID(16)
	e.export("/v1/traces", e.key(web, "observe"), spansOfRes("web", "prod", span(twice, nil, "A", server, t0.Add(4*time.Second), time.Second, false), span(twice, nil, "B", server, t0.Add(5*time.Second), time.Second, false)))
	if got := list("limit=2"); got != "B:2:0:web A:2:0:web" {
		t.Errorf("two roots: %q", got)
	}
}

// Text Postgres cannot store and numbers jsonb cannot hold are answered 422 (404 in a path).
func TestBadText(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	do := func(method, path string, body any) (int, string) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b)
		return code, string(out)
	}
	for path, want := range map[string]int{
		"/logs?q=%00": 422, "/logs?q=%ff": 422, "/logs?service=%00": 422, "/logs?attr=a%3D%00": 422, "/traces?q=%00": 422, "/metrics?q=%00": 422,
		"/views?page=%00": 422, "/traces/" + strings.Repeat("a", 32) + "?service=%00": 422, "/services/%00": 404,
		"/logs?attr=a%3D1e999999": 200, "/logs?q=a%3D1e-999999": 200, "/logs?q=a%3D1e300": 200, "/logs?attr=" + url.QueryEscape("a="+strings.Repeat("9", 200000)): 200,
	} {
		if code, b := do("GET", p.api(path), nil); code != want {
			t.Errorf("%.60s: %d %.100s", path, code, b)
		}
	}
	rules := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	for _, in := range []map[string]any{{"filters": "q=%00"}, {"filters": "q=a\x00"}, {"name": "a\x00"}, {"signal": "metrics", "metric": "m\x00", "agg": "avg"}, {"signal": "metrics", "metric": "m", "agg": "avg", "filters": "service=%00"}} {
		rule := map[string]any{"name": "R", "enabled": false, "signal": "logs", "op": ">", "threshold": 1, "windowMinutes": 5, "channels": []string{"c1"}}
		for k, v := range in {
			rule[k] = v
		}
		if code, b := do("POST", rules, rule); code != 422 {
			t.Errorf("rule %q: %d %s", in, code, b)
		}
	}
}

func TestRedactJSONLines(t *testing.T) {
	r := newRedactor(false, []string{"password"}, []string{"email"})
	pad := strings.Repeat("y", 33<<10)
	many := make([]string, 300) // beyond the attribute cap, so the attributes may miss the key
	for i := range many {
		many[i] = fmt.Sprintf(`"k%d":1`, i)
	}
	for name, c := range map[string]struct{ line, keep string }{
		"plain":         {`{"password":"hunter2","x":"y"}`, `"x":"y"`},
		"leading space": {` {"password":"hunter2","x":"y"}`, `"x":"y"`},
		"cut":           {`{"password":"hunter2","x":"` + pad + `"}`, `"x":"yyy`},
		"cut secret":    {`{"a":1,"password":"hunter2` + pad + `"}`, `"a":1`},
		"cut map":       {`{"a":1,"m":{"password":"hunter2","x":"` + pad + `"}}`, `"a":1`},
		"many keys":     {`{` + strings.Join(many, ",") + `,"password":"hunter2"}`, `"k299":1`},
		"nested":        {`{"m":{"password":"hunter2"},"a":1}`, `"a":1`},
	} {
		loki, plain := &batch{}, &batch{}
		if err := lokiEntry(loki, testWindow(), newStream(nil), fmt.Sprint(testNow.UnixNano()), c.line, nil, func(int) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := eachObject([]byte(c.line), func(o map[string]any) { logObject(plain, o, testWindow(), nil, "") }); err != nil {
			t.Fatal(err)
		}
		for _, b := range []*batch{loki, plain} {
			r.batch(sigLogs, b)
			if body := b.rows[0][4].(string); strings.Contains(body, "hunter2") || len(body) > maxBodyLen || (b == loki && !strings.Contains(body, c.keep)) {
				t.Errorf("%s: body %.120s", name, body)
			}
		}
	}
	// Text that only looks like JSON, and lines without a dropped key, keep their text.
	for _, s := range []string{"{user} logged in", `{"b":1,"a":"<x>"}`, `{"a":1} password=x`, "{" + pad, `{"x":"` + pad} {
		if s = clean(s, maxBodyLen); r.jsonLine(s) != s && !strings.HasPrefix(s, `{"x"`) {
			t.Errorf("changed %.40s", s)
		}
	}
}

func points30(now time.Time, val func(i int) int64) (ps []*metricspb.NumberDataPoint) {
	for i := range 30 { // one export a minute
		at := now.Add(time.Duration(i-30) * time.Minute)
		ps = append(ps, &metricspb.NumberDataPoint{StartTimeUnixNano: ns(now.Add(-time.Hour)), TimeUnixNano: ns(at), Value: &metricspb.NumberDataPoint_AsInt{AsInt: val(i)}})
	}
	return ps
}

// rate is per second whatever the bucket: buckets shorter than the export interval do not
// multiply it, and sparse deltas in long buckets are not inflated.
func TestRateShortBuckets(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	now := time.Now().UTC().Truncate(time.Minute)
	sum := func(name string, tmp metricspb.AggregationTemporality, ps []*metricspb.NumberDataPoint) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{AggregationTemporality: tmp, IsMonotonic: true, DataPoints: ps}}}
	}
	deltas := points30(now, func(int) int64 { return 60 })
	for _, d := range deltas {
		d.StartTimeUnixNano = d.TimeUnixNano - uint64(time.Minute)
	}
	e.export("/v1/metrics", e.key(p, "observe"), metricsOf("a", sum("cum", cumulative, points30(now, func(i int) int64 { return int64(60 * i) })), sum("del", delta, deltas),
		sum("rare", delta, deltas[29:])))
	for _, name := range []string{"cum", "del"} {
		for _, r := range []time.Duration{5 * time.Minute, 15 * time.Minute, 29 * time.Minute} {
			s := get[MetricSeries](e, p, "/metrics/query?name="+name+rangeQS(now.Add(-r), now))
			n := 0
			for _, pt := range s.Series[0].Points {
				if pt.Value != nil {
					if n++; math.Abs(*pt.Value-1) > 1e-9 {
						t.Errorf("%s over %v at %v: %v/s, want 1", name, r, pt.T, *pt.Value)
					}
				}
			}
			if n < 5 {
				t.Errorf("%s over %v: %d points", name, r, n)
			}
		}
	}
	s := get[MetricSeries](e, p, "/metrics/query?name=rare"+rangeQS(now.Add(-7*24*time.Hour), now)) // 3 h buckets
	for _, pt := range s.Series[0].Points {
		if pt.Value != nil && math.Abs(*pt.Value-60.0/10800) > 1e-9 {
			t.Errorf("rare: %v", *pt.Value)
		}
	}
}

// Apps may send one metric with different temporalities; the catalog keeps only the last sender's.
func TestMixedTemporality(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	now := time.Now().UTC().Truncate(time.Minute)
	send := func(service string, tmp metricspb.AggregationTemporality, v func(int) int64) {
		e.export("/v1/metrics", e.key(p, "observe"), metricsOf(service, &metricspb.Metric{Name: "reqs", Data: &metricspb.Metric_Sum{
			Sum: &metricspb.Sum{AggregationTemporality: tmp, IsMonotonic: true, DataPoints: points30(now, v)}}}))
	}
	check := func(last string) {
		t.Helper()
		s := get[MetricSeries](e, p, "/metrics/query?name=reqs&agg=increase&groupBy=service.name"+rangeQS(now.Add(-20*time.Minute), now))
		if len(s.Series) != 2 {
			t.Fatalf("%d series, want 2", len(s.Series))
		}
		for _, x := range s.Series {
			for _, pt := range x.Points {
				if pt.Value != nil && math.Abs(*pt.Value-60) > 1e-9 {
					t.Errorf("catalog says %s, %s at %v: %v a minute, want 60", last, *x.Group, pt.T, *pt.Value)
				}
			}
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := e.pool.Exec(t.Context(), sql, p.id); err != nil {
			t.Fatal(err)
		}
	}
	send("total", cumulative, func(i int) int64 { return int64(60 * i) })
	send("steps", delta, func(int) int64 { return 60 })
	check("delta")
	exec(`UPDATE observe.metrics SET temporality = 'cumulative' WHERE project_id = $1`)
	check("cumulative")
	// Points stored before they had their own temporality use the catalog's.
	exec(`DELETE FROM observe.metric_points WHERE series_id IN (SELECT id FROM observe.metric_series WHERE project_id = $1 AND service = 'steps')`)
	exec(`UPDATE observe.metric_points SET cumulative = NULL WHERE ` + projectSeries + `$1)`)
	send("steps", delta, func(int) int64 { return 60 })
	exec(`UPDATE observe.metrics SET temporality = 'cumulative' WHERE project_id = $1`)
	check("cumulative, old points")
}

// An exponential histogram that grows moves its bounds: buckets are never subtracted from other
// buckets' previous counts.
func TestExponentialHistogramGrows(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	now := time.Now().UTC().Truncate(time.Hour)
	var ps []*metricspb.ExponentialHistogramDataPoint
	for i := range 30 {
		n := uint64(100 * (i + 1)) // 100 values a minute in (512, 1024]
		d := &metricspb.ExponentialHistogramDataPoint{StartTimeUnixNano: ns(now.Add(-2 * time.Hour)), TimeUnixNano: ns(now.Add(time.Duration(i-30) * time.Minute)), Count: n,
			Positive: &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: 9, BucketCounts: []uint64{n}}}
		if i >= 15 { // one value of 2 adds the buckets below
			d.Count++
			d.Positive = &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: 0, BucketCounts: []uint64{1, 0, 0, 0, 0, 0, 0, 0, 0, n}}
		}
		ps = append(ps, d)
	}
	e.export("/v1/metrics", e.key(p, "observe"), metricsOf("a", &metricspb.Metric{Name: "eh", Data: &metricspb.Metric_ExponentialHistogram{
		ExponentialHistogram: &metricspb.ExponentialHistogram{AggregationTemporality: cumulative, DataPoints: ps}}}))
	seen := 0
	for _, pt := range get[MetricSeries](e, p, "/metrics/query?name=eh&agg=p50"+rangeQS(now.Add(-20*time.Hour), now)).Series[0].Points {
		if pt.Value != nil {
			if seen++; math.Abs(*pt.Value-768) > 1e-6 {
				t.Errorf("p50 %v at %v, want 768", *pt.Value, pt.T)
			}
		}
	}
	if seen == 0 {
		t.Error("no points")
	}
}

// More groups than one query reads: the ten with the most points come back complete. Exemplars
// follow the attribute filter.
func TestMetricManyGroups(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Truncate(time.Minute)
	bounds, counts := []float64{}, []uint64{}
	for b := range 19 {
		bounds, counts = append(bounds, float64(b+1)), append(counts, 1)
	}
	counts = append(counts, 1)
	for g := 0; g < 400; g += 100 {
		var ps []*metricspb.HistogramDataPoint
		for k := g; k < g+100; k++ {
			for i := range 30 {
				for range 1 + min(1, k/390) { // the last ten routes report twice as many points
					ps = append(ps, &metricspb.HistogramDataPoint{TimeUnixNano: ns(now.Add(time.Duration(i-30) * time.Minute)), Count: 20, BucketCounts: counts, ExplicitBounds: bounds,
						Attributes: []*commonpb.KeyValue{str("route", fmt.Sprintf("/r%03d", k))}, Exemplars: []*metricspb.Exemplar{{TimeUnixNano: ns(now), TraceId: randID(16),
							FilteredAttributes: []*commonpb.KeyValue{str("of", fmt.Sprintf("/r%03d", k))}}}})
				}
			}
		}
		e.export("/v1/metrics", key, metricsOf("a", &metricspb.Metric{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{AggregationTemporality: delta, DataPoints: ps}}}))
	}
	r := rangeQS(now.Add(-30*time.Minute), now)
	s := get[MetricSeries](e, p, "/metrics/query?name=h&agg=p95&groupBy=route"+r)
	if len(s.Series) != 10 {
		t.Fatalf("%d series", len(s.Series))
	}
	for i, x := range s.Series {
		if want := fmt.Sprintf("/r%d", 390+i); *x.Group != want {
			t.Errorf("group %s, want %s", *x.Group, want)
		}
		n := 0
		for _, pt := range x.Points {
			if pt.Value != nil {
				if n++; *pt.Value != 19 {
					t.Errorf("%s: p95 %v", *x.Group, *pt.Value)
				}
			}
		}
		if n != 30 {
			t.Errorf("%s: %d of 30 points", *x.Group, n)
		}
	}
	// A rule cannot leave groups out silently: too many are an error, not a wrong value.
	rule := AlertRule{ID: p.id, ProjectID: p.id, Signal: "metrics", Metric: "h", Agg: "p95", GroupBy: "route", WindowMinutes: 60}
	if vals, total, err := e.mod.evaluateGroups(context.Background(), rule, now, false); err != nil || total != 400 || *vals["/r007"] != 19 {
		t.Errorf("rule: %d groups, %v", total, err)
	}
	ex := get[MetricSeries](e, p, "/metrics/query?name=h&agg=p95&attr="+url.QueryEscape("route=/r007")+r).Exemplars
	if len(ex) == 0 {
		t.Error("no exemplars")
	}
	for _, x := range ex {
		if !strings.Contains(string(x.Attributes), "/r007") {
			t.Errorf("exemplar of another route: %s", x.Attributes)
		}
	}
}

// ruleEnv is a project with one logs rule that fires on any log of the last five minutes.
func ruleEnv(t *testing.T) (e *env, n *notes, p proj, rule AlertRule, save func(id string, in map[string]any) AlertRule) {
	t.Helper()
	e, n = newEnv(t), &notes{}
	e.mod.deps.Notify = n
	if _, err := e.pool.Exec(context.Background(), `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	p = e.project()
	path := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	save = func(id string, in map[string]any) AlertRule {
		t.Helper()
		body := map[string]any{"name": "R", "enabled": true, "signal": "logs", "op": ">=", "threshold": 1, "windowMinutes": 5, "channels": []string{"c1"}}
		for k, v := range in {
			body[k] = v
		}
		b, _ := json.Marshal(body)
		method, to := "POST", path
		if id != "" {
			method, to = "PUT", path+"/"+id
		}
		code, _, out := e.do(method, to, map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b)
		var r struct{ Rule AlertRule }
		if err := json.Unmarshal(out, &r); code >= 300 || err != nil {
			t.Fatalf("save rule: %d %s", code, out)
		}
		got, err := e.mod.loadAlert(context.Background(), p.id, r.Rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	return e, n, p, save("", nil), save
}

func (n *notes) events() string {
	var out []string
	for _, x := range n.take() {
		out = append(out, x.Event)
	}
	return strings.Join(out, ",")
}

// A failed evaluation of a firing rule neither notifies again nor loses the resolve.
func TestAlertFailedEvaluation(t *testing.T) {
	e, n, p, rule, _ := ruleEnv(t)
	ctx, now := context.Background(), time.Now()
	load := func() AlertRule {
		r, err := e.mod.loadAlert(ctx, p.id, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	step := func(what string, r AlertRule, at time.Time, state, events string) {
		t.Helper()
		e.mod.evaluateRule(ctx, r, at)
		if got, ev := load(), n.events(); got.State != state || ev != events {
			t.Errorf("%s: state %s events %q, want %s %q", what, got.State, ev, state, events)
		}
	}
	fail := func() AlertRule { r := load(); r.Filters = "q=%00"; return r }
	step("a rule that is ok", fail(), now, "error", "")
	e.export("/v1/logs", e.key(p, "observe"), logsOf("a", "prod", logRecord(now.Add(-time.Minute), 17, "boom", nil)))
	step("fires", load(), now, "firing", "alert.firing")
	step("fails", fail(), now.Add(time.Minute), "firing", "")
	if load().LastError == "" {
		t.Error("the error is not shown")
	}
	step("still holds", load(), now.Add(2*time.Minute), "firing", "")
	step("fails again", fail(), now.Add(3*time.Minute), "firing", "")
	step("gone", load(), now.Add(20*time.Minute), "ok", "alert.resolved")
}

// A rule edited or disabled while it is evaluated keeps what the edit made of it, and an edit
// resolves what an evaluation fired after the edit loaded the rule.
func TestAlertChangedWhileEvaluated(t *testing.T) {
	for _, groupBy := range []string{"", "service.name"} {
		e, n, p, _, save := ruleEnv(t)
		ctx, now := context.Background(), time.Now()
		e.export("/v1/logs", e.key(p, "observe"), logsOf("a", "prod", logRecord(now.Add(-time.Minute), 17, "boom", nil)))
		claimed := save("", map[string]any{"groupBy": groupBy})
		save(claimed.ID, map[string]any{"groupBy": groupBy, "enabled": false})
		e.mod.evaluateRule(ctx, claimed, now)
		bad := claimed
		bad.Filters = "q=%00"
		e.mod.evaluateRule(ctx, bad, now)
		if r, _ := e.mod.loadAlert(ctx, p.id, claimed.ID); r.State != "ok" || r.LastError != "" || n.events() != "" {
			t.Errorf("group by %q: disabled rule %s %q", groupBy, r.State, r.LastError)
		}
		loaded := save(claimed.ID, map[string]any{"groupBy": groupBy})
		e.mod.evaluateRule(ctx, loaded, now)
		if ev := n.events(); ev != "alert.firing" {
			t.Fatalf("group by %q: %q", groupBy, ev)
		}
		var cleared []clearedGroup
		if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) (err error) {
			cleared, err = e.mod.resolveStates(ctx, tx, loaded, now) // loaded: state ok
			return err
		}); err != nil || len(cleared) != 1 {
			t.Errorf("group by %q: cleared %v %v", groupBy, cleared, err)
		}
	}
}

// Slow rules do not hold up the others, and a rule that waited evaluates the window up to its turn.
func TestAlertWorkers(t *testing.T) {
	e, n, p, rule, save := ruleEnv(t)
	ctx := context.Background()
	key := e.key(p, "observe")
	e.export("/v1/logs", key, logsOf("a", "prod", logRecord(time.Now().Add(-time.Minute), 17, "boom", nil)))
	e.export("/v1/metrics", key, metricsOf("a", &metricspb.Metric{Name: "m", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
		{TimeUnixNano: ns(time.Now()), Value: &metricspb.NumberDataPoint_AsInt{AsInt: 5}}}}}}))
	metric := map[string]any{"signal": "metrics", "metric": "m", "agg": "max"}
	for range alertWorkers - 1 {
		save("", metric)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET last_eval_at = now() - interval '1 hour' WHERE id = $1`, rule.ID); err != nil {
		t.Fatal(err) // after the metric rules, which were never evaluated
	}
	tx, err := e.pool.Begin(ctx) // the metric rules wait for this lock
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `LOCK TABLE observe.metric_points IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.mod.evaluateDue(ctx, time.Now()) }()
	fired := ""
	for deadline := time.Now().Add(5 * time.Second); fired == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		fired = n.events()
	}
	if fired != "alert.firing" {
		t.Errorf("behind slow rules: %q", fired)
	}
	_ = tx.Rollback(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := n.events(); got != strings.TrimSuffix(strings.Repeat("alert.firing,", alertWorkers-1), ",") {
		t.Errorf("metric rules: %q", got)
	}
}

// The group of a metric rule is cut like the ones of log and span rules: it is an indexed key.
func TestMetricAlertLongGroup(t *testing.T) {
	e, n, p, _, save := ruleEnv(t)
	long := ""
	for len(long) < 3500 {
		long += uniq()
	}
	now := time.Now()
	e.export("/v1/metrics", e.key(p, "observe"), metricsOf("a", &metricspb.Metric{Name: "m", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
		{TimeUnixNano: ns(now.Add(-time.Minute)), Value: &metricspb.NumberDataPoint_AsInt{AsInt: 5}, Attributes: []*commonpb.KeyValue{str("k", long)}}}}}}))
	e.mod.evaluateRule(context.Background(), save("", map[string]any{"signal": "metrics", "metric": "m", "agg": "max", "groupBy": "k"}), now)
	if got := n.take(); len(got) != 1 || got[0].Data["group"] != long[:200] {
		t.Errorf("notifications %+v", got)
	}
}

// The Traces page's field list samples the spans of the newest traces; a sample that stays short
// (a rare attribute) covers the whole range.
func TestSpanFieldsSample(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC()
	trace := func(at time.Time, children int, attrs ...*commonpb.KeyValue) []*tracepb.Span {
		id := randID(16)
		root := span(id, nil, "GET /", tracepb.Span_SPAN_KIND_SERVER, at, time.Second, false)
		out := []*tracepb.Span{root}
		for range children {
			out = append(out, span(id, root.SpanId, "query", tracepb.Span_SPAN_KIND_CLIENT, at, time.Millisecond, false, attrs...))
		}
		return out
	}
	var spans []*tracepb.Span
	for i := range 300 {
		spans = append(spans, trace(now.Add(-time.Duration(i+1)*time.Second), 9, str("db.system", "pg"))...)
	}
	e.export("/v1/traces", key, spansOfRes("api", "prod", append(spans, trace(now.Add(-50*time.Minute), 1, str("rare", "yes"))...)...))
	fields := func(qs string) (int64, map[string]int64) {
		l := get[FieldList](e, p, "/spans/fields"+qs)
		out := map[string]int64{}
		for _, f := range l.Fields {
			out[f.Key] = f.Count
		}
		return l.Sampled, out
	}
	if n, f := fields(""); n != fieldSample || f["service.name"] != fieldSample || f["db.system"] < 1700 || f["rare"] != 0 {
		t.Errorf("sample %d %v", n, f)
	}
	if n, f := fields("?attr=rare%3Dyes"); n != 1 || f["rare"] != 1 {
		t.Errorf("rare %d %v", n, f)
	}
	if n, f := fields("?service=nope"); n != 0 || len(f) != 0 {
		t.Errorf("empty %d %v", n, f)
	}
}
