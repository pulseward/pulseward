// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// These tests run ingestion and queries through the real platform (tenancy keys, router,
// permission checks) against the test database.

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
}

type nopAudit struct{}

func (nopAudit) Record(context.Context, kernel.AuditEvent) {}

// otherModule is a second product, to get keys that are not for observe.
type otherModule struct{}

func (otherModule) Info() kernel.Info                { return kernel.Info{ID: "other", Label: "Other"} }
func (otherModule) Migrations() fs.FS                { return nil }
func (otherModule) Permissions() []kernel.Permission { return nil }
func (otherModule) Register(*kernel.Router) error    { return nil }

type env struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	ten  *tenancy.Module
	mod  *Module
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn) // the app's pool size: pgx's default of 4 on small machines is too few for TestAlertWorkers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: nopAudit{}, Notify: kernel.NopNotifier{}}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	mod := New(deps)
	if err := p.Add(au, ten, mod, otherModule{}); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, ten: ten, mod: mod}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) do(method, path string, hdr map[string]string, body []byte) (int, http.Header, []byte) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("X-Requested-With", "pulseward")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

func (e *env) user() string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, 'Test') RETURNING id::text`,
		uniq()+"@example.com").Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) post(path, user string, v any) []byte {
	e.t.Helper()
	b, _ := json.Marshal(v)
	code, _, body := e.do("POST", path, map[string]string{"X-Test-User": user, "Content-Type": "application/json"}, b)
	if code != 201 {
		e.t.Fatalf("POST %s: %d %s", path, code, body)
	}
	return body
}

type proj struct {
	org, slug, id, owner string
}

// api is the org-wide path filtered to project p.
func (p proj) api(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return "/api/v1/orgs/" + p.org + "/observe" + path + sep + "project=" + p.slug
}

func (e *env) project() proj {
	e.t.Helper()
	p := proj{org: "t-" + uniq(), slug: "web", owner: e.user()}
	e.post("/api/v1/orgs", p.owner, map[string]string{"name": "Org", "slug": p.org})
	e.post("/api/v1/orgs/"+p.org+"/projects", p.owner, map[string]string{"name": "Web", "slug": p.slug})
	o, _ := e.ten.Org(context.Background(), p.org)
	kp, err := e.ten.Project(context.Background(), o, p.slug)
	if err != nil {
		e.t.Fatal(err)
	}
	p.id = kp.ID
	return p
}

func (e *env) key(p proj, module string) string {
	e.t.Helper()
	var r struct{ Secret string }
	_ = json.Unmarshal(e.post("/api/v1/orgs/"+p.org+"/projects/"+p.slug+"/keys", p.owner, map[string]string{"name": "k", "module": module}), &r)
	return r.Secret
}

// export posts msg as gzip-compressed protobuf and expects 200.
func (e *env) export(path, key string, msg proto.Message) []byte {
	e.t.Helper()
	b, _ := proto.Marshal(msg)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(b)
	_ = zw.Close()
	code, _, body := e.do("POST", "/ingest/observe"+path, map[string]string{"Authorization": "Bearer " + key,
		"Content-Type": "application/x-protobuf", "Content-Encoding": "gzip"}, gz.Bytes())
	if code != 200 {
		e.t.Fatalf("export %s: %d %s", path, code, body)
	}
	return body
}

func get[T any](e *env, p proj, path string) T {
	e.t.Helper()
	code, _, body := e.do("GET", p.api(path), map[string]string{"X-Test-User": p.owner}, nil)
	if code != 200 {
		e.t.Fatalf("GET %s: %d %s", path, code, body)
	}
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func randID(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func logRecord(t time.Time, sev logspb.SeverityNumber, body string, traceID []byte, attrs ...*commonpb.KeyValue) *logspb.LogRecord {
	return &logspb.LogRecord{TimeUnixNano: ns(t), SeverityNumber: sev, SeverityText: sev.String(), TraceId: traceID, Attributes: attrs,
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}}}
}

func logsOf(service, environment string, recs ...*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: testResource(service, environment),
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}}}}}
}

func spansOfRes(service, environment string, spans ...*tracepb.Span) *tracepb.TracesData {
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: testResource(service, environment),
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}}}}}
}

func span(traceID, parent []byte, name string, kind tracepb.Span_SpanKind, start time.Time, d time.Duration, failed bool, attrs ...*commonpb.KeyValue) *tracepb.Span {
	s := &tracepb.Span{TraceId: traceID, SpanId: randID(8), ParentSpanId: parent, Name: name, Kind: kind,
		StartTimeUnixNano: ns(start), EndTimeUnixNano: ns(start.Add(d)), Attributes: attrs}
	if failed {
		s.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	}
	return s
}

func TestIngestAuth(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	body, _ := proto.Marshal(logsOf("api", "prod", logRecord(time.Now(), 9, "hi", nil)))
	pb := map[string]string{"Content-Type": "application/x-protobuf"}
	for name, key := range map[string]string{"no key": "", "other module's key": e.key(p, "other"), "garbage": "pw_nope"} {
		h := map[string]string{"Content-Type": "application/x-protobuf"}
		if key != "" {
			h["Authorization"] = "Bearer " + key
		}
		if code, _, b := e.do("POST", "/ingest/observe/v1/logs", h, body); code != 401 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	key := e.key(p, "observe")
	pb["Authorization"] = "Bearer " + key
	if code, _, b := e.do("POST", "/ingest/observe/v1/logs", pb, body); code != 200 || len(b) != 0 {
		t.Errorf("observe key: %d %x", code, b)
	}
	// CORS preflight for browser exporters.
	if code, hdr, _ := e.do("OPTIONS", "/ingest/observe/v1/traces", nil, nil); code != 204 || hdr.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("preflight %d %v", code, hdr)
	}
	// Bad requests.
	cases := []struct {
		name string
		hdr  map[string]string
		body string
		want int
	}{
		{"garbage protobuf", map[string]string{"Content-Type": "application/x-protobuf"}, "\xff\xff\xff", 400},
		{"garbage json", map[string]string{"Content-Type": "application/json"}, "{", 400},
		{"text/plain", map[string]string{"Content-Type": "text/plain"}, "x", 415},
		{"zstd", map[string]string{"Content-Type": "application/json", "Content-Encoding": "zstd"}, "{}", 415},
	}
	for _, c := range cases {
		c.hdr["Authorization"] = "Bearer " + key
		code, hdr, b := e.do("POST", "/ingest/observe/v1/logs", c.hdr, []byte(c.body))
		if code != c.want {
			t.Errorf("%s: %d %s", c.name, code, b)
		}
		if c.want == 400 && c.hdr["Content-Type"] == "application/json" && (!strings.Contains(string(b), `"code":3`) || hdr.Get("Content-Type") != "application/json") {
			t.Errorf("%s: status body %s", c.name, b)
		}
	}
	// JSON with a partial success.
	old := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1000","body":{"stringValue":"ancient"}},{"body":{"stringValue":"now"}}]}]}]}`
	code, _, b := e.do("POST", "/ingest/observe/v1/logs", map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"}, []byte(old))
	if code != 200 || !strings.Contains(string(b), `"rejectedLogRecords":"1"`) {
		t.Errorf("partial success: %d %s", code, b)
	}
	// Rate limit: 429 with Retry-After, nothing stored.
	e.mod.limits = ratelimit.New(1)
	big := logsOf("api", "prod")
	for range 20 {
		big.ResourceLogs[0].ScopeLogs[0].LogRecords = append(big.ResourceLogs[0].ScopeLogs[0].LogRecords, logRecord(time.Now(), 9, "flood", nil))
	}
	body, _ = proto.Marshal(big)
	_, _, _ = e.do("POST", "/ingest/observe/v1/logs", pb, body)
	if code, hdr, _ := e.do("POST", "/ingest/observe/v1/logs", pb, body); code != 429 || hdr.Get("Retry-After") == "" {
		t.Errorf("rate limit: %d %v", code, hdr)
	}
	e.mod.limits = ratelimit.New(defaultRate)
	if n := len(get[logPage](e, p, "/logs?q=flood").Logs); n != 20 {
		t.Errorf("flood stored %d, want the first 20", n)
	}
}

