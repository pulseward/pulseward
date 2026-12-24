// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Ingestion formats besides OTLP, for log shippers and Prometheus.
// They share export()'s admission, memory and rate limits and storage; the key is a Bearer token
// or the password (or user name) of HTTP Basic auth, as these clients send it.
//
//	POST /ingest/observe/v1/json                  JSON array or NDJSON of log objects (Fluent Bit,
//	                                              Fluentd, Vector "http" outputs)
//	POST /ingest/observe/es/_bulk                 Elasticsearch bulk API (index/create actions;
//	POST /ingest/observe/es/{index}/_bulk          Filebeat, Logstash, Fluent Bit "es", Vector "elasticsearch")
//	GET  /ingest/observe/es/                      version info some ES clients check first
//	POST /ingest/observe/loki/api/v1/push         Loki push: JSON (optionally gzip) or snappy protobuf
//	                                              (Promtail, Grafana Alloy, Fluent Bit "loki")
//	POST /ingest/observe/prometheus/api/v1/write  Prometheus remote write 1.0 (snappy protobuf)
//
// Log objects map to log rows: time from _timestamp|@timestamp|timestamp|time|ts (RFC 3339 or
// epoch s/ms/µs/ns), body from message|msg|log|body|_msg (else the whole object as JSON),
// severity from level|severity|severity_text|log.level|lvl, service from
// service.name|service|service_name|app|application|job, environment from
// deployment.environment[.name]|env|environment, trace_id/span_id when hex; the rest become
// attributes. Prometheus samples become metric points: names ending in _total, _count, _sum or
// _bucket are cumulative monotonic sums, the rest gauges; job is the service.

func otherKey(r *http.Request) string {
	if k := kernel.BearerKey(r); k != "" {
		return k
	}
	if u, p, ok := r.BasicAuth(); ok {
		if p != "" {
			return p
		}
		return u
	}
	if k, ok := strings.CutPrefix(r.Header.Get("Authorization"), "ApiKey "); ok {
		// Elasticsearch API keys are base64("id:key"); the key part is ours.
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k)); err == nil {
			if _, key, ok := strings.Cut(string(raw), ":"); ok {
				return key
			}
		}
		return strings.TrimSpace(k)
	}
	return ""
}

func isJSONType(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt != "application/x-protobuf" && mt != "application/protobuf"
}

func alwaysJSON(*http.Request) bool { return true }
func neverJSON(*http.Request) bool  { return false }

func (m *Module) registerOther(r *kernel.Router) {
	logs := func(decode func(*http.Request, []byte, window, func(int) error) (*batch, error), isJSON func(*http.Request) bool, ok func(http.ResponseWriter, *batch) error) signal {
		return signal{store: (*Module).storeLogs, other: &protocol{isJSON: isJSON, decode: decode, ok: ok}}
	}
	routes := map[string]signal{
		"/v1/json":                 logs(decodeJSONLogs, alwaysJSON, okJSON),
		"/es/_bulk":                logs(decodeBulk, alwaysJSON, okBulk),
		"/es/{index}/_bulk":        logs(decodeBulk, alwaysJSON, okBulk),
		"/loki/api/v1/push":        logs(decodeLoki, isJSONType, noContent),
		"/prometheus/api/v1/write": {store: (*Module).storeMetrics, kind: sigMetrics, other: &protocol{isJSON: neverJSON, decode: decodeRemoteWrite, ok: noContent}},
	}
	for path, s := range routes {
		r.IngestWith("POST", path, otherKey, func(w http.ResponseWriter, req *http.Request) error { return m.export(w, req, s) })
	}
	r.IngestWith("GET", "/es/{$}", otherKey, func(w http.ResponseWriter, _ *http.Request) error {
		kernel.WriteJSON(w, http.StatusOK, map[string]any{"name": "pulseward", "cluster_name": "pulseward", "version": map[string]any{
			"number": "8.11.0", "build_flavor": "default", "lucene_version": "9.8.0", "minimum_wire_compatibility_version": "7.17.0"}, "tagline": "You Know, for Search"})
		return nil
	})
}

