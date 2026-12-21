// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"encoding/base64"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// OTLP payloads to table rows (column order as in the COPY column lists in store.go).
// Bounds per item: strings are cut, attribute maps and span events/links are capped, so one
// record can never blow up a row.

const (
	maxBodyLen     = 32 << 10
	maxValueLen    = 4 << 10
	maxAttrs       = 128
	maxEvents      = 128
	maxDepth       = 8
	futureSkew     = 24 * time.Hour // SDK clocks further ahead are replaced by the receive time
	unknownService = "unknown_service"
)

// batch is the decoded content of one export request.
type batch struct {
	rows     [][]any
	rejected int64
	reason   string // first rejection reason, for partial_success.error_message
	metrics  map[string]*metricInfo
}

func (b *batch) reject(n int64, reason string) {
	b.rejected += n
	if b.reason == "" {
		b.reason = reason
	}
}

// clean makes s storable: valid UTF-8, no NUL (Postgres text and jsonb reject it), at most n bytes.
func clean(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if len(s) > n {
		s = s[:n]
		for !utf8.ValidString(s) { // do not cut a rune in half
			s = s[:len(s)-1]
		}
	}
	return s
}

// value converts an AnyValue to its JSON form.
func value(v *commonpb.AnyValue, depth int) any {
	if v == nil || depth > maxDepth {
		return nil
	}
	switch x := v.Value.(type) {
	case *commonpb.AnyValue_StringValue:
		return clean(x.StringValue, maxValueLen)
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		if math.IsNaN(x.DoubleValue) || math.IsInf(x.DoubleValue, 0) {
			return clean(formatFloat(x.DoubleValue), 16) // JSON has no NaN/Inf
		}
		return x.DoubleValue
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(x.BytesValue[:min(len(x.BytesValue), maxValueLen)])
	case *commonpb.AnyValue_ArrayValue:
		vals := x.ArrayValue.GetValues()
		out := make([]any, 0, min(len(vals), maxAttrs))
		for _, e := range vals[:min(len(vals), maxAttrs)] {
			out = append(out, value(e, depth+1))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		return attrs(x.KvlistValue.GetValues(), depth+1)
	}
	return nil
}

func formatFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	}
	return "-Infinity"
}

// attrs converts a KeyValue list to a JSON object (at most maxAttrs keys).
func attrs(kvs []*commonpb.KeyValue, depth int) map[string]any {
	out := make(map[string]any, min(len(kvs), maxAttrs))
	for _, kv := range kvs {
		if len(out) >= maxAttrs {
			break
		}
		out[clean(kv.GetKey(), 256)] = value(kv.GetValue(), depth)
	}
	return out
}

// res is the per-resource part every row of that resource shares.
type res struct {
	attrs       map[string]any
	service     string
	environment string
}

func resource(r *resourcepb.Resource) res {
	a := attrs(r.GetAttributes(), 0)
	out := res{attrs: a, service: unknownService}
	if s, ok := a["service.name"].(string); ok && s != "" {
		out.service = clean(s, 256) // indexed: Postgres refuses index rows over 2.7 kB
	}
	for _, k := range []string{"deployment.environment.name", "deployment.environment"} {
		if s, ok := a[k].(string); ok && s != "" {
			out.environment = s
			break
		}
	}
	return out
}

// window decides which timestamps are stored: older than cutoff (no partition, past retention)
// is rejected; later than now+futureSkew is replaced by now.
type window struct {
	now, cutoff time.Time
}

// at converts ns to a time, using fallback for 0. ok is false when it is too old to store.
func (w window) at(ns uint64, fallback time.Time) (time.Time, bool) {
	if ns == 0 {
		return fallback, !fallback.Before(w.cutoff)
	}
	if ns > math.MaxInt64 {
		return w.now, true
	}
	t := time.Unix(0, int64(ns)).UTC()
	if t.After(w.now.Add(futureSkew)) {
		return w.now, true
	}
	return t, !t.Before(w.cutoff)
}

// id returns b if it is a valid (n bytes, not all zero) trace or span id, else nil.
func id(b []byte, n int) []byte {
	if len(b) != n {
		return nil
	}
	for _, c := range b {
		if c != 0 {
			return b
		}
	}
	return nil
}