type logPage struct {
	Logs       []LogRecord
	NextCursor *string
}

type tracePage struct {
	Traces     []TraceSummary
	NextCursor *string
}

func TestQueries(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key, otherKey := e.key(p, "observe"), e.key(other, "observe")
	now := time.Now().UTC()
	t0 := now.Add(-30 * time.Minute)

	// Traces: a failing checkout trace (api -> db) and 100 server spans of api for RED.
	tr := randID(16)
	root := span(tr, nil, "POST /checkout", tracepb.Span_SPAN_KIND_SERVER, t0, 300*time.Millisecond, true, str("http.route", "/checkout"))
	child := span(tr, root.SpanId, "SELECT orders", tracepb.Span_SPAN_KIND_CLIENT, t0.Add(10*time.Millisecond), 50*time.Millisecond, false)
	child.Events = []*tracepb.Span_Event{{TimeUnixNano: ns(t0.Add(20 * time.Millisecond)), Name: "retry"}}
	e.export("/v1/traces", key, spansOfRes("api", "prod", root))
	e.export("/v1/traces", key, spansOfRes("db", "prod", child))
	var red []*tracepb.Span
	for i := 1; i <= 100; i++ {
		red = append(red, span(randID(16), nil, "GET /items", tracepb.Span_SPAN_KIND_SERVER, t0.Add(time.Duration(i)*time.Second),
			time.Duration(i)*time.Millisecond, i%20 == 0))
	}
	e.export("/v1/traces", key, spansOfRes("web", "staging", red...))
	e.export("/v1/traces", otherKey, spansOfRes("intruder", "prod", span(randID(16), nil, "secret", tracepb.Span_SPAN_KIND_SERVER, t0, time.Second, false)))

	// Logs: three in prod (one correlated, one error), one in staging; one in the other project.
	e.export("/v1/logs", key, logsOf("api", "prod",
		logRecord(t0, 9, "order placed id=1", tr, str("user", "ada"), str("client.address", "203.0.113.9"),
			str("user_agent.original", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")),
		logRecord(t0.Add(time.Second), 17, "payment failed: card declined", tr),
		logRecord(t0.Add(2*time.Second), 5, "cache miss 100%_ratio", nil),
	))
	e.export("/v1/logs", key, logsOf("worker", "staging", logRecord(t0.Add(3*time.Second), 13, "slow job", nil)))
	e.export("/v1/logs", otherKey, logsOf("intruder", "prod", logRecord(t0, 17, "payment failed elsewhere", nil)))

	t.Run("logs", func(t *testing.T) {
		all := get[logPage](e, p, "/logs")
		if len(all.Logs) != 4 || all.Logs[0].Body != "slow job" || all.NextCursor != nil {
			t.Fatalf("all logs %+v", all)
		}
		l := all.Logs[3]
		if c := l.Client; c == nil || c.IP != "203.0.113.9" || c.Browser != "Chrome" || c.OS != "Windows" {
			t.Errorf("client info %+v", c)
		}
		if all.Logs[0].Client != nil {
			t.Errorf("client info without client fields %+v", all.Logs[0].Client)
		}
		if l.TraceID != hex.EncodeToString(tr) || l.Service != "api" || l.Environment != "prod" || !strings.Contains(string(l.Attributes), `"user":"ada"`) {
			t.Errorf("log %+v %s", l, l.Attributes)
		}
		cases := map[string][]string{
			"?q=PAYMENT":                         {"payment failed: card declined"},
			"?q=100%25_":                         {"cache miss 100%_ratio"}, // % and _ are literal
			"?q=0%25_r":                          {"cache miss 100%_ratio"},
			"?q=1%25":                            nil,
			"?severity=warn":                     {"slow job", "payment failed: card declined"},
			"?severity=error":                    {"payment failed: card declined"},
			"?service=worker":                    {"slow job"},
			"?env=staging":                       {"slow job"},
			"?attr=user=ada":                     {"order placed id=1"},
			"?attr=service.name=worker":          {"slow job"}, // resource attribute
			"?traceId=" + hex.EncodeToString(tr): {"payment failed: card declined", "order placed id=1"},
			"?from=" + url.QueryEscape(now.Add(-2*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(t0.Format(time.RFC3339)): nil,
		}
		for qs, want := range cases {
			got := get[logPage](e, p, "/logs"+qs).Logs
			var bodies []string
			for _, l := range got {
				bodies = append(bodies, l.Body)
			}
			if strings.Join(bodies, "|") != strings.Join(want, "|") {
				t.Errorf("%s: %q, want %q", qs, bodies, want)
			}
		}
		// Keyset pagination, newest first, no overlaps.
		var seen []string
		path := "/logs?limit=3"
		for {
			pg := get[logPage](e, p, path)
			for _, l := range pg.Logs {
				seen = append(seen, l.Body)
			}
			if pg.NextCursor == nil {
				break
			}
			path = "/logs?limit=3&cursor=" + *pg.NextCursor
		}
		if len(seen) != 4 || seen[0] != "slow job" || seen[3] != "order placed id=1" {
			t.Errorf("pages %q", seen)
		}
		// Histogram: 4 logs, 1 error, buckets of a minute over the hour.
		h := get[struct {
			Interval int64
			Buckets  []VolumeBucket
		}](e, p, "/logs/histogram")
		var n, errs int64
		for _, b := range h.Buckets {
			n += b.Count
			errs += b.Errors
		}
		if h.Interval != 60 || len(h.Buckets) < 60 || n != 4 || errs != 1 {
			t.Errorf("histogram interval %d buckets %d count %d errors %d", h.Interval, len(h.Buckets), n, errs)
		}
		// Isolation: the other project only sees its own log.
		if o := get[logPage](e, other, "/logs?q=payment").Logs; len(o) != 1 || o[0].Service != "intruder" {
			t.Errorf("other project %+v", o)
		}
		for _, bad := range []string{"?severity=loud", "?limit=0", "?cursor=x", "?traceId=XYZ", "?from=yesterday", "?attr=novalue"} {
			if code, _, _ := e.do("GET", p.api("/logs"+bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
				t.Errorf("%s: %d", bad, code)
			}
		}
		stranger := e.user()
		if code, _, _ := e.do("GET", p.api("/logs"), map[string]string{"X-Test-User": stranger}, nil); code != 404 {
			t.Errorf("stranger: %d", code)
		}
	})

	t.Run("traces", func(t *testing.T) {
		all := get[tracePage](e, p, "/traces?limit=200")
		if len(all.Traces) != 101 {
			t.Fatalf("traces %d", len(all.Traces))
		}
		find := func(ts []TraceSummary) *TraceSummary {
			for i := range ts {
				if ts[i].TraceID == hex.EncodeToString(tr) {
					return &ts[i]
				}
			}
			return nil
		}
		c := find(all.Traces)
		if c == nil || c.RootName != "POST /checkout" || c.Service != "api" || c.SpanCount != 2 || c.ErrorCount != 1 ||
			math.Abs(c.DurationMs-300) > 1e-6 || strings.Join(c.Services, ",") != "api,db" {
			t.Errorf("checkout trace %+v", c)
		}
		for qs, want := range map[string]int{"?service=db": 1, "?status=error": 6, "?status=error&env=prod": 1, "?minDuration=95": 7,
			"?q=checkout": 1, "?attr=http.route=/checkout": 1, "?status=ok&env=staging": 95} {
			if got := get[tracePage](e, p, "/traces?limit=200&"+qs[1:]).Traces; len(got) != want {
				t.Errorf("%s: %d traces, want %d", qs, len(got), want)
			}
		}
		var n int
		path := "/traces?limit=40"
		for {
			pg := get[tracePage](e, p, path)
			n += len(pg.Traces)
			if pg.NextCursor == nil {
				break
			}
			path = "/traces?limit=40&cursor=" + *pg.NextCursor
		}
		if n != 101 {
			t.Errorf("paged %d traces", n)
		}
		d := get[struct {
			TraceID string
			Spans   []Span
		}](e, p, "/traces/"+hex.EncodeToString(tr))
		if len(d.Spans) != 2 || d.Spans[0].Name != "POST /checkout" || d.Spans[1].ParentSpanID != hex.EncodeToString(root.SpanId) ||
			d.Spans[0].StatusCode != 2 || !strings.Contains(string(d.Spans[1].Events), `"retry"`) || d.Spans[1].Kind != 3 {
			t.Errorf("trace detail %+v", d)
		}
		if code, _, _ := e.do("GET", other.api("/traces/"+hex.EncodeToString(tr)), map[string]string{"X-Test-User": other.owner}, nil); code != 404 {
			t.Errorf("other project reads trace: %d", code)
		}
		if got := get[tracePage](e, other, "/traces").Traces; len(got) != 1 || got[0].RootName != "secret" {
			t.Errorf("other project traces %+v", got)
		}
	})

	t.Run("services", func(t *testing.T) {
		s := get[struct{ Services []ServiceSummary }](e, p, "/services").Services
		if len(s) != 4 || s[0].Name != "web" {
			t.Fatalf("services %+v", s)
		}
		web := s[0]
		// Durations 1..100 ms: p95 interpolates to 95.05 (estimated within a histogram bucket, rollups.go); every 20th failed.
		if web.Requests != 100 || web.Errors != 5 || web.ErrorRate != 0.05 || !withinBucket(web.P95Ms, 95.05) || math.Abs(web.Rate-100.0/3600) > 1e-9 {
			t.Errorf("web RED %+v", web)
		}
		for _, x := range s[1:] {
			switch x.Name {
			case "db": // client spans are not requests
				if x.Requests != 0 || x.Spans != 1 {
					t.Errorf("db %+v", x)
				}
			case "worker":
				if x.Logs != 1 || x.Spans != 0 {
					t.Errorf("worker %+v", x)
				}
			}
		}
		if got := get[struct{ Services []ServiceSummary }](e, p, "/services?env=staging").Services; len(got) != 2 {
			t.Errorf("staging services %+v", got)
		}
		d := get[ServiceDetail](e, p, "/services/web")
		var req, errs int64
		for _, b := range d.Buckets {
			req += b.Requests
			errs += b.Errors
		}
		if req != 100 || errs != 5 || len(d.Operations) != 1 || d.Operations[0].Name != "GET /items" || !withinBucket(d.Operations[0].P95Ms, 95.05) {
			t.Errorf("service detail %d %d %+v", req, errs, d.Operations)
		}
	})

	t.Run("fields and service map", func(t *testing.T) {
		f := get[FieldList](e, p, "/logs/fields?env=prod")
		byKey := map[string]Field{}
		for _, x := range f.Fields {
			byKey[x.Key] = x
		}
		if f.Sampled != 3 || byKey["service.name"].Count != 3 || byKey["user"].Count != 1 || byKey["user"].Values[0] != (FieldValue{"ada", 1}) {
			t.Errorf("log fields %+v", f)
		}
		if f := get[FieldList](e, other, "/logs/fields"); f.Sampled != 1 {
			t.Errorf("other project fields %+v", f)
		}
		if f := get[FieldList](e, p, "/spans/fields?service=api"); f.Sampled != 1 || f.Fields[0].Key == "" {
			t.Errorf("span fields %+v", f)
		}
		sm := get[struct {
			Nodes []MapNode
			Edges []MapEdge
		}](e, p, "/servicemap")
		if len(sm.Edges) != 1 || sm.Edges[0] != (MapEdge{Source: "api", Target: "db", Calls: 1, P95Ms: 50}) || len(sm.Nodes) != 3 {
			t.Errorf("service map %+v", sm)
		}
		if sm := get[struct{ Edges []MapEdge }](e, other, "/servicemap"); len(sm.Edges) != 0 {
			t.Errorf("other project map %+v", sm)
		}
	})

	t.Run("overview", func(t *testing.T) {
		o := get[Overview](e, p, "/overview")
		if o.LogCount != 4 || o.ErrorLogs != 1 || o.SpanCount != 102 || o.ErrorSpans != 6 || o.Interval != 60 || !o.SetUp {
			t.Errorf("overview %+v", o)
		}
		// Set up means data at any time: a range without data keeps it, a project without any does not.
		if o := get[Overview](e, p, "/overview?from=2000-01-01T00:00:00Z&to=2000-01-02T00:00:00Z"); o.LogCount != 0 || !o.SetUp {
			t.Errorf("empty range overview %+v", o)
		}
		if o := get[Overview](e, e.project(), "/overview"); o.SetUp {
			t.Errorf("fresh project overview %+v", o)
		}
		if o := get[Overview](e, p, "/overview?env=prod"); o.LogCount != 3 || o.SpanCount != 2 {
			t.Errorf("prod overview %+v", o)
		}
	})
}

func TestMetrics(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	now := time.Now().UTC().Truncate(time.Minute)
	t1, t2 := now.Add(-20*time.Minute), now.Add(-10*time.Minute)
	gauge := func(t time.Time, v float64, core string) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{TimeUnixNano: ns(t), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}, Attributes: []*commonpb.KeyValue{str("core", core)}}
	}
	hist := func(t time.Time, counts ...uint64) *metricspb.HistogramDataPoint {
		var n uint64
		for _, c := range counts {
			n += c
		}
		s := float64(n) * 10
		return &metricspb.HistogramDataPoint{TimeUnixNano: ns(t), Count: n, Sum: &s, BucketCounts: counts, ExplicitBounds: []float64{10, 20, 40}}
	}
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "cpu.usage", Unit: "1", Description: "CPU", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{
				gauge(t1, 0.2, "0"), gauge(t1, 0.4, "1"), gauge(t2, 0.6, "0"), gauge(t2, 1.0, "1"),
			}}}},
			{Name: "http.duration", Unit: "ms", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints:             []*metricspb.HistogramDataPoint{hist(t1, 10, 0, 0, 0), hist(t1, 0, 10, 0, 0), hist(t2, 5, 5, 0, 0)}}}},
			{Name: "rpc.time", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints:             []*metricspb.HistogramDataPoint{hist(t1, 0, 10, 0, 0)}}}},
		}}},
	}}})
	// The same metric from a second service in staging updates the catalog.
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: testResource("worker", "staging"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "cpu.usage", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{gauge(t1, 0.9, "7")}}}},
			// Another bucket layout for the same metric: each sender's percentiles use its own bounds.
			{Name: "rpc.time", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints:             []*metricspb.HistogramDataPoint{{TimeUnixNano: ns(t1), Count: 10, BucketCounts: []uint64{10, 0}, ExplicitBounds: []float64{1000}}}}}},
		}}},
	}}})

	cat := get[struct{ Metrics []MetricInfo }](e, p, "/metrics").Metrics
	if len(cat) != 3 || cat[0].Name != "cpu.usage" || cat[0].Type != "gauge" || strings.Join(cat[0].Services, ",") != "api,worker" ||
		strings.Join(cat[0].AttributeKeys, ",") != "core" || cat[0].Description != "CPU" || cat[1].Temporality != "delta" {
		t.Fatalf("catalog %+v", cat)
	}
	if got := get[struct{ Metrics []MetricInfo }](e, other, "/metrics").Metrics; len(got) != 0 {
		t.Errorf("other project catalog %+v", got)
	}

	value := func(s MetricSeries, group string, at time.Time) *float64 {
		for _, x := range s.Series {
			if (x.Group == nil && group == "") || (x.Group != nil && *x.Group == group) {
				for _, pt := range x.Points {
					if pt.T.Equal(at) {
						return pt.Value
					}
				}
			}
		}
		return nil
	}
	near := func(v *float64, want float64) bool { return v != nil && math.Abs(*v-want) < 1e-9 }

	s := get[MetricSeries](e, p, "/metrics/query?name=cpu.usage&env=prod")
	if s.Agg != "avg" || len(s.Series) != 1 || s.Series[0].Group != nil || !near(value(s, "", t1), 0.3) || !near(value(s, "", t2), 0.8) {
		t.Errorf("avg %+v", s)
	}
	// compare=previous: the 15 minutes before the range, shifted onto its buckets (t1 + 15 min).
	from, to := now.Add(-15*time.Minute).UTC(), now.UTC()
	s = get[MetricSeries](e, p, "/metrics/query?name=cpu.usage&env=prod&compare=previous&from="+from.Format(time.RFC3339Nano)+"&to="+to.Format(time.RFC3339Nano))
	if len(s.Previous) != 1 || len(s.Previous[0].Points) != len(s.Series[0].Points) {
		t.Fatalf("compare %+v", s.Previous)
	}
	var shifted []time.Time
	for j, pt := range s.Previous[0].Points {
		if !pt.T.Equal(s.Series[0].Points[j].T) {
			t.Errorf("previous point %d at %v, current at %v", j, pt.T, s.Series[0].Points[j].T)
		}
		if pt.Value != nil {
			if !near(pt.Value, 0.3) {
				t.Errorf("previous value %v", *pt.Value)
			}
			shifted = append(shifted, pt.T)
		}
	}
	if at := t1.Add(15 * time.Minute); len(shifted) != 1 || shifted[0].After(at) || at.Sub(shifted[0]) >= 30*time.Second {
		t.Errorf("previous point at %v, want the bucket of %v", shifted, at)
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=cpu.usage&agg=max&groupBy=core&compare=previous"); len(s.Previous) != len(s.Series) || s.Previous[0].Group == nil {
		t.Errorf("compare by core %+v", s.Previous)
	}
	s = get[MetricSeries](e, p, "/metrics/query?name=cpu.usage&agg=max&groupBy=core")
	if len(s.Series) != 3 || !near(value(s, "1", t2), 1.0) || !near(value(s, "7", t1), 0.9) || value(s, "7", t2) != nil {
		t.Errorf("max by core %+v", s)
	}
	s = get[MetricSeries](e, p, "/metrics/query?name=cpu.usage&agg=sum&groupBy=service.name&attr=core=0")
	if len(s.Series) != 1 || *s.Series[0].Group != "api" || !near(value(s, "api", t2), 0.6) {
		t.Errorf("sum by service %+v", s)
	}
	// Histogram at t1: 10 in (0,10], 10 in (10,20] -> p50 = 10, p95 = 19; at t2: 5 + 5 -> p50 = 10.
	s = get[MetricSeries](e, p, "/metrics/query?name=http.duration&agg=p95")
	if !near(value(s, "", t1), 19) || !near(value(s, "", t2), 19) {
		t.Errorf("p95 %v %v", value(s, "", t1), value(s, "", t2))
	}
	s = get[MetricSeries](e, p, "/metrics/query?name=http.duration&agg=p50")
	if !near(value(s, "", t1), 10) {
		t.Errorf("p50 %v", value(s, "", t1))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=rpc.time&agg=p50&groupBy=service.name"); !near(value(s, "api", t1), 15) || !near(value(s, "worker", t1), 500) {
		t.Errorf("p50 per bucket layout %v %v", value(s, "api", t1), value(s, "worker", t1))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=http.duration&agg=count"); !near(value(s, "", t1), 20) {
		t.Errorf("count %v", value(s, "", t1))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=http.duration"); !near(value(s, "", t1), 10) { // avg = sum/count
		t.Errorf("histogram avg %v", value(s, "", t1))
	}
	for _, bad := range []string{"", "?name=cpu.usage&agg=p95", "?name=cpu.usage&agg=median"} {
		if code, _, b := e.do("GET", p.api("/metrics/query"+bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%q: %d %s", bad, code, b)
		}
	}
	if code, _, _ := e.do("GET", other.api("/metrics/query?name=cpu.usage"), map[string]string{"X-Test-User": other.owner}, nil); code != 404 {
		t.Errorf("other project metric: %d", code)
	}

	// Rates: a cumulative counter (with a restart) and a delta counter, per-minute points.
	m0 := now.Add(-30 * time.Minute)
	start, restart := ns(m0.Add(-time.Hour)), ns(m0.Add(150*time.Second))
	cumPt := func(i int, v int64, st uint64) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{TimeUnixNano: ns(m0.Add(time.Duration(i) * time.Minute)), StartTimeUnixNano: st, Value: &metricspb.NumberDataPoint_AsInt{AsInt: v}}
	}
	trace := "5b8efff798038103d269b633813fc60c"
	withEx := cumPt(1, 70, start)
	withEx.Exemplars = []*metricspb.Exemplar{{TimeUnixNano: withEx.TimeUnixNano, Value: &metricspb.Exemplar_AsDouble{AsDouble: 3}, TraceId: mustHex(trace)}}
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "requests.total", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true,
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
				DataPoints:             []*metricspb.NumberDataPoint{cumPt(0, 10, start), withEx, cumPt(2, 130, start), cumPt(3, 30, restart)}}}},
			{Name: "requests.delta", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{IsMonotonic: true,
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints:             []*metricspb.NumberDataPoint{cumPt(0, 120, 0), cumPt(1, 60, 0)}}}},
			{Name: "rpc.latency", Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{
				{TimeUnixNano: ns(m0), StartTimeUnixNano: start, Count: 10, Sum: 100, QuantileValues: []*metricspb.SummaryDataPoint_ValueAtQuantile{{Quantile: 0.99, Value: 42}}},
				{TimeUnixNano: ns(m0.Add(time.Minute)), StartTimeUnixNano: start, Count: 30, Sum: 500, QuantileValues: []*metricspb.SummaryDataPoint_ValueAtQuantile{{Quantile: 0.99, Value: 44}}},
			}}}},
		}}},
	}}})
	s = get[MetricSeries](e, p, "/metrics/query?name=requests.total")
	if s.Agg != "rate" || value(s, "", m0) != nil || !near(value(s, "", m0.Add(time.Minute)), 1) || !near(value(s, "", m0.Add(2*time.Minute)), 1) ||
		!near(value(s, "", m0.Add(3*time.Minute)), 0.5) {
		t.Errorf("cumulative rate %v %v %v %v", value(s, "", m0), value(s, "", m0.Add(time.Minute)), value(s, "", m0.Add(2*time.Minute)), value(s, "", m0.Add(3*time.Minute)))
	}
	if len(s.Exemplars) != 1 || s.Exemplars[0].TraceID != trace || s.Exemplars[0].Project != p.slug || !near(s.Exemplars[0].Value, 3) {
		t.Errorf("exemplars %+v", s.Exemplars)
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=requests.total&agg=increase"); !near(value(s, "", m0.Add(3*time.Minute)), 30) {
		t.Errorf("increase after restart %v", value(s, "", m0.Add(3*time.Minute)))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=requests.delta"); !near(value(s, "", m0), 2) || !near(value(s, "", m0.Add(time.Minute)), 1) {
		t.Errorf("delta rate %v %v", value(s, "", m0), value(s, "", m0.Add(time.Minute)))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=rpc.latency&agg=p99"); !near(value(s, "", m0.Add(time.Minute)), 44) {
		t.Errorf("summary p99 %v", value(s, "", m0.Add(time.Minute)))
	}
	if s = get[MetricSeries](e, p, "/metrics/query?name=rpc.latency"); !near(value(s, "", m0.Add(time.Minute)), 20) { // (500-100)/(30-10)
		t.Errorf("summary avg %v", value(s, "", m0.Add(time.Minute)))
	}
}

