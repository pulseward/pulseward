// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// logsOfInstance is logsOf with a service.instance.id in the resource.
func logsOfInstance(service, instance string, recs ...*logspb.LogRecord) *logspb.LogsData {
	res := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", service), str("service.instance.id", instance)}}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: res, ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}}}}}
}

func ctxPath(l LogRecord, extra string) string {
	return "/logs/context?id=" + l.ID + "&at=" + url.QueryEscape(l.Timestamp.Format(time.RFC3339Nano)) + extra
}

func bodies(ls []LogRecord) string {
	var s []string
	for _, l := range ls {
		s = append(s, l.Body)
	}
	return strings.Join(s, "|")
}

func TestLogContext(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	hidden := e.sibling(p, "hidden")
	stranger := e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-20 * time.Minute)
	var recs []*logspb.LogRecord
	for i := range 6 {
		recs = append(recs, logRecord(t0.Add(time.Duration(i)*time.Second), 9, fmt.Sprintf("a%d", i), nil))
	}
	e.export("/v1/logs", key, logsOfInstance("api", "pod-a", recs...))
	// Other sources in between: another instance, another service, and a line far outside the window.
	e.export("/v1/logs", key, logsOfInstance("api", "pod-b", logRecord(t0.Add(2500*time.Millisecond), 9, "b", nil)))
	e.export("/v1/logs", key, logsOfInstance("worker", "pod-a", logRecord(t0.Add(2500*time.Millisecond), 9, "w", nil)))
	e.export("/v1/logs", key, logsOfInstance("api", "pod-a", logRecord(t0.Add(-2*time.Hour), 9, "old", nil)))
	e.export("/v1/logs", e.key(hidden, "observe"), logsOf("api", "prod", logRecord(t0, 9, "hidden", nil)))
	e.export("/v1/logs", e.key(stranger, "observe"), logsOf("api", "prod", logRecord(t0, 9, "stranger", nil)))

	var mid LogRecord
	for _, l := range get[logPage](e, p, "/logs?from="+url.QueryEscape(t0.Add(-time.Hour).Format(time.RFC3339))).Logs {
		if l.Body == "a3" {
			mid = l
		}
	}
	c := get[LogContext](e, p, ctxPath(mid, "&before=2&after=5"))
	if c.Log.Body != "a3" || bodies(c.Before) != "a1|a2" || !c.MoreBefore || bodies(c.After) != "a4|a5" || c.MoreAfter || c.Window != 3600 {
		t.Errorf("context %s / %s / %s more %v %v", c.Log.Body, bodies(c.Before), bodies(c.After), c.MoreBefore, c.MoreAfter)
	}
	// Loading earlier from the oldest line: a0, then nothing (old is beyond the window).
	c = get[LogContext](e, p, ctxPath(c.Before[0], "&after=0"))
	if bodies(c.Before) != "a0" || c.MoreBefore || len(c.After) != 0 {
		t.Errorf("earlier %s more %v after %d", bodies(c.Before), c.MoreBefore, len(c.After))
	}
	// Fetch by key alone (permalink).
	if c := get[LogContext](e, p, ctxPath(mid, "&before=0&after=0")); c.Log.ID != mid.ID || len(c.Before)+len(c.After) != 0 {
		t.Errorf("by key %+v", c)
	}
	// A wrong timestamp, a hidden or foreign project's record: 404.
	hiddenLog := get[logPage](e, hidden, "/logs").Logs[0]
	for name, path := range map[string]string{
		"other timestamp": "/api/v1/orgs/" + p.org + "/observe/logs/context?id=" + mid.ID + "&at=" + url.QueryEscape(mid.Timestamp.Add(time.Microsecond).Format(time.RFC3339Nano)),
		"filtered out":    p.api(ctxPath(hiddenLog, "")),
		"other org":       "/api/v1/orgs/" + p.org + "/observe" + ctxPath(get[logPage](e, stranger, "/logs").Logs[0], ""),
	} {
		if code, _, b := e.do("GET", path, map[string]string{"X-Test-User": p.owner}, nil); code != 404 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	for _, bad := range []string{"/logs/context?id=x&at=" + url.QueryEscape(mid.Timestamp.Format(time.RFC3339Nano)), "/logs/context?id=1&at=now", ctxPath(mid, "&before=101")} {
		if code, _, _ := e.do("GET", p.api(bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

func TestExport(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-10 * time.Minute)
	e.export("/v1/logs", key, logsOf("api", "prod",
		logRecord(t0, 17, "=cmd|' /C calc'!A0", nil, str("user", "ada")),
		logRecord(t0.Add(time.Second), 9, "fine", nil),
	))
	e.export("/v1/logs", e.key(other, "observe"), logsOf("api", "prod", logRecord(t0, 17, "foreign", nil)))
	e.export("/v1/traces", key, spansOfRes("api", "prod", span(randID(16), nil, "GET /a", tracepb.Span_SPAN_KIND_SERVER, t0, time.Millisecond, true)))

	code, hdr, body := e.do("GET", p.api("/logs/export?format=csv&severity=error"), map[string]string{"X-Test-User": p.owner}, nil)
	if code != 200 || !strings.HasPrefix(hdr.Get("Content-Disposition"), `attachment; filename="logs-`+p.org+"-") || !strings.HasPrefix(hdr.Get("Content-Type"), "text/csv") {
		t.Fatalf("csv: %d %v %s", code, hdr, body)
	}
	rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || strings.Join(rows[0], ",") != "time,project,service,severity,body,attributes,resource" ||
		rows[1][1] != "web" || rows[1][3] != "SEVERITY_NUMBER_ERROR" || rows[1][4] != "'=cmd|' /C calc'!A0" || !strings.Contains(rows[1][5], `"user": "ada"`) {
		t.Errorf("csv rows %q", rows)
	}
	var j struct {
		Logs      []LogRecord
		Truncated bool
	}
	_, _, body = e.do("GET", p.api("/logs/export?format=json"), map[string]string{"X-Test-User": p.owner}, nil)
	if err := json.Unmarshal(body, &j); err != nil || bodies(j.Logs) != "fine|=cmd|' /C calc'!A0" || j.Truncated {
		t.Errorf("json %s", body)
	}
	_, _, body = e.do("GET", p.api("/traces/export?format=csv&status=error"), map[string]string{"X-Test-User": p.owner}, nil)
	if rows, _ := csv.NewReader(strings.NewReader(string(body))).ReadAll(); len(rows) != 2 || rows[1][3] != "GET /a" || rows[1][7] != "1" {
		t.Errorf("traces csv %q", rows)
	}
	for _, bad := range []string{"/logs/export", "/logs/export?format=xml", "/logs/export?format=csv&severity=loud", "/traces/export?format=pdf"} {
		if code, _, _ := e.do("GET", p.api(bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code, _, _ := e.do("GET", other.api("/logs/export?format=csv"), map[string]string{"X-Test-User": p.owner}, nil); code != 404 {
		t.Errorf("other org: %d", code)
	}
}

func TestExportCap(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	t0 := time.Now().UTC().Add(-10 * time.Minute)
	if _, err := e.mod.ensurePartitions(t.Context(), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(t.Context(), `WITH r AS (INSERT INTO observe.resources (project_id, key, resource, last_day) VALUES ($1, gen_random_uuid(), '{}', $2::timestamptz::date) RETURNING id)
		INSERT INTO observe.logs (project_id, timestamp, observed_at, resource_id, service, body)
		SELECT $1, $2::timestamptz + make_interval(secs => g / 100.0), now(), r.id, 'api', 'line ' || g
		FROM generate_series(1, $3) g, (SELECT id FROM r) r`, p.id, t0, maxExport+5); err != nil {
		t.Fatal(err)
	}
	var j struct {
		Logs      []LogRecord
		Truncated bool
	}
	_, _, body := e.do("GET", p.api("/logs/export?format=json"), map[string]string{"X-Test-User": p.owner}, nil)
	if err := json.Unmarshal(body, &j); err != nil || len(j.Logs) != maxExport || !j.Truncated || j.Logs[0].Body != fmt.Sprintf("line %d", maxExport+5) {
		t.Errorf("cap: %d rows, truncated %v, err %v", len(j.Logs), j.Truncated, err)
	}
}

func TestTopField(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	t0 := time.Now().UTC().Add(-10 * time.Minute)
	var recs []*logspb.LogRecord
	for i := range 15 {
		recs = append(recs, logRecord(t0, 9, "r", nil, str("route", fmt.Sprintf("/r%02d", i%12))))
	}
	recs = append(recs, logRecord(t0, 17, "no route", nil))
	e.export("/v1/logs", key, logsOf("api", "prod", recs...))
	e.export("/v1/logs", e.key(other, "observe"), logsOf("api", "prod", logRecord(t0, 9, "x", nil, str("route", "/secret"))))

	top := get[TopField](e, p, "/logs/top?field=route")
	var sum, bucketSum int64
	for _, v := range top.Values {
		sum += v.Count
		if v.Value != nil && *v.Value == "/secret" {
			t.Errorf("other org's value %v", top.Values)
		}
	}
	for _, b := range top.Buckets {
		bucketSum += b.Other
		for _, n := range b.Counts {
			bucketSum += n
		}
	}
	if top.Total != 16 || len(top.Values) != topN || sum+top.Other != 16 || bucketSum != 16 || top.Values[0].Count != 2 || len(top.Buckets) < 60 {
		t.Errorf("top %+v", top)
	}
	sev := get[TopField](e, p, "/logs/top?field=severity&q=route:*")
	if sev.Total != 15 || len(sev.Values) != 1 || *sev.Values[0].Value != "info" {
		t.Errorf("severity %+v", sev)
	}
	if got := get[TopField](e, p, "/logs/top?field=nope"); got.Total != 16 || len(got.Values) != 1 || got.Values[0].Value != nil {
		t.Errorf("missing field %+v", got)
	}

	e.export("/v1/traces", key, spansOfRes("api", "prod",
		span(randID(16), nil, "GET /a", tracepb.Span_SPAN_KIND_SERVER, t0, time.Millisecond, true),
		span(randID(16), nil, "GET /b", tracepb.Span_SPAN_KIND_SERVER, t0, 5*time.Millisecond, false)))
	if s := get[TopField](e, p, "/spans/top?field=status"); s.Total != 2 || len(s.Values) != 2 {
		t.Errorf("span status %+v", s)
	}
	if s := get[TopField](e, p, "/spans/top?field=name&minDuration=2"); s.Total != 1 || *s.Values[0].Value != "GET /b" {
		t.Errorf("span name %+v", s)
	}
	for _, bad := range []string{"/logs/top", "/logs/top?field=a%20b", "/logs/top?field=" + strings.Repeat("a", 201), "/spans/top?field=x&status=maybe", "/spans/top?field=1x"} {
		if code, _, _ := e.do("GET", p.api(bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code, _, _ := e.do("GET", other.api("/logs/top?field=route"), map[string]string{"X-Test-User": p.owner}, nil); code != 404 {
		t.Errorf("other org: %d", code)
	}
}

// The org-wide list reads each project in index order and merges them (newestLogsSQL): pages
// across projects keep the global order, the cursor neither skips nor repeats a record.
func TestLogListMergesProjects(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	q := proj{org: p.org, slug: "api", owner: p.owner}
	e.post("/api/v1/orgs/"+p.org+"/projects", p.owner, map[string]string{"name": "API", "slug": q.slug})
	base := time.Now().Add(-time.Minute)
	var want []string
	for i := range 7 {
		k, at := p, base.Add(time.Duration(i)*time.Second)
		if i%3 == 0 {
			k = q
		}
		body := fmt.Sprintf("log %d", i)
		e.export("/v1/logs", e.key(k, "observe"), logsOf("svc", "prod", logRecord(at, 9, body, nil)))
		want = append([]string{body}, want...)
	}
	var got []string
	path := "/api/v1/orgs/" + p.org + "/observe/logs?limit=2"
	for page := 0; page < 10; page++ {
		code, _, b := e.do("GET", path, map[string]string{"X-Test-User": p.owner}, nil)
		if code != 200 {
			t.Fatalf("page %d: %d %s", page, code, b)
		}
		var lp logPage
		if err := json.Unmarshal(b, &lp); err != nil {
			t.Fatal(err)
		}
		for _, l := range lp.Logs {
			got = append(got, l.Body)
		}
		if lp.NextCursor == nil {
			break
		}
		path = "/api/v1/orgs/" + p.org + "/observe/logs?limit=2&cursor=" + *lp.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
