package observe

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"math"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

var testNow = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func testWindow() window { return window{now: testNow, cutoff: day(testNow).AddDate(0, 0, -14)} }

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func testResource(service, env string) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", service), str("deployment.environment.name", env)}}
}

func ns(t time.Time) uint64 { return uint64(t.UnixNano()) }

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

const (
	tid = "5b8efff798038103d269b633813fc60c"
	sid = "eee19b7ec3c1b174"
)

// The OTLP JSON example from the spec (hex ids, int64 as strings, enum ints) decodes like protobuf.
const logsJSON = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}},
 {"key":"deployment.environment","value":{"stringValue":"prod"}}]},
 "scopeLogs":[{"scope":{"name":"my.library","version":"1.0.0"},"logRecords":[
  {"timeUnixNano":"1795348800000000000","observedTimeUnixNano":"1795348800000000001","severityNumber":17,"severityText":"ERROR",
   "traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","body":{"stringValue":"boom \u0000 here"},
   "attributes":[{"key":"http.status","value":{"intValue":"500"}},{"key":"ok","value":{"boolValue":false}},
    {"key":"big","value":{"intValue":"9007199254740993"}},
    {"key":"map","value":{"kvlistValue":{"values":[{"key":"a","value":{"doubleValue":1.5}}]}}},
    {"key":"arr","value":{"arrayValue":{"values":[{"stringValue":"x"},{"intValue":"2"}]}}}]},
  {"timeUnixNano":"1000","body":{"kvlistValue":{"values":[{"key":"msg","value":{"stringValue":"old"}}]}}}
 ]}]}]}`

func TestDecodeLogsJSON(t *testing.T) {
	b, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)([]byte(logsJSON), true, testWindow())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.rows) != 1 || b.rejected != 1 || b.reason != errTooOld {
		t.Fatalf("rows %d rejected %d %q", len(b.rows), b.rejected, b.reason)
	}
	r := b.rows[0]
	if ts := r[0].(time.Time); !ts.Equal(time.Unix(0, 1795348800000000000)) {
		t.Errorf("timestamp %v", ts)
	}
	if r[2].(int16) != 17 || r[3] != "ERROR" || r[4] != "boom  here" || r[5] != nil {
		t.Errorf("severity/body %v %v %q %v", r[2], r[3], r[4], r[5])
	}
	if hex.EncodeToString(r[6].([]byte)) != tid || hex.EncodeToString(r[7].([]byte)) != sid {
		t.Errorf("ids %x %x", r[6], r[7])
	}
	if r[8] != "api" || r[9] != "prod" || r[10] != "my.library" {
		t.Errorf("service/env/scope %v %v %v", r[8], r[9], r[10])
	}
	a := r[12].(map[string]any)
	if a["http.status"] != int64(500) || a["ok"] != false || a["big"] != int64(9007199254740993) ||
		a["map"].(map[string]any)["a"] != 1.5 || len(a["arr"].([]any)) != 2 {
		t.Errorf("attributes %#v", a)
	}
}

func TestDecodeLogsProtobuf(t *testing.T) {
	msg := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{}, // no service.name
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
			{ObservedTimeUnixNano: ns(testNow.Add(-time.Minute)), SeverityNumber: 9, TraceId: []byte{1, 2}, // bad id length
				Body:      &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{str("msg", "hi")}}}},
				EventName: "user.login"},
			{TimeUnixNano: ns(testNow.Add(48 * time.Hour)), Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.NaN()}}},
		}}},
	}}}
	body, _ := proto.Marshal(msg)
	b, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)(body, false, testWindow())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.rows) != 2 || b.rejected != 0 {
		t.Fatalf("rows %d rejected %d", len(b.rows), b.rejected)
	}
	r := b.rows[0]
	if !r[0].(time.Time).Equal(testNow.Add(-time.Minute)) { // no time: observed time
		t.Errorf("timestamp %v", r[0])
	}
	if r[4] != `{"msg":"hi"}` || r[5].(map[string]any)["msg"] != "hi" || r[6].([]byte) != nil || r[8] != unknownService {
		t.Errorf("row %#v", r)
	}
	if r[12].(map[string]any)["event.name"] != "user.login" {
		t.Errorf("event name %v", r[12])
	}
	if !b.rows[1][0].(time.Time).Equal(testNow) || b.rows[1][4] != "NaN" { // future clamped, NaN as text
		t.Errorf("row 2 %v %q", b.rows[1][0], b.rows[1][4])
	}
	if _, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)([]byte("\xff\xff\xff"), false, testWindow()); err == nil {
		t.Error("garbage decoded")
	}
	if _, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"traceId":"zz"}]}]}]}`), true, testWindow()); err == nil {
		t.Error("non-hex trace id decoded")
	}
}