func TestPartitions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := e.mod.ensurePartitions(ctx, now); err != nil {
		t.Fatal(err)
	}
	count := func() map[string]bool {
		tx, _ := e.pool.Begin(ctx)
		defer tx.Rollback(ctx) //nolint:errcheck // read only
		have, err := partitions.Existing(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return have
	}
	have := count()
	for _, d := range []time.Time{e.mod.window(now).cutoff, day(now), day(now).AddDate(0, 0, partitionsAhead)} {
		for _, tb := range partitions.Tables {
			if !have[partition.Name(tb, d)] {
				t.Errorf("missing %s", partition.Name(tb, d))
			}
		}
	}
	// Retention: viewed from 30 days ahead, today's partitions are past the cutoff.
	later := now.AddDate(0, 0, 30)
	if _, err := e.mod.ensurePartitions(ctx, later); err != nil {
		t.Fatal(err)
	}
	dropped, err := e.mod.dropPartitions(ctx, later)
	if err != nil || dropped == 0 {
		t.Fatalf("dropped %d %v", dropped, err)
	}
	have = count()
	if have[partition.Name("logs", day(now))] || !have[partition.Name("logs", day(later))] || !have[partition.Name("spans", e.mod.window(later).cutoff)] {
		t.Errorf("after retention: %v", have)
	}
	// Ingestion recreates a missing partition by itself.
	p := e.project()
	e.export("/v1/logs", e.key(p, "observe"), logsOf("api", "prod", logRecord(now, 9, "after drop", nil)))
	if got := get[logPage](e, p, "/logs").Logs; len(got) != 1 {
		t.Errorf("logs after drop %+v", got)
	}
	// Leave the database as Run would (drop the far-future partitions again).
	if _, err := e.mod.dropPartitions(ctx, now); err != nil {
		t.Fatal(err)
	}
	for d := day(now).AddDate(0, 0, partitionsAhead+1); !d.After(day(later).AddDate(0, 0, partitionsAhead)); d = d.AddDate(0, 0, 1) {
		for _, tb := range partitions.Tables {
			_, _ = e.pool.Exec(ctx, "DROP TABLE IF EXISTS observe."+partition.Name(tb, d))
		}
	}
}

