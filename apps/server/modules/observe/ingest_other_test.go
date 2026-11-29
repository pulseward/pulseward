// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"
)

func msgField(b []byte, num protowire.Number, v []byte) []byte {
	b = protowire.AppendTag(b, num, protowire.BytesType)
	return protowire.AppendBytes(b, v)
}

func TestOtherProtocols(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Add(-time.Minute)
	bearer := map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"}
	post := func(path string, hdr map[string]string, body []byte, want int) string {
		t.Helper()
		code, _, b := e.do("POST", "/ingest/observe"+path, hdr, body)
		if code != want {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		return string(b)
	}
	// JSON array (Fluent Bit/Vector http output) and NDJSON.
	arr := `[{"date": ` + strconv.FormatFloat(float64(now.UnixMilli())/1000, 'f', 3, 64) + `, "log": "fluent line", "level": "warning", "kubernetes": {"pod": "api-1"}, "service": "fb"},
		{"@timestamp": "` + now.Format(time.RFC3339Nano) + `", "message": "second", "trace_id": "5b8efff798038103d269b633813fc60c", "service.name": "fb"}]`
	if out := post("/v1/json", bearer, []byte(arr), 200); !strings.Contains(out, `"accepted":2`) {
		t.Errorf("json: %s", out)
	}
	post("/v1/json", bearer, []byte(`{"msg":"nd one","app":"vec","time":"`+now.Format(time.RFC3339)+`"}`+"\n"+`{"msg":"nd two","app":"vec"}`+"\n"), 200)
	post("/v1/json", bearer, []byte(`[{]`), 400)
	// Elasticsearch bulk with Basic auth (Filebeat: any user name, the key as password) and the version probe.
	basic := map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("elastic:"+key)), "Content-Type": "application/x-ndjson"}
	bulk := `{"index":{"_index":"filebeat-1"}}
{"@timestamp":"` + now.Format(time.RFC3339Nano) + `","message":"from filebeat","log.level":"error","host":{"name":"h1"}}
{"delete":{"_id":"x"}}
{"create":{}}
{"message":"second doc","service":"beat"}
`
	if out := post("/es/_bulk", basic, []byte(bulk), 200); !strings.Contains(out, `"errors":false`) || strings.Count(out, `"status":201`) != 2 {
		t.Errorf("bulk: %s", out)
	}
	if code, _, b := e.do("GET", "/ingest/observe/es/", basic, nil); code != 200 || !strings.Contains(string(b), `"number":"8.11.0"`) {
		t.Errorf("es probe: %d %s", code, b)
	}
	// Loki JSON and snappy protobuf.
	ts := strconv.FormatInt(now.UnixNano(), 10)
	post("/loki/api/v1/push", bearer, []byte(`{"streams":[{"stream":{"job":"promtail","env":"prod","filename":"/var/log/app.log"},
		"values":[["`+ts+`","plain loki line"],["`+ts+`","{\"level\":\"error\",\"msg\":\"json loki line\"}",{"trace_id":"5b8efff798038103d269b633813fc60c"}]]}]}`), 204)
	var tsMsg, entry, stream, push []byte
	tsMsg = protowire.AppendTag(tsMsg, 1, protowire.VarintType)
	tsMsg = protowire.AppendVarint(tsMsg, uint64(now.Unix()))
	entry = msgField(entry, 1, tsMsg)
	entry = msgField(entry, 2, []byte("proto loki line"))
	stream = msgField(stream, 1, []byte(`{app="alloy", level="warn"}`))
	stream = msgField(stream, 2, entry)
	push = msgField(push, 1, stream)
	post("/loki/api/v1/push", map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/x-protobuf"}, snappy.Encode(nil, push), 204)
	// Prometheus remote write: a counter and a gauge with a staleness marker.
	sample := func(v float64, ms int64) []byte {
		var s []byte
		s = protowire.AppendTag(s, 1, protowire.Fixed64Type)
		s = protowire.AppendFixed64(s, math.Float64bits(v))
		s = protowire.AppendTag(s, 2, protowire.VarintType)
		return protowire.AppendVarint(s, uint64(ms))
	}
	label := func(k, v string) []byte { return msgField(msgField(nil, 1, []byte(k)), 2, []byte(v)) }
	series := func(name string, samples ...[]byte) []byte {
		var s []byte
		s = msgField(s, 1, label("__name__", name))
		s = msgField(s, 1, label("job", "node"))
		s = msgField(s, 1, label("instance", "h1:9100"))
		for _, x := range samples {
			s = msgField(s, 2, x)
		}
		return s
	}
	m0 := now.Add(-2 * time.Minute).Truncate(time.Minute)
	var wr []byte
	wr = msgField(wr, 1, series("http_requests_total", sample(100, m0.UnixMilli()), sample(160, m0.Add(time.Minute).UnixMilli())))
	wr = msgField(wr, 1, series("node_load1", sample(0.5, m0.UnixMilli()), sample(math.Float64frombits(0x7ff0000000000002), m0.Add(time.Minute).UnixMilli())))
	post("/prometheus/api/v1/write", map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/x-protobuf", "Content-Encoding": "snappy"},
		snappy.Encode(nil, wr), 204)
	post("/prometheus/api/v1/write", map[string]string{"Authorization": "Bearer " + key, "Content-Encoding": "snappy"}, []byte("not snappy"), 400)
	// No key, wrong key: 401.
	if code, _, _ := e.do("POST", "/ingest/observe/v1/json", map[string]string{"Content-Type": "application/json"}, []byte(`[]`)); code != 401 {
		t.Errorf("no key: %d", code)
	}

	logs := get[logPage](e, p, "/logs?limit=200").Logs
	byBody := map[string]LogRecord{}
	for _, l := range logs {
		byBody[l.Body] = l
	}
	if l := byBody["fluent line"]; l.Service != "fb" || l.SeverityNumber != 13 || !strings.Contains(string(l.Attributes), `"pod":"api-1"`) {
		t.Errorf("fluent %+v", l)
	}
	if l := byBody["second"]; l.TraceID != "5b8efff798038103d269b633813fc60c" {
		t.Errorf("trace id %+v", l)
	}
	if l := byBody["nd two"]; l.Service != "vec" {
		t.Errorf("ndjson %+v", l)
	}
	if l := byBody["from filebeat"]; l.SeverityNumber != 17 || l.Scope != "filebeat-1" {
		t.Errorf("filebeat %+v", l)
	}
	if _, ok := byBody["second doc"]; !ok {
		t.Errorf("bulk create missing")
	}
	if l := byBody["json loki line"]; l.Service != "promtail" || l.Environment != "prod" || l.SeverityNumber != 17 || l.TraceID == "" ||
		!strings.Contains(string(l.Resource), "/var/log/app.log") {
		t.Errorf("loki json %+v %s", l, l.Resource)
	}
	if l := byBody["proto loki line"]; l.Service != "alloy" || l.SeverityNumber != 13 || !l.Timestamp.Equal(time.Unix(now.Unix(), 0)) {
		t.Errorf("loki proto %+v", l)
	}
	s := get[MetricSeries](e, p, "/metrics/query?name=http_requests_total")
	if s.Agg != "rate" || len(s.Series) != 1 || s.Metric.Services[0] != "node" {
		t.Fatalf("remote write counter %+v", s)
	}
	var rate *float64
	for _, pt := range s.Series[0].Points {
		if pt.T.Equal(m0.Add(time.Minute)) {
			rate = pt.Value
		}
	}
	if rate == nil || math.Abs(*rate-1) > 1e-9 {
		t.Errorf("rate %v", rate)
	}
	if g := get[MetricSeries](e, p, "/metrics/query?name=node_load1"); g.Metric.Type != "gauge" {
		t.Errorf("gauge %+v", g.Metric)
	}
}