func okJSON(w http.ResponseWriter, b *batch) error {
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"accepted": len(b.rows), "rejected": b.rejected, "error": b.reason})
	return nil
}

func noContent(w http.ResponseWriter, _ *batch) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// okBulk answers like Elasticsearch: one item per document, all created (rejected ones as 400).
func okBulk(w http.ResponseWriter, b *batch) error {
	items := make([]any, 0, len(b.rows)+int(b.rejected))
	for range b.rows {
		items = append(items, map[string]any{"create": map[string]any{"status": 201, "result": "created"}})
	}
	for range b.rejected {
		items = append(items, map[string]any{"create": map[string]any{"status": 400, "error": map[string]any{"type": "mapper_parsing_exception", "reason": b.reason}}})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"took": 1, "errors": b.rejected > 0, "items": items})
	return nil
}

var errBadLogs = kernel.Errorf(http.StatusBadRequest, "bad_body", "Body must be a JSON array or newline-delimited JSON objects.")

const maxLineObjects = 100000 // log objects (bulk: action lines included) per request; more answer 413

// eachObject calls fn for every JSON object of a JSON array or of NDJSON.
func eachObject(body []byte, fn func(map[string]any)) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []map[string]any
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&arr); err != nil {
			return errBadLogs
		}
		if len(arr) > maxLineObjects {
			return errTooManyEntries
		}
		for _, o := range arr {
			fn(o)
		}
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), maxJSONBody)
	n := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if n++; n > maxLineObjects {
			return errTooManyEntries
		}
		var o map[string]any
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		if err := dec.Decode(&o); err != nil {
			return errBadLogs
		}
		fn(o)
	}
	if sc.Err() != nil {
		return errBadLogs
	}
	return nil
}

func decodeJSONLogs(_ *http.Request, body []byte, w window, _ func(int) error) (*batch, error) {
	b := &batch{}
	err := eachObject(body, func(o map[string]any) { logObject(b, o, w, nil, "") })
	return b, err
}

// decodeBulk reads Elasticsearch bulk NDJSON: an action line ({"index"|"create": {"_index"}})
// followed by a document; delete and update actions are skipped (logs are append-only).
func decodeBulk(r *http.Request, body []byte, w window, _ func(int) error) (*batch, error) {
	b := &batch{}
	var action string
	index := r.PathValue("index")
	cur := index
	err := eachObject(body, func(o map[string]any) {
		if action == "" {
			for _, a := range []string{"index", "create", "delete", "update"} {
				if meta, ok := o[a].(map[string]any); ok {
					action, cur = a, index
					if ix, ok := meta["_index"].(string); ok && ix != "" {
						cur = ix
					}
					if a == "delete" {
						action = "" // no document follows
					}
					return
				}
			}
			action, cur = "index", index // a bare document
		}
		if action == "index" || action == "create" {
			logObject(b, o, w, nil, cur)
		}
		action = ""
	})
	return b, err
}

var (
	timeKeys    = []string{"_timestamp", "@timestamp", "timestamp", "time", "ts", "date"}
	bodyKeys    = []string{"message", "msg", "log", "body", "_msg"}
	levelKeys   = []string{"level", "severity", "severity_text", "log.level", "lvl", "loglevel"}
	serviceKeys = []string{"service.name", "service", "service_name", "app", "application", "job"}
	envKeys     = []string{"deployment.environment.name", "deployment.environment", "env", "environment"}
	traceKeys   = []string{"trace_id", "traceId", "trace.id", "traceid"}
	spanKeys    = []string{"span_id", "spanId", "span.id", "spanid"}
)

// take removes and returns the first of keys present in o.
func take(o map[string]any, keys []string) (any, bool) {
	for _, k := range keys {
		if v, ok := o[k]; ok {
			delete(o, k)
			return v, true
		}
	}
	return nil, false
}

func anyText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case json.Number:
		return x.String()
	}
	return jsonText(v)
}