const errTooOld = "timestamp is older than the retention period"

func scopeName(s *commonpb.InstrumentationScope) string { return clean(s.GetName(), 256) }

// logRows: id is generated, so the columns are logColumns.
func logRows(d *logspb.LogsData, w window) *batch {
	b := &batch{}
	for _, rl := range d.GetResourceLogs() {
		r := resource(rl.GetResource())
		for _, sl := range rl.GetScopeLogs() {
			scope := scopeName(sl.GetScope())
			for _, lr := range sl.GetLogRecords() {
				observed, _ := w.at(lr.GetObservedTimeUnixNano(), w.now)
				ts, ok := w.at(lr.GetTimeUnixNano(), observed)
				if !ok {
					b.reject(1, errTooOld)
					continue
				}
				body, bodyJSON := logBody(lr.GetBody())
				a := attrs(lr.GetAttributes(), 0)
				if n := lr.GetEventName(); n != "" {
					a["event.name"] = clean(n, maxValueLen)
				}
				sev := int16(lr.GetSeverityNumber())
				if sev < 0 || sev > 24 {
					sev = 0
				}
				if sev == 0 {
					sev = severityFromText(lr.GetSeverityText())
				}
				b.rows = append(b.rows, []any{
					ts, observed, sev, clean(lr.GetSeverityText(), 32), body, bodyJSON,
					id(lr.GetTraceId(), 16), id(lr.GetSpanId(), 8),
					r.service, r.environment, scope, r.attrs, a,
				})
			}
		}
	}
	return b
}

// logBody converts any AnyValue body: strings as they are (up to maxBodyLen), maps and arrays as
// JSON text plus bodyJSON, bytes as base64, scalars as their JSON text.
func logBody(v *commonpb.AnyValue) (string, any) {
	switch x := v.GetValue().(type) {
	case nil:
		return "", nil
	case *commonpb.AnyValue_StringValue:
		return clean(x.StringValue, maxBodyLen), nil
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(x.BytesValue[:min(len(x.BytesValue), maxBodyLen/4*3)]), nil
	}
	switch j := value(v, 0).(type) {
	case nil:
		return "", nil
	case string:
		return j, nil // NaN/Inf doubles
	case map[string]any, []any:
		return clean(jsonText(j), maxBodyLen), j
	default:
		return clean(jsonText(j), maxBodyLen), nil
	}
}

// severityFromText maps a severity text without a number (common from log shippers) to the
// OTLP SeverityNumber of its range; unknown texts stay 0 (unset).
func severityFromText(s string) int16 {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace", "verbose":
		return 1
	case "debug", "dbg":
		return 5
	case "info", "information", "informational", "notice", "log":
		return 9
	case "warn", "warning":
		return 13
	case "error", "err", "severe":
		return 17
	case "fatal", "critical", "crit", "alert", "emerg", "emergency", "panic":
		return 21
	}
	return 0
}

type spanEvent struct {
	Time       time.Time      `json:"time"`
	Name       string         `json:"name"`
	Attributes map[string]any `json:"attributes"`
}

type spanLink struct {
	TraceID    string         `json:"traceId"`
	SpanID     string         `json:"spanId"`
	Attributes map[string]any `json:"attributes"`
}