func TestDecodeSpans(t *testing.T) {
	start := testNow.Add(-time.Second)
	msg := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: testResource("checkout", "staging"),
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "http"}, Spans: []*tracepb.Span{
			{TraceId: mustHex(tid), SpanId: mustHex(sid), Name: "GET /cart", Kind: tracepb.Span_SPAN_KIND_SERVER,
				StartTimeUnixNano: ns(start), EndTimeUnixNano: ns(start.Add(250 * time.Millisecond)),
				Status:     &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "bad"},
				Attributes: []*commonpb.KeyValue{str("http.route", "/cart")},
				Events:     []*tracepb.Span_Event{{TimeUnixNano: ns(start), Name: "exception", Attributes: []*commonpb.KeyValue{str("exception.message", "x")}}},
				Links:      []*tracepb.Span_Link{{TraceId: mustHex(tid), SpanId: mustHex(sid)}}},
			{TraceId: mustHex(tid), Name: "no span id"},
		}}},
	}}}
	body, _ := proto.Marshal(msg)
	b, err := decodeAs(func() *tracepb.TracesData { return &tracepb.TracesData{} }, spanRows)(body, false, testWindow())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.rows) != 1 || b.rejected != 1 {
		t.Fatalf("rows %d rejected %d", len(b.rows), b.rejected)
	}
	r := b.rows[0]
	if r[2].([]byte) != nil || r[3] != "GET /cart" || r[4].(int16) != 2 || r[7].(int64) != int64(250*time.Millisecond) || r[8].(int16) != 2 || r[9] != "bad" {
		t.Errorf("row %#v", r)
	}
	if r[10] != "checkout" || r[11] != "staging" || r[12] != "http" {
		t.Errorf("resource %v %v %v", r[10], r[11], r[12])
	}
	if ev := r[15].([]spanEvent); len(ev) != 1 || ev[0].Name != "exception" {
		t.Errorf("events %v", ev)
	}
	if l := r[16].([]spanLink); len(l) != 1 || l[0].TraceID != tid {
		t.Errorf("links %v", l)
	}

	// JSON: parentSpanId in hex, kind and status code as ints.
	js := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"` + tid + `","spanId":"` + sid + `","parentSpanId":"0102030405060708",
		"name":"child","kind":3,"startTimeUnixNano":"` + strconv.FormatUint(ns(start), 10) + `","endTimeUnixNano":"` + strconv.FormatUint(ns(start)+5e6, 10) + `","status":{"code":1}}]}]}]}`
	b, err = decodeAs(func() *tracepb.TracesData { return &tracepb.TracesData{} }, spanRows)([]byte(js), true, testWindow())
	if err != nil {
		t.Fatal(err)
	}
	if r := b.rows[0]; hex.EncodeToString(r[2].([]byte)) != "0102030405060708" || r[4].(int16) != 3 || r[7].(int64) != 5e6 || r[8].(int16) != 1 {
		t.Errorf("json span %#v", r)
	}
}

func TestDecodeMetrics(t *testing.T) {
	ts := ns(testNow.Add(-time.Minute))
	sum := 12.5
	msg := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "cpu", Unit: "1", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
				{TimeUnixNano: ts, Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 0.5}, Attributes: []*commonpb.KeyValue{str("core", "0")}},
				{TimeUnixNano: ts, Flags: noValue}, // staleness marker: skipped
			}}}},
			{Name: "requests", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true,
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
				DataPoints: []*metricspb.NumberDataPoint{{TimeUnixNano: ts, StartTimeUnixNano: ts - 1e9, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 7},
					Exemplars: []*metricspb.Exemplar{{TimeUnixNano: ts, Value: &metricspb.Exemplar_AsInt{AsInt: 1}, TraceId: mustHex("5b8efff798038103d269b633813fc60c"),
						SpanId: mustHex("eee19b7ec3c1b174"), FilteredAttributes: []*commonpb.KeyValue{str("route", "/x")}}}}}}}},
			{Name: "latency", Unit: "ms", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints: []*metricspb.HistogramDataPoint{{TimeUnixNano: ts, Count: 4, Sum: &sum,
					BucketCounts: []uint64{1, 2, 1}, ExplicitBounds: []float64{1, 10}}}}}},
			{Name: "sizes", Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
				DataPoints: []*metricspb.ExponentialHistogramDataPoint{{TimeUnixNano: ts, Count: 3, Scale: 0, ZeroCount: 1,
					Positive: &metricspb.ExponentialHistogramDataPoint_Buckets{Offset: 1, BucketCounts: []uint64{2}}}}}}},
			{Name: "quantiles", Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{{TimeUnixNano: ts, Count: 9, Sum: 90,
				QuantileValues: []*metricspb.SummaryDataPoint_ValueAtQuantile{{Quantile: 0.5, Value: 8}, {Quantile: 0.99, Value: 30}, {Quantile: 2, Value: 1}}}}}}},
			{Name: "empty"},
		}}},
	}}}
	body, _ := proto.Marshal(msg)
	b, err := decodeAs(func() *metricspb.MetricsData { return &metricspb.MetricsData{} }, metricRows)(body, false, testWindow())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.rows) != 5 || b.rejected != 0 {
		t.Fatalf("rows %d rejected %d %q", len(b.rows), b.rejected, b.reason)
	}
	if r := b.rows[0]; r[0] != "cpu" || r[6] != 0.5 || r[5].(map[string]any)["core"] != "0" {
		t.Errorf("gauge %#v", r)
	}
	if r := b.rows[1]; r[6] != 7.0 || r[4] == nil {
		t.Errorf("sum %#v", r)
	}
	if ex := b.rows[1][14].([]exemplar); len(ex) != 1 || ex[0].TraceID != "5b8efff798038103d269b633813fc60c" || ex[0].SpanID != "eee19b7ec3c1b174" ||
		ex[0].Value != 1.0 || ex[0].Attributes["route"] != "/x" {
		t.Errorf("exemplars %#v", b.rows[1][14])
	}
	if b.rows[0][14] != nil {
		t.Errorf("no exemplars must be NULL, got %#v", b.rows[0][14])
	}
	if r := b.rows[4]; r[7].(int64) != 9 || r[8] != 90.0 || len(r[13].(map[string]any)) != 2 || r[13].(map[string]any)["0.99"] != 30.0 {
		t.Errorf("summary %#v", r)
	}
	if mi := b.metrics["quantiles"]; mi.typ != "summary" || mi.temporality != "cumulative" {
		t.Errorf("summary catalog %+v", mi)
	}
	if r := b.rows[2]; r[7].(int64) != 4 || r[8] != 12.5 || len(r[11].([]int64)) != 3 || len(r[12].([]float64)) != 2 {
		t.Errorf("histogram %#v", r)
	}
	// scale 0: base 2, offset 1 -> bucket (2, 4]; zero count in the first bucket (-inf, 2].
	if r := b.rows[3]; !slices.Equal(r[11].([]int64), []int64{1, 2, 0}) || !equalF(r[12].([]float64), []float64{2, 4}) {
		t.Errorf("exponential %v %v", r[11], r[12])
	}
	if mi := b.metrics["requests"]; mi.typ != "sum" || mi.temporality != "cumulative" || !mi.monotonic || !mi.services["api"] {
		t.Errorf("catalog %+v", mi)
	}
	if mi := b.metrics["cpu"]; !mi.keys["core"] || mi.unit != "1" {
		t.Errorf("catalog %+v", mi)
	}
}

// Identity resource attributes (host, container, instance) reach every metric point and the
// catalog's attribute keys; a point attribute of the same name wins, other resource attributes stay out.
func TestMetricIdentity(t *testing.T) {
	res := testResource("api", "prod")
	res.Attributes = append(res.Attributes, str("host.name", "web-1"), str("service.instance.id", "i-1"), str("os.type", "linux"), str("postgresql.database.name", "shop"))
	gauge := func(attrs ...*commonpb.KeyValue) *metricspb.Metric {
		return &metricspb.Metric{Name: "m", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
			{TimeUnixNano: ns(testNow), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 1}, Attributes: attrs}}}}}
	}
	b := metricRows(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: res,
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{gauge(), gauge(str("host.name", "own"))}}}}}}, testWindow())
	a0, a1 := b.rows[0][5].(map[string]any), b.rows[1][5].(map[string]any)
	if a0["host.name"] != "web-1" || a0["service.instance.id"] != "i-1" || a0["os.type"] != nil || a0["postgresql.database.name"] != "shop" || a1["host.name"] != "own" {
		t.Errorf("attributes %v %v", a0, a1)
	}
	if k := b.metrics["m"].keys; !k["host.name"] || !k["service.instance.id"] || k["os.type"] {
		t.Errorf("catalog keys %v", k)
	}
}

func equalF(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return false
		}
	}
	return true
}

func TestMergeBuckets(t *testing.T) {
	// Traefik's Prometheus layout and a finer OTLP one, ten observations each in the first bucket.
	prom := &bucketSet{bounds: []float64{0.1, 0.3, 1.2, 5}, counts: []float64{10, 0, 0, 0, 0}}
	otlp := &bucketSet{bounds: []float64{0.005, 0.05}, counts: []float64{10}} // counts may stop early
	if c, b := mergeBuckets([]*bucketSet{otlp}); !equalF(c, otlp.counts) || !equalF(b, otlp.bounds) {
		t.Errorf("one layout changed: %v %v", c, b)
	}
	c, b := mergeBuckets([]*bucketSet{prom, otlp})
	if !equalF(b, []float64{0.005, 0.05, 0.1, 0.3, 1.2, 5}) || !equalF(c, []float64{10.5, 4.5, 5, 0, 0, 0, 0}) {
		t.Fatalf("merged %v %v", c, b)
	}
	// p95 (rank 19) lies in (0.05, 0.1], where only the coarse layout's spread-out counts are.
	if p, _ := percentile(c, b, 0.95); math.Abs(p-0.09) > 1e-9 {
		t.Errorf("p95 %v", p)
	}
	if p, _ := percentile(c, b, 0.5); math.Abs(p-0.005*10/10.5) > 1e-9 {
		t.Errorf("p50 %v", p)
	}

	// Senders control layouts: unsorted bounds are skipped, and past maxLayouts only the layouts
	// with the most observations are merged (here the four with 100 each, not the one with 1).
	sets := []*bucketSet{{bounds: []float64{9, 1}, counts: []float64{1000}}, {bounds: []float64{50}, counts: []float64{1}}}
	for k := range maxLayouts {
		sets = append(sets, &bucketSet{bounds: []float64{float64(k + 1)}, counts: []float64{100}})
	}
	c, b = mergeBuckets(sets)
	if !equalF(b, []float64{1, 2, 3, 4}) {
		t.Fatalf("merged bounds %v", b)
	}
	total := 0.0
	for _, v := range c {
		total += v
	}
	if total != 400 {
		t.Errorf("merged total %v, want 400", total)
	}
}

func TestPercentile(t *testing.T) {
	bounds := []float64{10, 20, 40}
	cases := []struct {
		counts  []float64
		p, want float64
	}{
		{[]float64{10, 0, 0, 0}, 0.5, 5},     // inside the first bucket, from 0
		{[]float64{0, 10, 0, 0}, 0.5, 15},    // (10, 20]
		{[]float64{5, 5, 0, 0}, 0.95, 19},    // rank 9.5: 4.5 into the second bucket
		{[]float64{0, 0, 0, 3}, 0.99, 40},    // above the top bound: the top bound
		{[]float64{25, 25, 25, 25}, 0.5, 20}, // rank 50 ends the second bucket
	}
	for _, c := range cases {
		if got, ok := percentile(c.counts, bounds, c.p); !ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("percentile(%v, %v) = %v, want %v", c.counts, c.p, got, c.want)
		}
	}
	if _, ok := percentile([]float64{0, 0}, []float64{1}, 0.5); ok {
		t.Error("empty histogram has a percentile")
	}
}

func TestReadBody(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("hello"))
	_ = zw.Close()
	r := httptest.NewRequest("POST", "/", bytes.NewReader(gz.Bytes()))
	r.Header.Set("Content-Encoding", "gzip")
	if b, err := readBody(r, maxBody, nil); err != nil || string(b) != "hello" {
		t.Errorf("gzip: %q %v", b, err)
	}
	r = httptest.NewRequest("POST", "/", strings.NewReader("nope"))
	r.Header.Set("Content-Encoding", "gzip")
	if _, err := readBody(r, maxBody, nil); err != errBadGzip {
		t.Errorf("bad gzip: %v", err)
	}
	r = httptest.NewRequest("POST", "/", strings.NewReader("x"))
	r.Header.Set("Content-Encoding", "br")
	if _, err := readBody(r, maxBody, nil); err != errBadEncoding {
		t.Errorf("br: %v", err)
	}
	gz.Reset()
	zw = gzip.NewWriter(&gz)
	_, _ = zw.Write(make([]byte, maxBody+1)) // a zip bomb stops at the decompressed limit
	_ = zw.Close()
	r = httptest.NewRequest("POST", "/", bytes.NewReader(gz.Bytes()))
	r.Header.Set("Content-Encoding", "gzip")
	if _, err := readBody(r, maxBody, nil); err != errTooLarge {
		t.Errorf("bomb: %v", err)
	}
	// Charged, it is still too large (413, dropped by senders), not over the project's memory
	// budget (429, retried forever): the largest allowed body fills that budget exactly.
	mem := New(kernel.Deps{}).charge(context.Background(), "p", protoFactor)
	defer mem.release()
	r = httptest.NewRequest("POST", "/", bytes.NewReader(gz.Bytes()))
	r.Header.Set("Content-Encoding", "gzip")
	if _, err := readBody(r, maxBody, mem); err != errTooLarge {
		t.Errorf("charged bomb: %v", err)
	}
}

func TestExportResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	_ = exportResponse(rec, wireProto, "rejectedSpans", 3, "why")
	// ExportTraceServiceResponse{partial_success{rejected_spans: 3, error_message: "why"}}
	var ps []byte
	ps = protowire.AppendTag(ps, 1, protowire.VarintType)
	ps = protowire.AppendVarint(ps, 3)
	ps = protowire.AppendTag(ps, 2, protowire.BytesType)
	ps = protowire.AppendString(ps, "why")
	want := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), ps)
	if !bytes.Equal(rec.Body.Bytes(), want) || rec.Code != 200 {
		t.Errorf("protobuf %d %x", rec.Code, rec.Body.Bytes())
	}
	rec = httptest.NewRecorder()
	_ = exportResponse(rec, wireJSON, "rejectedSpans", 3, "why")
	if rec.Body.String() != `{"partialSuccess":{"errorMessage":"why","rejectedSpans":"3"}}`+"\n" {
		t.Errorf("json %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	_ = exportResponse(rec, wireProto, "rejectedSpans", 0, "")
	if rec.Body.Len() != 0 {
		t.Errorf("full success %x", rec.Body.Bytes())
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(10) // burst 100
	if ok, _ := l.allow("p", 100, testNow); !ok {
		t.Fatal("burst refused")
	}
	if ok, wait := l.allow("p", 20, testNow); ok || wait != 2*time.Second {
		t.Fatalf("over burst: %v %v", ok, wait)
	}
	if ok, _ := l.allow("other", 50, testNow); !ok {
		t.Fatal("projects share a bucket")
	}
	if ok, _ := l.allow("p", 20, testNow.Add(2*time.Second)); !ok {
		t.Fatal("refill")
	}
	if ok, _ := l.allow("q", 1000, testNow); !ok { // larger than the burst: admitted on a full bucket
		t.Fatal("huge request starves")
	}
}

func TestStepFor(t *testing.T) {
	for d, want := range map[time.Duration]time.Duration{
		5 * time.Minute: 10 * time.Second, time.Hour: time.Minute, 24 * time.Hour: 30 * time.Minute, 7 * 24 * time.Hour: 3 * time.Hour, 31 * 24 * time.Hour: 24 * time.Hour,
	} {
		if got := stepFor(d); got != want {
			t.Errorf("stepFor(%v) = %v, want %v", d, got, want)
		}
	}
}

// TestAmplification checks the memory factors charged per body byte: reading plus decoding a
// realistic log export allocates at most protoFactor (protobuf) or jsonFactor (JSON) times its size.
func TestAmplification(t *testing.T) {
	var recs []*logspb.LogRecord
	for i := range 5000 {
		recs = append(recs, &logspb.LogRecord{TimeUnixNano: ns(testNow), SeverityNumber: 9, SeverityText: "INFO",
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "GET /api/products/" + strconv.Itoa(i) + " 200 in 12ms"}},
			Attributes: []*commonpb.KeyValue{str("http.route", "/api/products/:id"), str("http.method", "GET"), str("user.id", "u-"+strconv.Itoa(i)),
				{Key: "http.status_code", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}}}})
	}
	res := testResource("api", "prod")
	for _, k := range []string{"host.name", "os.type", "process.runtime.name", "service.version", "service.instance.id"} {
		res.Attributes = append(res.Attributes, str(k, "value-of-"+k))
	}
	msg := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: res, ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}}}}}
	pb, _ := proto.Marshal(msg)
	js, _ := protojson.Marshal(msg)
	for _, c := range []struct {
		name   string
		body   []byte
		json   bool
		factor float64
	}{{"protobuf", pb, false, protoFactor}, {"json", js, true, jsonFactor}} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		r := httptest.NewRequest("POST", "/", bytes.NewReader(c.body))
		body, err := readBody(r, maxBody, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows)(body, c.json, testWindow())
		if err != nil || len(b.rows) != 5000 {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		got := float64(after.TotalAlloc-before.TotalAlloc) / float64(len(c.body))
		t.Logf("%s: %d bytes, allocated %.1fx", c.name, len(c.body), got)
		if got > c.factor {
			t.Errorf("%s allocates %.1fx its size, charged %.0fx", c.name, got, c.factor)
		}
	}
}

func TestLogBodyTypes(t *testing.T) {
	av := func(v any) *commonpb.AnyValue {
		switch x := v.(type) {
		case string:
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
		case int64:
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
		case bool:
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
		case float64:
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
		case []byte:
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: x}}
		}
		return &commonpb.AnyValue{}
	}
	arr := &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{av("a"), av(int64(1)),
		{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{{Key: "k", Value: av([]byte{1})}}}}}}}}}
	long := strings.Repeat("x", maxBodyLen+10)
	cases := []struct {
		in       *commonpb.AnyValue
		body     string
		json     bool
		wantSize int
	}{
		{nil, "", false, 0},
		{&commonpb.AnyValue{}, "", false, 0},
		{av("hello\x00 world"), "hello world", false, 0},
		{av(long), "", false, maxBodyLen}, // strings keep up to maxBodyLen, more than attribute values
		{av(int64(42)), "42", false, 0},
		{av(true), "true", false, 0},
		{av(1.5), "1.5", false, 0},
		{av(math.Inf(1)), "Infinity", false, 0},
		{av([]byte("hi")), "aGk=", false, 0},
		{av(bytes.Repeat([]byte{0xff}, maxBodyLen)), "", false, maxBodyLen},
		{arr, `["a",1,{"k":"AQ=="}]`, true, 0},
	}
	for i, c := range cases {
		body, j := logBody(c.in)
		if c.wantSize > 0 {
			if len(body) != c.wantSize {
				t.Errorf("%d: size %d, want %d", i, len(body), c.wantSize)
			}
			continue
		}
		if body != c.body || (j != nil) != c.json {
			t.Errorf("%d: %q %v", i, body, j)
		}
	}
	for text, want := range map[string]int16{"WARNING": 13, "err": 17, "Critical": 21, "info": 9, "whatever": 0} {
		if got := severityFromText(text); got != want {
			t.Errorf("severity %q = %d, want %d", text, got, want)
		}
	}
}