// parseTime reads RFC 3339 or an epoch number in s, ms, µs or ns (by magnitude).
func parseTime(v any) (uint64, bool) {
	s := anyText(v)
	if s == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
		switch {
		case f < 1e11: // seconds
			return uint64(f * 1e9), true
		case f < 1e14: // milliseconds
			return uint64(f * 1e6), true
		case f < 1e17: // microseconds
			return uint64(f * 1e3), true
		}
		return uint64(f), true
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil && t.UnixNano() > 0 {
			return uint64(t.UnixNano()), true
		}
	}
	return 0, false
}

// jsonAttr makes a decoded JSON value storable: json.Number to int64/float64, strings cleaned,
// containers capped like OTLP attributes.
func jsonAttr(v any, depth int) any {
	if depth > maxDepth {
		return nil
	}
	switch x := v.(type) {
	case string:
		return clean(x, maxValueLen)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil && !math.IsInf(f, 0) {
			return f
		}
		return x.String()
	case []any:
		out := make([]any, 0, min(len(x), maxAttrs))
		for _, e := range x[:min(len(x), maxAttrs)] {
			out = append(out, jsonAttr(e, depth+1))
		}
		return out
	case map[string]any:
		out := make(map[string]any, min(len(x), maxAttrs))
		for k, e := range x {
			if len(out) >= maxAttrs {
				break
			}
			out[clean(k, 256)] = jsonAttr(e, depth+1)
		}
		return out
	}
	return v // bool, nil
}

// stream is the shared, read-only part of the rows of one Loki stream: built once per stream so
// that many entries of a stream with many labels do not copy the labels per row.
type stream struct {
	res                         map[string]any // resource attributes: the labels plus service.name and environment
	service, environment, level string
}