func spanRows(d *tracepb.TracesData, w window) *batch {
	b := &batch{}
	for _, rs := range d.GetResourceSpans() {
		r := resource(rs.GetResource())
		for _, ss := range rs.GetScopeSpans() {
			scope := scopeName(ss.GetScope())
			for _, s := range ss.GetSpans() {
				traceID, spanID := id(s.GetTraceId(), 16), id(s.GetSpanId(), 8)
				if traceID == nil || spanID == nil {
					b.reject(1, "span without a valid trace_id or span_id")
					continue
				}
				start, ok := w.at(s.GetStartTimeUnixNano(), w.now)
				if !ok {
					b.reject(1, errTooOld)
					continue
				}
				dur := int64(0)
				if e, st := s.GetEndTimeUnixNano(), s.GetStartTimeUnixNano(); e > st && st != 0 {
					dur = int64(min(e-st, math.MaxInt64))
				}
				events := make([]spanEvent, 0, min(len(s.GetEvents()), maxEvents))
				for _, e := range s.GetEvents()[:min(len(s.GetEvents()), maxEvents)] {
					et, _ := w.at(e.GetTimeUnixNano(), start)
					events = append(events, spanEvent{Time: et, Name: clean(e.GetName(), 256), Attributes: attrs(e.GetAttributes(), 0)})
				}
				links := make([]spanLink, 0, min(len(s.GetLinks()), maxEvents))
				for _, l := range s.GetLinks()[:min(len(s.GetLinks()), maxEvents)] {
					links = append(links, spanLink{TraceID: hex.EncodeToString(l.GetTraceId()), SpanID: hex.EncodeToString(l.GetSpanId()), Attributes: attrs(l.GetAttributes(), 0)})
				}
				kind := int16(s.GetKind())
				if kind < 0 || kind > 5 {
					kind = 0
				}
				status := int16(s.GetStatus().GetCode())
				if status < 0 || status > 2 {
					status = 0
				}
				b.rows = append(b.rows, []any{
					traceID, spanID, id(s.GetParentSpanId(), 8), clean(s.GetName(), 1024), kind,
					start, start.Add(time.Duration(dur)), dur, status, clean(s.GetStatus().GetMessage(), maxValueLen),
					r.service, r.environment, scope, r.attrs, attrs(s.GetAttributes(), 0), events, links,
				})
			}
		}
	}
	return b
}

// metricInfo is a catalog entry collected from one request.
type metricInfo struct {
	typ, unit, description, temporality string
	monotonic                           bool
	services, keys                      map[string]bool
	lastSeen                            time.Time
}

// cumulative is the points' column of that name: nil for gauges.
func (i *metricInfo) cumulative() any {
	if i.typ == "gauge" {
		return nil
	}
	return i.temporality == "cumulative"
}

func temporality(t metricspb.AggregationTemporality) string {
	switch t {
	case metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA:
		return "delta"
	case metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE:
		return "cumulative"
	}
	return ""
}