// A project sending bodies slowly holds only its own slots, and only until the read deadline:
// another project's export goes through meanwhile.
func TestSlowSenders(t *testing.T) {
	e := newEnv(t)
	defer func(d time.Duration) { readTimeout = d }(readTimeout)
	readTimeout = 2 * time.Second
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	slow, fast := e.project(), e.project()
	slowKey, fastKey := e.key(slow, "observe"), e.key(fast, "observe")

	send := func(key string, body io.Reader) (*http.Response, error) {
		req, _ := http.NewRequest("POST", srv.URL+"/ingest/observe/v1/logs", body)
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/x-protobuf")
		return http.DefaultClient.Do(req)
	}
	type result struct {
		code int
		err  error
	}
	results := make(chan result, maxProjectInflight)
	var pipes []*io.PipeWriter
	for range maxProjectInflight {
		pr, pw := io.Pipe()
		pipes = append(pipes, pw)
		go func() {
			res, err := send(slowKey, pr)
			if err != nil {
				results <- result{err: err}
				return
			}
			res.Body.Close()
			results <- result{code: res.StatusCode}
		}()
	}
	defer func() {
		for _, pw := range pipes {
			pw.Close()
		}
	}()
	// Wait until the slow requests are in flight.
	deadline := time.Now().Add(time.Second)
	for {
		e.mod.mu.Lock()
		n := e.mod.inflight[slow.id]
		e.mod.mu.Unlock()
		if n == maxProjectInflight || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, _ := proto.Marshal(logsOf("api", "prod", logRecord(time.Now(), 9, "fast", nil)))
	start := time.Now()
	res, err := send(fastKey, bytes.NewReader(body))
	if err != nil || res.StatusCode != 200 || time.Since(start) > time.Second {
		t.Fatalf("other project blocked: %v %v after %v", err, res, time.Since(start))
	}
	res.Body.Close()
	// One more request of the slow project is refused right away.
	res, err = send(slowKey, bytes.NewReader(body))
	if err != nil || res.StatusCode != 429 || res.Header.Get("Retry-After") == "" {
		t.Fatalf("over the project limit: %v %v", err, res)
	}
	res.Body.Close()
	// The read deadline ends the slow requests.
	for range maxProjectInflight {
		if r := <-results; r.err == nil && r.code != 408 {
			t.Errorf("slow request: %d", r.code)
		}
	}
	if res, err = send(slowKey, bytes.NewReader(body)); err != nil || res.StatusCode != 200 {
		t.Fatalf("slots not released: %v %v", err, res)
	}
	res.Body.Close()
}

// With the memory budget exhausted, an export waits memWait for budget and then answers 503 with
// Retry-After; once budget is free again, it is accepted and its charge is returned afterwards.
func TestMemoryBudget(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	body, _ := proto.Marshal(logsOf("api", "prod", logRecord(time.Now(), 9, "budget", nil)))
	h := map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/x-protobuf"}
	if !e.mod.mem.TryAcquire(memBudget) {
		t.Fatal("budget not free")
	}
	start := time.Now()
	code, hdr, _ := e.do("POST", "/ingest/observe/v1/logs", h, body)
	if code != 503 || hdr.Get("Retry-After") == "" || time.Since(start) < memWait {
		t.Fatalf("exhausted budget: %d %v after %v", code, hdr, time.Since(start))
	}
	e.mod.mem.Release(memBudget)
	if code, _, b := e.do("POST", "/ingest/observe/v1/logs", h, body); code != 200 {
		t.Fatalf("free budget: %d %s", code, b)
	}
	if !e.mod.mem.TryAcquire(memBudget) { // every charge was released
		t.Fatal("charge leaked")
	}
	e.mod.mem.Release(memBudget)
}

// One project holds at most projectMemBudget: beyond it its exports get 429, while another
// project's exports still go through.
func TestProjectMemoryBudget(t *testing.T) {
	e := newEnv(t)
	hog, other := e.project(), e.project()
	body, _ := proto.Marshal(logsOf("api", "prod", logRecord(time.Now(), 9, "budget", nil)))
	send := func(p proj) (int, http.Header) {
		code, hdr, _ := e.do("POST", "/ingest/observe/v1/logs", map[string]string{"Authorization": "Bearer " + e.key(p, "observe"), "Content-Type": "application/x-protobuf"}, body)
		return code, hdr
	}
	held := e.mod.charge(context.Background(), hog.id, 1) // what slow, large requests of hog would hold
	if err := held.take(projectMemBudget + 1); err != errProjectMem {
		t.Fatalf("over the project budget: %v", err)
	}
	if err := held.take(projectMemBudget); err != nil {
		t.Fatal(err)
	}
	if code, hdr := send(hog); code != 429 || hdr.Get("Retry-After") == "" {
		t.Errorf("hog: %d %v", code, hdr)
	}
	if code, _ := send(other); code != 200 {
		t.Errorf("other project: %d", code)
	}
	held.release()
	if code, _ := send(hog); code != 200 {
		t.Errorf("hog after release: %d", code)
	}
	if !e.mod.mem.TryAcquire(memBudget) {
		t.Fatal("charge leaked")
	}
	e.mod.mem.Release(memBudget)
}

// sibling adds another project to p's organization.
func (e *env) sibling(p proj, slug string) proj {
	e.t.Helper()
	e.post("/api/v1/orgs/"+p.org+"/projects", p.owner, map[string]string{"name": slug, "slug": slug})
	o, _ := e.ten.Org(context.Background(), p.org)
	kp, err := e.ten.Project(context.Background(), o, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return proj{org: p.org, slug: slug, id: kp.ID, owner: p.owner}
}

func (e *env) member(p proj, role string) string {
	e.t.Helper()
	u := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
		SELECT id, $2, $3 FROM tenancy.organizations WHERE slug = $1`, p.org, u, role); err != nil {
		e.t.Fatal(err)
	}
	return u
}

func TestOrgWide(t *testing.T) {
	e := newEnv(t)
	web := e.project()
	api := e.sibling(web, "api")
	stranger := e.project() // another organization
	now := time.Now().UTC().Add(-time.Minute)
	e.export("/v1/logs", e.key(web, "observe"), logsOf("front", "prod", logRecord(now, 9, "from web", nil)))
	e.export("/v1/logs", e.key(api, "observe"), logsOf("back", "prod", logRecord(now, 9, "from api", nil)))
	e.export("/v1/logs", e.key(stranger, "observe"), logsOf("x", "prod", logRecord(now, 9, "from stranger", nil)))
	e.export("/v1/traces", e.key(api, "observe"), spansOfRes("back", "prod", span(randID(16), nil, "GET /", tracepb.Span_SPAN_KIND_SERVER, now, time.Millisecond, false)))

	viewer := e.member(web, "viewer")
	orgAPI := func(user, path string) (int, []byte) {
		code, _, b := e.do("GET", "/api/v1/orgs/"+web.org+"/observe"+path, map[string]string{"X-Test-User": user}, nil)
		return code, b
	}
	for _, user := range []string{web.owner, viewer} {
		code, b := orgAPI(user, "/logs")
		var pg logPage
		_ = json.Unmarshal(b, &pg)
		got := map[string]string{}
		for _, l := range pg.Logs {
			got[l.Body] = l.Project
		}
		if code != 200 || len(got) != 2 || got["from web"] != "web" || got["from api"] != "api" {
			t.Errorf("all projects as %s: %d %v", user, code, got)
		}
	}
	// The filter narrows, repeated it unites; services and traces carry the slug.
	if l := get[logPage](e, api, "/logs").Logs; len(l) != 1 || l[0].Body != "from api" {
		t.Errorf("project=api %+v", l)
	}
	if code, b := orgAPI(web.owner, "/logs?project=web&project=api"); code != 200 || strings.Count(string(b), `"project"`) != 2 {
		t.Errorf("two projects: %d %s", code, b)
	}
	if s := get[struct{ Services []ServiceSummary }](e, api, "/services").Services; len(s) != 1 || s[0].Project != "api" || s[0].Name != "back" {
		t.Errorf("services %+v", s)
	}
	if tr := get[tracePage](e, api, "/traces").Traces; len(tr) != 1 || tr[0].Project != "api" {
		t.Errorf("traces %+v", tr)
	}
	// Isolation: another org's project slug, an unknown slug, non-members and the other org's owner get 404.
	for name, c := range map[string]struct{ user, path string }{
		"unknown project":   {web.owner, "/logs?project=nope"},
		"non-member":        {e.user(), "/logs"},
		"other org's owner": {stranger.owner, "/logs"},
	} {
		if code, b := orgAPI(c.user, c.path); code != 404 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if code, _, _ := e.do("GET", stranger.api("/logs"), map[string]string{"X-Test-User": web.owner}, nil); code != 404 {
		t.Errorf("other org: %d", code)
	}
	if l := get[logPage](e, stranger, "/logs").Logs; len(l) != 1 || l[0].Body != "from stranger" {
		t.Errorf("stranger sees %+v", l)
	}
}

func TestSavedViews(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	viewer, member := e.member(p, "viewer"), e.member(p, "member")
	path := "/api/v1/orgs/" + p.org + "/observe/views"
	send := func(method, path, user string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": user, "Content-Type": "application/json"}, b)
		return code, out
	}
	code, b := send("POST", path, member, map[string]string{"page": "logs", "name": " Errors in api ", "query": "?severity=error&service=api"})
	var created struct{ View SavedView }
	_ = json.Unmarshal(b, &created)
	if code != 201 || created.View.Name != "Errors in api" || created.View.Query != "severity=error&service=api" {
		t.Fatalf("create: %d %s", code, b)
	}
	if code, b := send("POST", path, viewer, map[string]string{"page": "logs", "name": "x"}); code != 404 {
		t.Errorf("viewer saves: %d %s", code, b)
	}
	if code, b := send("POST", path, member, map[string]string{"page": "nope", "name": ""}); code != 422 || !strings.Contains(string(b), "page") || !strings.Contains(string(b), "name") {
		t.Errorf("invalid: %d %s", code, b)
	}
	code, b = send("GET", path+"?page=logs", viewer, nil)
	if code != 200 || !strings.Contains(string(b), "Errors in api") {
		t.Errorf("viewer lists: %d %s", code, b)
	}
	// Another organization neither sees nor deletes it.
	if code, b := send("GET", "/api/v1/orgs/"+other.org+"/observe/views", other.owner, nil); code != 200 || strings.Contains(string(b), "Errors") {
		t.Errorf("other org lists: %d %s", code, b)
	}
	if code, _ := send("DELETE", "/api/v1/orgs/"+other.org+"/observe/views/"+created.View.ID, other.owner, nil); code != 404 {
		t.Errorf("other org deletes: %d", code)
	}
	if code, _ := send("DELETE", path+"/"+created.View.ID, viewer, nil); code != 404 {
		t.Errorf("viewer deletes: %d", code)
	}
	// Only the creator deletes through the plain route; others need settings.manage (moderation).
	other2 := e.member(p, "member")
	if code, _ := send("DELETE", path+"/"+created.View.ID, other2, nil); code != 404 {
		t.Errorf("another member deletes: %d", code)
	}
	if code, _ := send("DELETE", path+"/"+created.View.ID+"/any", other2, nil); code != 404 {
		t.Errorf("member moderates: %d", code)
	}
	if code, _ := send("DELETE", path+"/"+created.View.ID+"/any", p.owner, nil); code != 204 {
		t.Errorf("owner moderates: %d", code)
	}
	// A view saved with ?project=api is listed only to users who see that project; one saved
	// across all projects only to users who see all of them.
	api := e.sibling(p, "api")
	if code, b := send("POST", path+"?project=api", member, map[string]string{"page": "logs", "name": "api only"}); code != 201 {
		t.Fatalf("scoped: %d %s", code, b)
	}
	if code, b := send("POST", path, member, map[string]string{"page": "logs", "name": "everything"}); code != 201 {
		t.Fatalf("all: %d %s", code, b)
	}
	// Roles see every project, so the narrowing (?project=) stands in for a user limited to web.
	grantee := e.user()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.memberships (org_id, user_id, role) SELECT id, $2, 'viewer' FROM tenancy.organizations WHERE slug = $1`, p.org, grantee); err != nil {
		t.Fatal(err)
	}
	_ = api
	code, b = send("GET", path+"?project=web", grantee, nil) // narrowed: sees neither the api view nor the all-projects one
	if code != 200 || strings.Contains(string(b), "api only") || strings.Contains(string(b), "everything") {
		t.Errorf("narrowed list: %d %s", code, b)
	}
	code, b = send("GET", path, grantee, nil)
	if code != 200 || !strings.Contains(string(b), "api only") || !strings.Contains(string(b), "everything") {
		t.Errorf("full list: %d %s", code, b)
	}
}

func TestQueryTimeout(t *testing.T) {
	e := newEnv(t)
	defer func(d time.Duration) { queryTimeout = d }(queryTimeout)
	queryTimeout = 50 * time.Millisecond
	var ro string
	h := e.mod.read(func(_ http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		if err := e.mod.db(ctx).QueryRow(ctx, "SHOW transaction_read_only").Scan(&ro); err != nil {
			return err
		}
		return e.mod.db(ctx).QueryRow(ctx, "SELECT pg_sleep(2)").Scan(new(any))
	})
	err := h(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if ro != "on" {
		t.Errorf("transaction_read_only = %q, want on", ro)
	}
	var ae *kernel.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity || ae.Code != "query_timeout" {
		t.Fatalf("err = %v, want the query_timeout client error", err)
	}
}

func TestUnsetSeverity(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-time.Minute)
	e.export("/v1/logs", key, logsOf("api", "prod", logRecord(t0, 0, "no level", nil), logRecord(t0.Add(time.Second), 17, "boom", nil)))
	for qs, want := range map[string]int{"": 2, "?severity=trace": 2, "?severity=debug": 1, "?severity=error": 1} {
		if got := get[logPage](e, p, "/logs"+qs).Logs; len(got) != want {
			t.Errorf("%q: %d logs, want %d", qs, len(got), want)
		}
	}
}