// first returns the first of keys present in m (without removing it).
func first(m map[string]any, keys []string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

func newStream(labels map[string]string) *stream {
	res := lokiLabels(labels)
	st := &stream{res: res, service: unknownService}
	if v, ok := first(res, append([]string{"service_name"}, serviceKeys...)); ok && anyText(v) != "" {
		st.service = clean(anyText(v), 256)
	} else if v, ok := res["container"]; ok && anyText(v) != "" {
		st.service = clean(anyText(v), 256)
	}
	if v, ok := first(res, envKeys); ok {
		st.environment = clean(anyText(v), 256)
	}
	if v, ok := first(res, levelKeys); ok {
		st.level = clean(anyText(v), 32)
	}
	res["service.name"] = st.service
	if st.environment != "" {
		res["deployment.environment.name"] = st.environment
	}
	return st
}

// logObject appends one log object as a row. st (Loki) supplies the stream's resource, service,
// environment and level, which fields of the object override.
func logObject(b *batch, o map[string]any, w window, st *stream, scope string) {
	tv, _ := take(o, timeKeys)
	ns, _ := parseTime(tv)
	ts, ok := w.at(ns, w.now)
	if !ok {
		b.reject(1, errTooOld)
		return
	}
	if st == nil {
		st = &stream{service: unknownService}
	}
	// ECS documents nest the fields: {"service": {"name": ...}, "log": {"level": ...}}.
	for flat, path := range map[string][2]string{"service.name": {"service", "name"}, "log.level": {"log", "level"}} {
		if sub, ok := o[path[0]].(map[string]any); ok && o[flat] == nil && anyText(sub[path[1]]) != "" {
			o[flat] = sub[path[1]]
			if delete(sub, path[1]); len(sub) == 0 {
				delete(o, path[0])
			}
		}
	}
	service, environment, sevText := st.service, st.environment, st.level
	own := false // the object names its own service or environment: the row gets its own resource
	if v, ok := take(o, serviceKeys); ok && anyText(v) != "" {
		service, own = clean(anyText(v), 256), true
	}
	if v, ok := take(o, envKeys); ok {
		environment, own = clean(anyText(v), 256), true
	}
	res := st.res
	if own || res == nil {
		res = make(map[string]any, len(st.res)+2)
		for k, v := range st.res {
			res[k] = v
		}
		res["service.name"] = service
		delete(res, "deployment.environment.name")
		if environment != "" {
			res["deployment.environment.name"] = environment
		}
	}
	if v, ok := take(o, levelKeys); ok {
		sevText = clean(anyText(v), 32)
	}
	var traceID, spanID []byte
	if v, ok := take(o, traceKeys); ok {
		if t, err := hex.DecodeString(anyText(v)); err == nil {
			traceID = id(t, 16)
		}
	}
	if v, ok := take(o, spanKeys); ok {
		if s, err := hex.DecodeString(anyText(v)); err == nil {
			spanID = id(s, 8)
		}
	}
	var body string
	var bodyJSON any
	if v, ok := take(o, bodyKeys); ok {
		switch x := jsonAttr(v, 0).(type) {
		case map[string]any, []any:
			bodyJSON, body = x, clean(jsonText(x), maxBodyLen)
		case string:
			body = clean(anyText(v), maxBodyLen)
		default:
			body = clean(anyText(x), maxBodyLen)
		}
	} else if len(o) > 0 {
		body = clean(jsonText(o), maxBodyLen)
	}
	a := jsonAttr(o, 0).(map[string]any)
	b.rows = append(b.rows, []any{ts, w.now, severityFromText(sevText), sevText, body, bodyJSON, traceID, spanID, service, environment, clean(scope, 256), res, a})
}

// decodeLoki reads a Loki push request: JSON {"streams":[{"stream":{labels},"values":[[ns, line, {metadata}?]]}]}
// or logproto.PushRequest as snappy-compressed protobuf.
func decodeLoki(r *http.Request, body []byte, w window, charge func(int) error) (*batch, error) {
	b := &batch{}
	if isJSONType(r) {
		var req struct {
			Streams []struct {
				Stream map[string]string   `json:"stream"`
				Values [][]json.RawMessage `json:"values"`
			} `json:"streams"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Malformed Loki push: %s", clean(err.Error(), 200))
		}
		for _, s := range req.Streams {
			st := newStream(s.Stream)
			for _, v := range s.Values {
				var tsStr, line string
				if len(v) < 2 || json.Unmarshal(v[0], &tsStr) != nil || json.Unmarshal(v[1], &line) != nil {
					b.reject(1, "a value must be [\"<unix ns>\", \"<line>\", {metadata}?]")
					continue
				}
				var meta map[string]string
				if len(v) > 2 {
					_ = json.Unmarshal(v[2], &meta)
				}
				if err := lokiEntry(b, w, st, tsStr, line, meta, charge); err != nil {
					return nil, err
				}
			}
		}
		return b, nil
	}
	raw, err := unsnappy(body, charge)
	if err != nil {
		return nil, err
	}
	err = eachField(raw, 1, func(stream []byte) error { // PushRequest.streams
		var labelText string
		var entries [][]byte
		if err := fields(stream, func(num protowire.Number, v []byte) {
			switch num {
			case 1:
				labelText = string(v)
			case 2:
				entries = append(entries, v)
			}
		}); err != nil {
			return err
		}
		st := newStream(parseLabels(labelText))
		for _, e := range entries {
			var secs, nanos int64
			var line string
			meta := map[string]string{}
			if err := fields(e, func(num protowire.Number, v []byte) {
				switch num {
				case 1: // google.protobuf.Timestamp
					_ = fieldsVarint(v, func(n protowire.Number, x uint64) {
						if n == 1 {
							secs = int64(x)
						} else if n == 2 {
							nanos = int64(x)
						}
					})
				case 2:
					line = string(v)
				case 3: // structuredMetadata: LabelPairAdapter {name, value}
					var k, val string
					_ = fields(v, func(n protowire.Number, x []byte) {
						if n == 1 {
							k = string(x)
						} else if n == 2 {
							val = string(x)
						}
					})
					if k != "" {
						meta[k] = val
					}
				}
			}); err != nil {
				return err
			}
			if err := lokiEntry(b, w, st, strconv.FormatInt(secs*1e9+nanos, 10), line, meta, charge); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		var ae *kernel.APIError
		if errors.As(err, &ae) || errors.Is(err, errBusy) || errors.Is(err, errProjectMem) {
			return nil, err
		}
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Malformed Loki push: %s", clean(err.Error(), 200))
	}
	return b, nil
}

func lokiLabels(in map[string]string) map[string]any {
	out := make(map[string]any, min(len(in), maxAttrs))
	for k, v := range in {
		if len(out) >= maxAttrs {
			break
		}
		out[clean(k, 256)] = clean(v, maxValueLen)
	}
	return out
}

// lokiEntry stores one line; JSON lines are read like log objects (Promtail ships them as text).
// Each entry charges its estimated allocation (row, decoded line, metadata); a failed charge
// stops decoding the request.
func lokiEntry(b *batch, w window, st *stream, ts, line string, meta map[string]string, charge func(int) error) error {
	if len(b.rows)+int(b.rejected) >= maxLineObjects {
		return errTooManyEntries
	}
	cost := 256 + 2*len(line) + 64*len(meta)
	trimmed := strings.TrimSpace(line)
	isJSON := strings.HasPrefix(trimmed, "{")
	if isJSON {
		cost += 8 * len(line) // decoded JSON values
	}
	if err := charge(cost); err != nil {
		return err
	}
	o := map[string]any{}
	if isJSON {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		if dec.Decode(&o) != nil {
			o = map[string]any{}
		}
	}
	if len(o) == 0 {
		o["message"] = line
	} else if _, ok := o["message"]; !ok {
		if _, ok := o["msg"]; !ok {
			o["message"] = line
		}
	}
	for k, v := range meta {
		o[k] = v
	}
	for _, k := range timeKeys {
		delete(o, k) // the entry's own timestamp wins
	}
	o["timestamp"] = ts
	logObject(b, o, w, st, "loki")
	return nil
}

var errTooManyEntries = kernel.Errorf(http.StatusRequestEntityTooLarge, "too_large", "Too many entries in one request (at most 100000).")

// parseLabels reads a Prometheus label set {a="b", c="d"} (Loki stream labels).
func parseLabels(s string) map[string]string {
	out := map[string]string{}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
	for len(s) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		k := strings.TrimSpace(strings.TrimLeft(s[:eq], ", "))
		rest := strings.TrimSpace(s[eq+1:])
		if !strings.HasPrefix(rest, `"`) {
			break
		}
		v, err := strconv.QuotedPrefix(rest)
		if err != nil {
			break
		}
		uq, _ := strconv.Unquote(v)
		out[k] = uq
		s = rest[len(v):]
	}
	return out
}

// unsnappy decompresses a snappy block within maxBody, charging the decoded bytes.
func unsnappy(body []byte, charge func(int) error) ([]byte, error) {
	n, err := snappy.DecodedLen(body)
	if err != nil {
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Body is not snappy-compressed.")
	}
	if n > maxBody {
		return nil, errTooLarge
	}
	if err := charge(n); err != nil {
		return nil, err
	}
	out, err := snappy.Decode(nil, body)
	if err != nil {
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Body is not snappy-compressed.")
	}
	return out, nil
}

// fields calls fn for every length-delimited field of a protobuf message (other wire types are skipped).
func fields(b []byte, fn func(protowire.Number, []byte)) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		if typ == protowire.BytesType {
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			fn(num, v)
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return protowire.ParseError(m)
		}
		b = b[m:]
	}
	return nil
}