func finite(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

func optFinite(f *float64) any {
	if f == nil {
		return nil
	}
	return finite(*f)
}

// identityKeys are the resource attributes copied into every metric point's attributes (a point
// attribute of the same name wins): they name the host, container or process a series comes from,
// so dashboards can list and filter instances, and two replicas of a service are separate series
// (their cumulative counters would otherwise interleave). The Collector's postgresql receiver
// names its database, schema, table and index only as resource attributes. Metric rows keep no
// resource column.
var identityKeys = []string{"host.name", "container.name", "k8s.namespace.name", "k8s.pod.name", "k8s.node.name", "service.instance.id",
	"postgresql.database.name", "postgresql.schema.name", "postgresql.table.name", "postgresql.index.name"}

// noValue is the OTLP data point flag "no recorded value" (a staleness marker).
const noValue = uint32(metricspb.DataPointFlags_DATA_POINT_FLAGS_NO_RECORDED_VALUE_MASK)

func metricRows(d *metricspb.MetricsData, w window) *batch {
	b := &batch{metrics: map[string]*metricInfo{}}
	for _, rm := range d.GetResourceMetrics() {
		r := resource(rm.GetResource())
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				name := clean(m.GetName(), 256)
				if name == "" {
					b.reject(int64(points(m)), "metric without a name")
					continue
				}
				info := &metricInfo{unit: clean(m.GetUnit(), 64), description: clean(m.GetDescription(), 1024)}
				// row appends one data point; v is a gauge/sum value or nil, h the histogram columns
				// (count, sum, min, max, bucket_counts, explicit_bounds, quantiles).
				row := func(attributes []*commonpb.KeyValue, startNs, timeNs uint64, flags uint32, v any, h [7]any, ex []*metricspb.Exemplar) {
					if flags&noValue != 0 {
						return
					}
					t, ok := w.at(timeNs, w.now)
					if !ok {
						b.reject(1, errTooOld)
						return
					}
					var start any
					if startNs != 0 {
						start, _ = w.at(startNs, t)
					}
					a := attrs(attributes, 0)
					for _, k := range identityKeys {
						if v, ok := r.attrs[k]; ok && a[k] == nil && len(a) < maxAttrs {
							a[k] = v
						}
					}
					if info.keys == nil {
						info.keys = map[string]bool{}
					}
					for k := range a {
						info.keys[k] = true
					}
					info.lastSeen = maxTime(info.lastSeen, t)
					b.rows = append(b.rows, []any{name, r.service, r.environment, t, start, a, v, h[0], h[1], h[2], h[3], h[4], h[5], h[6], exemplars(ex, w, t), info.cumulative()})
				}
				switch {
				case m.GetGauge() != nil:
					info.typ = "gauge"
					for _, p := range m.GetGauge().GetDataPoints() {
						row(p.GetAttributes(), p.GetStartTimeUnixNano(), p.GetTimeUnixNano(), p.GetFlags(), number(p), [7]any{}, p.GetExemplars())
					}
				case m.GetSum() != nil:
					s := m.GetSum()
					info.typ, info.temporality, info.monotonic = "sum", temporality(s.GetAggregationTemporality()), s.GetIsMonotonic()
					for _, p := range s.GetDataPoints() {
						row(p.GetAttributes(), p.GetStartTimeUnixNano(), p.GetTimeUnixNano(), p.GetFlags(), number(p), [7]any{}, p.GetExemplars())
					}
				case m.GetHistogram() != nil:
					h := m.GetHistogram()
					info.typ, info.temporality = "histogram", temporality(h.GetAggregationTemporality())
					for _, p := range h.GetDataPoints() {
						row(p.GetAttributes(), p.GetStartTimeUnixNano(), p.GetTimeUnixNano(), p.GetFlags(), nil, [7]any{
							clampCount(p.GetCount()), optFinite(p.Sum), optFinite(p.Min), optFinite(p.Max),
							counts(p.GetBucketCounts()), bounds(p.GetExplicitBounds()), nil,
						}, p.GetExemplars())
					}
				case m.GetExponentialHistogram() != nil:
					h := m.GetExponentialHistogram()
					info.typ, info.temporality = "exponential_histogram", temporality(h.GetAggregationTemporality())
					for _, p := range h.GetDataPoints() {
						c, bd := expBuckets(p)
						row(p.GetAttributes(), p.GetStartTimeUnixNano(), p.GetTimeUnixNano(), p.GetFlags(), nil, [7]any{
							clampCount(p.GetCount()), optFinite(p.Sum), optFinite(p.Min), optFinite(p.Max), c, bd, nil,
						}, p.GetExemplars())
					}
				case m.GetSummary() != nil:
					// Summaries are cumulative (count and sum since start) with point-in-time quantiles.
					info.typ, info.temporality = "summary", "cumulative"
					for _, p := range m.GetSummary().GetDataPoints() {
						qs := map[string]any{}
						for _, qv := range p.GetQuantileValues()[:min(len(p.GetQuantileValues()), 32)] {
							if f := finite(qv.GetValue()); f != nil && qv.GetQuantile() >= 0 && qv.GetQuantile() <= 1 {
								qs[strconv.FormatFloat(qv.GetQuantile(), 'g', -1, 64)] = f
							}
						}
						row(p.GetAttributes(), p.GetStartTimeUnixNano(), p.GetTimeUnixNano(), p.GetFlags(), nil, [7]any{
							clampCount(p.GetCount()), finite(p.GetSum()), nil, nil, nil, nil, qs,
						}, nil)
					}
				default:
					b.reject(int64(points(m)), "metric without data")
					continue
				}
				if info.lastSeen.IsZero() {
					continue // every point was rejected or a staleness marker
				}
				if prev := b.metrics[name]; prev != nil {
					for k := range info.keys {
						prev.keys[k] = true
					}
					prev.services[r.service] = true
					prev.lastSeen = maxTime(prev.lastSeen, info.lastSeen)
					continue
				}
				info.services = map[string]bool{r.service: true}
				b.metrics[name] = info
			}
		}
	}
	return b
}