func TestLokiAmplification(t *testing.T) {
	labels := map[string]string{"job": "big"}
	for i := range 120 {
		labels["label_"+strconv.Itoa(i)] = strings.Repeat("v", 40)
	}
	lb, _ := json.Marshal(labels)
	build := func(n int) []byte {
		var sb strings.Builder
		sb.WriteString(`{"streams":[{"stream":` + string(lb) + `,"values":[`)
		ts := strconv.FormatInt(testNow.Add(-time.Minute).UnixNano(), 10)
		for i := range n {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`["` + ts + `","x"]`)
		}
		sb.WriteString(`]}]}`)
		return []byte(sb.String())
	}
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Content-Type", "application/json")
	body := build(50000)
	var charged int
	b, err := decodeLoki(req, body, testWindow(), func(n int) error { charged += n; return nil })
	if err != nil || len(b.rows) != 50000 {
		t.Fatalf("decode: %v %d", err, len(b.rows))
	}
	// Rows share the stream's resource map instead of copying 120 labels each.
	if reflect.ValueOf(b.rows[0][11]).Pointer() != reflect.ValueOf(b.rows[49999][11]).Pointer() {
		t.Error("resource map copied per row")
	}
	if total := int64(len(body))*jsonFactor + int64(charged); total > projectMemBudget {
		t.Errorf("charged %d bytes, over the project budget", total)
	}
	// A failing charge stops decoding; more than maxLineObjects entries are refused.
	if _, err := decodeLoki(req, body, testWindow(), func(int) error { return errProjectMem }); !errors.Is(err, errProjectMem) {
		t.Errorf("charge failure: %v", err)
	}
	if _, err := decodeLoki(req, build(maxLineObjects+1), testWindow(), func(int) error { return nil }); err != errTooManyEntries {
		t.Errorf("entry cap: %v", err)
	}
}