// fieldsVarint calls fn for every varint field.
func fieldsVarint(b []byte, fn func(protowire.Number, uint64)) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		if typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			fn(num, v)
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return protowire.ParseError(m)
		}
		b = b[m:]
	}
	return nil
}

// eachField calls fn for every occurrence of length-delimited field num.
func eachField(b []byte, num protowire.Number, fn func([]byte) error) error {
	var ferr error
	err := fields(b, func(n protowire.Number, v []byte) {
		if n == num && ferr == nil {
			ferr = fn(v)
		}
	})
	return errors.Join(err, ferr)
}

// decodeRemoteWrite reads prometheus.WriteRequest (remote write 1.0): timeseries (1) of labels
// (1: name 1, value 2) and samples (2: value 1 double, timestamp 2 int64 ms).
func decodeRemoteWrite(_ *http.Request, body []byte, w window, charge func(int) error) (*batch, error) {
	raw, err := unsnappy(body, charge)
	if err != nil {
		return nil, err
	}
	b := &batch{metrics: map[string]*metricInfo{}}
	err = eachField(raw, 1, func(ts []byte) error {
		labels := map[string]string{}
		var samples [][2]float64 // value, ms
		var serr error
		if err := fields(ts, func(num protowire.Number, v []byte) {
			switch num {
			case 1:
				var k, val string
				_ = fields(v, func(n protowire.Number, x []byte) {
					if n == 1 {
						k = string(x)
					} else if n == 2 {
						val = string(x)
					}
				})
				labels[k] = val
			case 2:
				var s [2]float64
				for len(v) > 0 {
					n, typ, l := protowire.ConsumeTag(v)
					if l < 0 {
						serr = protowire.ParseError(l)
						return
					}
					v = v[l:]
					switch {
					case n == 1 && typ == protowire.Fixed64Type:
						x, l := protowire.ConsumeFixed64(v)
						if l < 0 {
							serr = protowire.ParseError(l)
							return
						}
						s[0], v = math.Float64frombits(x), v[l:]
					case n == 2 && typ == protowire.VarintType:
						x, l := protowire.ConsumeVarint(v)
						if l < 0 {
							serr = protowire.ParseError(l)
							return
						}
						s[1], v = float64(int64(x)), v[l:]
					default:
						l := protowire.ConsumeFieldValue(n, typ, v)
						if l < 0 {
							serr = protowire.ParseError(l)
							return
						}
						v = v[l:]
					}
				}
				samples = append(samples, s)
			}
		}); err != nil {
			return err
		}
		if serr != nil {
			return serr
		}
		if len(b.rows)+int(b.rejected)+len(samples) > maxLineObjects {
			return errTooManyEntries
		}
		// The series' labels are shared by its rows; each sample costs a row.
		if err := charge(256*len(samples) + 64*len(labels)); err != nil {
			return err
		}
		promSeries(b, w, labels, samples)
		return nil
	})
	if err != nil {
		var ae *kernel.APIError
		if errors.As(err, &ae) || errors.Is(err, errBusy) || errors.Is(err, errProjectMem) {
			return nil, err
		}
		return nil, kernel.Errorf(http.StatusBadRequest, "bad_body", "Malformed remote write request: %s", clean(err.Error(), 200))
	}
	return b, nil
}