const maxExemplars = 10

type exemplar struct {
	Time       time.Time      `json:"time"`
	Value      any            `json:"value"`
	TraceID    string         `json:"traceId,omitempty"`
	SpanID     string         `json:"spanId,omitempty"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// exemplars keeps at most maxExemplars of a data point (nil when there are none), so a metric
// point links to the traces that produced it.
func exemplars(ex []*metricspb.Exemplar, w window, fallback time.Time) any {
	if len(ex) == 0 {
		return nil // SQL NULL, not JSON null
	}
	out := make([]exemplar, 0, min(len(ex), maxExemplars))
	for _, e := range ex[:min(len(ex), maxExemplars)] {
		t, _ := w.at(e.GetTimeUnixNano(), fallback)
		x := exemplar{Time: t, Attributes: attrs(e.GetFilteredAttributes(), 0)}
		switch v := e.GetValue().(type) {
		case *metricspb.Exemplar_AsDouble:
			x.Value = finite(v.AsDouble)
		case *metricspb.Exemplar_AsInt:
			x.Value = float64(v.AsInt)
		}
		if tid := id(e.GetTraceId(), 16); tid != nil {
			x.TraceID = hex.EncodeToString(tid)
		}
		if sid := id(e.GetSpanId(), 8); sid != nil {
			x.SpanID = hex.EncodeToString(sid)
		}
		if len(x.Attributes) == 0 {
			x.Attributes = nil
		}
		out = append(out, x)
	}
	return out
}

func points(m *metricspb.Metric) int {
	return len(m.GetGauge().GetDataPoints()) + len(m.GetSum().GetDataPoints()) + len(m.GetHistogram().GetDataPoints()) +
		len(m.GetExponentialHistogram().GetDataPoints()) + len(m.GetSummary().GetDataPoints())
}

func number(p *metricspb.NumberDataPoint) any {
	switch v := p.GetValue().(type) {
	case *metricspb.NumberDataPoint_AsDouble:
		return finite(v.AsDouble)
	case *metricspb.NumberDataPoint_AsInt:
		return float64(v.AsInt)
	}
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func clampCount(c uint64) int64 { return int64(min(c, math.MaxInt64)) }

const maxBuckets = 512

func counts(c []uint64) []int64 {
	out := make([]int64, 0, min(len(c), maxBuckets))
	for _, v := range c[:min(len(c), maxBuckets)] {
		out = append(out, clampCount(v))
	}
	return out
}

func bounds(b []float64) []float64 {
	out := make([]float64, 0, min(len(b), maxBuckets-1))
	for _, v := range b[:min(len(b), maxBuckets-1)] {
		if math.IsNaN(v) {
			return nil
		}
		out = append(out, v)
	}
	return out
}

// expBuckets converts an exponential histogram to explicit buckets: bucket i of the positive
// range covers (base^(offset+i), base^(offset+i+1)] with base = 2^(2^-scale). Zero and negative
// counts go into a first bucket (-inf, lowest bound].
// ponytail: negative values lose their distribution; fine for latencies and sizes, which are never negative.
func expBuckets(p *metricspb.ExponentialHistogramDataPoint) ([]int64, []float64) {
	pos := p.GetPositive().GetBucketCounts()
	pos = pos[:min(len(pos), maxBuckets-2)]
	base := math.Exp2(math.Exp2(-float64(p.GetScale())))
	off := float64(p.GetPositive().GetOffset())
	var neg uint64
	for _, c := range p.GetNegative().GetBucketCounts() {
		neg += c
	}
	c := []int64{clampCount(p.GetZeroCount() + neg)}
	b := []float64{math.Pow(base, off)}
	for i, n := range pos {
		c = append(c, clampCount(n))
		b = append(b, math.Pow(base, off+float64(i)+1))
	}
	c = append(c, 0) // explicit histograms have len(bounds)+1 buckets: the last is (top, +inf)
	for i := range b {
		if math.IsInf(b[i], 0) || math.IsNaN(b[i]) {
			return c[:i+1], b[:i]
		}
	}
	return c, b
}
