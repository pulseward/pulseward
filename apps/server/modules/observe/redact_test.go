// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/pulseward/pulseward/apps/server/internal/redact"
)

func TestMasks(t *testing.T) {
	r := newRedactor(false, nil, redact.Kinds)
	for in, want := range map[string]string{
		"mail ada@example.com now":                      "mail [email] now",
		"card 4111 1111 1111 1111 ok":                   "card [card] ok",
		"card 4111111111111112 fails luhn":              "card 4111111111111112 fails luhn",
		"ts 1732600000000000000":                        "ts 1732600000000000000", // starts with 1: no card range
		"iban DE89 3704 0044 0532 0130 00 paid":         "iban [iban] paid",
		"iban DE00 3704 0044 0532 0130 00 bad sum":      "iban DE00 3704 0044 0532 0130 00 bad sum",
		"Authorization: Bearer abcdefghijklmnop1234":    "Authorization: Bearer [token]",
		"Bearer token expired":                          "Bearer token expired",
		"jwt eyJhbGciOi.eyJzdWIiOiIx.c2lnbmF0dXJl":      "jwt [token]",
		"GET /cb?code=1&access_token=s3cr3t&x=1":        "GET /cb?code=1&access_token=[token]&x=1",
		"db_password=hunter2 next":                      "db_password=[token] next",
		"from 203.0.113.9 and 999.1.1.1":                "from [ip] and 999.1.1.1",
		"v6 2001:db8::1, loopback ::1.":                 "v6 [ip], loopback [ip].",
		"std::vector at 12:30:45 mac aa:bb:cc:dd:ee:ff": "std::vector at 12:30:45 mac aa:bb:cc:dd:ee:ff",
		"version 1.2.3":                                 "version 1.2.3",
	} {
		if got := r.Mask(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if newRedactor(false, nil, nil) != nil {
		t.Error("a redactor without rules")
	}
	g := newRedactor(false, []string{"http.request.header.*", "password"}, nil)
	for k, want := range map[string]bool{"password": true, "http.request.header.cookie": true, "http.request.headers": false, "passwords": false} {
		if g.Drops(k) != want {
			t.Errorf("drops %s: %v", k, !want)
		}
	}
}

func TestRedaction(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	viewer := e.member(p, "viewer")
	key := e.key(p, "observe")
	path := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/redaction"
	put := func(user string, body any) (int, string) {
		b, _ := json.Marshal(body)
		code, _, out := e.do("PUT", path, map[string]string{"X-Test-User": user, "Content-Type": "application/json"}, b)
		return code, string(out)
	}
	if code, _, _ := e.do("GET", path, map[string]string{"X-Test-User": viewer}, nil); code != 404 {
		t.Errorf("viewer reads: %d", code)
	}
	if code, out := put(other.owner, map[string]any{"dropKeys": []string{"x"}}); code != 404 {
		t.Errorf("other org writes: %d %s", code, out)
	}
	for field, body := range map[string]map[string]any{
		"dropKeys": {"dropKeys": []string{"has space"}},
		"mask":     {"mask": []string{"phone"}},
	} {
		if code, out := put(p.owner, body); code != 422 || !strings.Contains(out, field) {
			t.Errorf("invalid %s: %d %s", field, code, out)
		}
	}
	if code, out := put(p.owner, map[string]any{"dropKeys": []string{"password", "http.request.header.*", "password"}, "mask": []string{"email", "ip"}}); code != 200 ||
		!strings.Contains(out, `"dropKeys":["http.request.header.*","password"]`) {
		t.Fatalf("save: %d %s", code, out)
	}
	defer func(v bool) { storeIP = v }(storeIP)
	storeIP = false
	e.mod.redactors = nil // the instance setting is read when a project's rules load

	now := time.Now().Add(-time.Minute)
	kv := func(k string, v *commonpb.AnyValue) *commonpb.KeyValue { return &commonpb.KeyValue{Key: k, Value: v} }
	sv := func(s string) *commonpb.AnyValue {
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
	}
	rec := logRecord(now, 9, "login ada@example.com from 203.0.113.9", nil, str("password", "hunter2"), str("http.request.header.cookie", "sid=1"),
		str("client.address", "198.51.100.7"), str("note", "mail bob@example.org"))
	structured := &logspb.LogRecord{TimeUnixNano: ns(now), Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
		Values: []*commonpb.KeyValue{kv("password", sv("x")), kv("msg", sv("to eve@example.net"))}}}}}
	e.export("/v1/logs", key, logsOf("api", "prod", rec, structured))
	sp := span(randID(16), nil, "login", tracepb.Span_SPAN_KIND_SERVER, now, time.Millisecond, true, str("client.address", "198.51.100.7"), str("user.email", "ada@example.com"))
	sp.Status.Message = "denied for ada@example.com"
	sp.Events = []*tracepb.Span_Event{{TimeUnixNano: ns(now), Name: "exception", Attributes: []*commonpb.KeyValue{str("exception.message", "bad 203.0.113.9")}}}
	e.export("/v1/traces", key, spansOfRes("api", "prod", sp))
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "logins", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{{TimeUnixNano: ns(now), Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1},
				Attributes: []*commonpb.KeyValue{str("net.peer.ip", "198.51.100.7"), str("route", "/login")}}}}}}}}}}}})
	// A JSON log line without a body field keeps the whole object as body text.
	code, _, out := e.do("POST", "/ingest/observe/v1/json", map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"},
		[]byte(`{"level":"info","password":"hunter2","user":"ada@example.com"}`))
	if code != 200 {
		t.Fatalf("json log: %d %s", code, out)
	}

	ctx := context.Background()
	var stored string
	if err := e.pool.QueryRow(ctx, `SELECT
		(SELECT string_agg(body || ' ' || COALESCE(body_json::text, '') || ' ' || attributes::text || ' ' || resource::text, E'\n') FROM observe.logs WHERE project_id = $1) || E'\n' ||
		(SELECT string_agg(status_message || ' ' || attributes::text || ' ' || events::text, E'\n') FROM observe.spans WHERE project_id = $1) || E'\n' ||
		(SELECT string_agg(attributes::text, E'\n') FROM observe.metric_points WHERE project_id = $1) || E'\n' ||
		(SELECT array_to_string(attribute_keys, ',') FROM observe.metrics WHERE project_id = $1 AND name = 'logins')`, p.id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "sid=1", "198.51.100.7", "203.0.113.9", "@example", `"password"`, "net.peer.ip", "client.address"} {
		if strings.Contains(stored, secret) {
			t.Errorf("%q stored:\n%s", secret, stored)
		}
	}
	for _, kept := range []string{"login [email] from [ip]", "mail [email]", "to [email]", "denied for [email]", "bad [ip]", "/login", "route"} {
		if !strings.Contains(stored, kept) {
			t.Errorf("%q missing:\n%s", kept, stored)
		}
	}
	// Other projects are untouched.
	e.export("/v1/logs", e.key(other, "observe"), logsOf("api", "prod", logRecord(now, 9, "mail ada@example.com", nil, str("password", "kept"))))
	if err := e.pool.QueryRow(ctx, `SELECT body || attributes::text FROM observe.logs WHERE project_id = $1`, other.id).Scan(&stored); err != nil ||
		!strings.Contains(stored, "ada@example.com") || !strings.Contains(stored, "kept") {
		t.Errorf("other project: %s %v", stored, err)
	}
}