func promSeries(b *batch, w window, labels map[string]string, samples [][2]float64) {
	name := clean(labels["__name__"], 256)
	if name == "" {
		b.reject(int64(len(samples)), "series without __name__")
		return
	}
	service := unknownService
	if j := labels["job"]; j != "" {
		service = clean(j, 256)
	}
	environment := clean(labels["env"], 256)
	attrs := map[string]any{}
	for k, v := range labels {
		if k != "__name__" && k != "job" && len(attrs) < maxAttrs {
			attrs[clean(k, 256)] = clean(v, maxValueLen)
		}
	}
	info := b.metrics[name]
	if info == nil {
		info = &metricInfo{typ: "gauge", services: map[string]bool{}, keys: map[string]bool{}}
		for _, suf := range []string{"_total", "_count", "_sum", "_bucket"} {
			if strings.HasSuffix(name, suf) {
				info.typ, info.temporality, info.monotonic = "sum", "cumulative", true
			}
		}
	}
	added := false
	for _, s := range samples {
		if math.IsNaN(s[0]) || math.IsInf(s[0], 0) { // staleness markers are NaN
			continue
		}
		t, ok := w.at(uint64(max(s[1], 0)*1e6), w.now)
		if !ok {
			b.reject(1, errTooOld)
			continue
		}
		b.rows = append(b.rows, []any{name, service, environment, t, nil, attrs, s[0], nil, nil, nil, nil, nil, nil, nil, nil, info.cumulative()})
		info.lastSeen = maxTime(info.lastSeen, t)
		added = true
	}
	if !added {
		return
	}
	info.services[service] = true
	for k := range attrs {
		info.keys[k] = true
	}
	b.metrics[name] = info
}
