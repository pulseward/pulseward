package errors

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

func intp(n int) *int { return &n }

func TestAlertRuleMatch(t *testing.T) {
	freq := alertRule{FreqCount: intp(5), FreqMinutes: intp(10)}
	cases := []struct {
		name             string
		r                alertRule
		prev, env, level string
		want             string
	}{
		{"new", alertRule{OnNew: true}, "", "prod", "error", "new"},
		{"new off", alertRule{OnRegression: true}, "", "prod", "error", ""},
		{"regression", alertRule{OnRegression: true}, "resolved", "prod", "error", "regression"},
		{"unresolved is no regression", alertRule{OnRegression: true}, "unresolved", "prod", "error", ""},
		{"ignored never alerts", alertRule{OnNew: true, OnRegression: true, FreqCount: intp(1), FreqMinutes: intp(1)}, "ignored", "", "fatal", ""},
		{"frequency", freq, "unresolved", "", "error", "frequency"},
		{"frequency on a new issue", freq, "", "", "error", "frequency"},
		{"env matches", alertRule{OnNew: true, Environment: "prod"}, "", "prod", "error", "new"},
		{"env differs", alertRule{OnNew: true, Environment: "prod"}, "", "staging", "error", ""},
		{"level at minimum", alertRule{OnNew: true, MinLevel: "error"}, "", "", "error", "new"},
		{"level above", alertRule{OnNew: true, MinLevel: "error"}, "", "", "fatal", "new"},
		{"level below", alertRule{OnNew: true, MinLevel: "error"}, "", "", "warning", ""},
	}
	for _, c := range cases {
		if got := c.r.match(c.prev, c.env, c.level); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAlertBackoff(t *testing.T) {
	want := []time.Duration{30 * time.Second, 2 * time.Minute, 8 * time.Minute, 32 * time.Minute}
	for i, w := range want {
		if got := alertBackoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

var samplePayload = alertPayload{Event: "issue.new", Rule: "Prod errors", Project: "web", Org: "acme", Environment: "production",
	Issue: alertIssue{Number: 42, ShortID: "WEB-42", Title: "TypeError: a < b & c", Culprit: "app.js in run", Level: "error",
		Status: "unresolved", URL: "https://pw.example/acme/errors/issues/WEB-42", EventCount: 3,
		FirstSeen: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC), LastSeen: time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)}}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFormatAlert(t *testing.T) {
	b, err := formatAlert("generic", samplePayload)
	if err != nil {
		t.Fatal(err)
	}
	g := decode(t, b)
	iss := g["issue"].(map[string]any)
	if g["event"] != "issue.new" || g["project"] != "web" || g["org"] != "acme" || g["environment"] != "production" ||
		iss["shortId"] != "WEB-42" || iss["number"] != 42.0 || iss["url"] != samplePayload.Issue.URL || iss["eventCount"] != 3.0 ||
		iss["firstSeen"] != "2026-11-22T10:00:00Z" || iss["culprit"] != "app.js in run" || iss["status"] != "unresolved" || iss["level"] != "error" {
		t.Fatalf("generic: %s", b)
	}

	b, _ = formatAlert("slack", samplePayload)
	s := decode(t, b)
	blocks := s["blocks"].([]any)
	text := blocks[1].(map[string]any)["text"].(map[string]any)["text"].(string)
	if s["text"] == "" || !strings.Contains(text, "<https://pw.example/acme/errors/issues/WEB-42|WEB-42: TypeError: a &lt; b &amp; c>") {
		t.Fatalf("slack: %s", b)
	}

	b, _ = formatAlert("discord", samplePayload)
	d := decode(t, b)
	embed := d["embeds"].([]any)[0].(map[string]any)
	if embed["title"] != "WEB-42: TypeError: a < b & c" || embed["url"] != samplePayload.Issue.URL || len(embed["fields"].([]any)) != 3 ||
		embed["timestamp"] != "2026-11-22T11:00:00Z" {
		t.Fatalf("discord: %s", b)
	}

	b, _ = formatAlert("teams", samplePayload)
	tm := decode(t, b)
	att := tm["attachments"].([]any)[0].(map[string]any)
	card := att["content"].(map[string]any)
	if tm["type"] != "message" || att["contentType"] != "application/vnd.microsoft.card.adaptive" || card["type"] != "AdaptiveCard" ||
		card["actions"].([]any)[0].(map[string]any)["url"] != samplePayload.Issue.URL {
		t.Fatalf("teams: %s", b)
	}

	b, _ = formatAlert("googlechat", samplePayload)
	if gc := decode(t, b); !strings.Contains(gc["text"].(string), "<"+samplePayload.Issue.URL+"|WEB-42: TypeError: a &lt; b &amp; c>") {
		t.Fatalf("googlechat: %s", b)
	}

	// Event text cannot inject links, mentions or formatting.
	evil := samplePayload
	evil.Issue.Title = "[click](https://evil.example) <!channel> *bold*"
	b, _ = formatAlert("slack", evil)
	if strings.Contains(string(b), "<!channel>") {
		t.Errorf("slack: unescaped mention: %s", b)
	}
	if b, _ = formatAlert("googlechat", evil); strings.Contains(string(b), "<!channel>") {
		t.Errorf("googlechat: unescaped mention: %s", b)
	}
	b, _ = formatAlert("teams", evil)
	if strings.Contains(string(b), "[click](") || strings.Contains(string(b), "<!channel>") || !strings.Contains(string(b), `\\[click\\]`) {
		t.Errorf("teams: unescaped markdown: %s", b)
	}

	// Without PULSEWARD_BASE_URL there is no link, and no empty link either.
	p := samplePayload
	p.Issue.URL = ""
	for _, typ := range []string{"slack", "discord", "teams", "googlechat"} {
		b, _ := formatAlert(typ, p)
		if strings.Contains(string(b), `"url"`) || strings.Contains(string(b), "<|") {
			t.Errorf("%s without base URL: %s", typ, b)
		}
	}
	if _, err := formatAlert("email", p); err == nil {
		t.Error("unknown type accepted")
	}
}

// receiver is a TLS webhook endpoint answering with the queued status codes (then 200).
type receiver struct {
	mu     sync.Mutex
	codes  []int
	bodies [][]byte
	paths  []string
	srv    *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{}
	rc.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		defer rc.mu.Unlock()
		rc.bodies = append(rc.bodies, b)
		rc.paths = append(rc.paths, r.URL.Path)
		code := http.StatusOK
		if len(rc.codes) > 0 {
			code, rc.codes = rc.codes[0], rc.codes[1:]
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *receiver) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.bodies)
}

// newAlertEnv is newAPIEnv with a secret key, a base URL and a webhook client that sends every
// request to rc, whatever the host (httptest listens on loopback, which safehttp refuses).
func newAlertEnv(t *testing.T, rc *receiver) *apiEnv {
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example/")
	prev := newAlertClient
	newAlertClient = func() *http.Client {
		addr := rc.srv.Listener.Addr().String()
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server, any host name
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}}}
	}
	t.Cleanup(func() { newAlertClient = prev })
	return newAPIEnv(t)
}

// worker returns a module sharing e's database, to run the delivery worker by hand.
func (e *apiEnv) worker() *Module {
	return New(kernel.Deps{Pool: e.pool, Log: slog.New(slog.DiscardHandler), Audit: e.aud})
}

func (e *apiEnv) ingestKey(o apiOrg, project string) string {
	e.t.Helper()
	var r struct{ Secret string }
	_ = json.Unmarshal(e.want("POST", "/api/v1/orgs/"+o.slug+"/projects/"+project+"/keys", o.owner,
		map[string]string{"name": "k", "module": "errors"}, 201), &r)
	return r.Secret
}

func (e *apiEnv) ingest(key string, event map[string]any) {
	e.t.Helper()
	req := httptest.NewRequest("POST", envelopePath, bytes.NewReader(envelopeOf(event)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		e.t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
}

func (e *apiEnv) count(sql string, a ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, a...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

type ruleResp struct{ Rule ruleJSON }

func (e *apiEnv) createRule(o apiOrg, project string, body map[string]any) ruleJSON {
	e.t.Helper()
	var r ruleResp
	if err := json.Unmarshal(e.want("POST", o.base(project)+"/alerts/rules", o.owner, body, 201), &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Rule
}

func rule(name string, triggers map[string]any, url string) map[string]any {
	return map[string]any{"name": name, "enabled": true, "triggers": triggers,
		"targets": []any{map[string]any{"type": "generic", "url": url}}}
}

func TestAlertEnqueue(t *testing.T) {
	rc := newReceiver(t)
	e := newAlertEnv(t, rc)
	o := e.org("web")
	pid := o.projects["web"]
	key := e.ingestKey(o, "web")
	deliveries := func(trigger string) int {
		return e.count(`SELECT count(*) FROM errors.alert_deliveries WHERE project_id = $1 AND trigger = $2`, pid, trigger)
	}

	r := e.createRule(o, "web", rule("New and regressions", map[string]any{"newIssue": true, "regression": true},
		"https://hooks.example.com/x?token=s3cret"))
	if r.Targets[0].Host != "hooks.example.com" || r.CooldownMinutes != 30 {
		t.Fatalf("rule: %+v", r)
	}
	e.ingest(key, ev("TypeError", "boom", nil))
	if n := deliveries("new"); n != 1 {
		t.Fatalf("new: %d deliveries", n)
	}
	var payload alertPayload
	if err := e.pool.QueryRow(context.Background(), `SELECT payload FROM errors.alert_deliveries WHERE project_id = $1`, pid).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Event != "issue.new" || payload.Issue.URL != "https://pw.example/"+o.slug+"/errors/issues/WEB-1" ||
		payload.Issue.ShortID != "WEB-1" || payload.Rule != "New and regressions" || payload.Org != o.slug {
		t.Fatalf("payload: %+v", payload)
	}

	e.ingest(key, ev("TypeError", "boom", nil)) // same issue, not new
	if n := deliveries("new") + deliveries("regression"); n != 1 {
		t.Fatalf("repeat event: %d deliveries", n)
	}
	e.want("PATCH", o.base("web")+"/issues/1", o.owner, map[string]string{"status": "resolved"}, 200)
	e.ingest(key, ev("TypeError", "boom", nil))
	if n := deliveries("regression"); n != 1 {
		t.Fatalf("regression: %d deliveries", n)
	}
	e.want("PATCH", o.base("web")+"/issues/1", o.owner, map[string]string{"status": "ignored"}, 200)
	e.ingest(key, ev("TypeError", "boom", nil))
	if n := deliveries("regression") + deliveries("new"); n != 2 {
		t.Fatalf("ignored issue alerted: %d deliveries", n)
	}

	// A disabled rule fires nothing.
	body := rule("New and regressions", map[string]any{"newIssue": true}, "")
	body["enabled"] = false
	body["targets"] = []any{map[string]any{"id": r.Targets[0].ID, "type": "generic"}}
	e.want("PUT", o.base("web")+"/alerts/rules/"+r.ID, o.owner, body, 200)
	e.ingest(key, ev("RangeError", "other", nil))
	if n := deliveries("new"); n != 1 {
		t.Fatalf("disabled rule fired: %d", n)
	}
}

func TestAlertFrequencyCooldown(t *testing.T) {
	rc := newReceiver(t)
	e := newAlertEnv(t, rc)
	o := e.org("web")
	pid := o.projects["web"]
	key := e.ingestKey(o, "web")
	body := rule("Hot", map[string]any{"frequency": map[string]int{"count": 2, "minutes": 10}}, "https://hooks.example.com/f")
	body["filters"] = map[string]string{"environment": "production", "minLevel": "error"}
	body["cooldownMinutes"] = 30
	r := e.createRule(o, "web", body)
	fired := func() int {
		return e.count(`SELECT count(*) FROM errors.alert_deliveries WHERE project_id = $1 AND trigger = 'frequency'`, pid)
	}
	prod := map[string]any{"environment": "production"}
	e.ingest(key, ev("TypeError", "hot", prod))
	e.ingest(key, ev("TypeError", "hot", prod))
	e.ingest(key, ev("TypeError", "hot", map[string]any{"environment": "staging"})) // other env: not counted as a trigger
	e.ingest(key, ev("TypeError", "hot", map[string]any{"environment": "production", "level": "warning"}))
	if n := fired(); n != 0 {
		t.Fatalf("fired early or on a filtered event: %d", n)
	}
	e.ingest(key, ev("TypeError", "hot", prod)) // more than 2 in 10 minutes (4 events of the issue so far + this one)
	if n := fired(); n != 1 {
		t.Fatalf("frequency: %d deliveries", n)
	}
	e.ingest(key, ev("TypeError", "hot", prod))
	if n := fired(); n != 1 {
		t.Fatalf("cooldown ignored: %d deliveries", n)
	}
	e.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '31 minutes' WHERE rule_id = $1`, r.ID)
	e.ingest(key, ev("TypeError", "hot", prod))
	if n := fired(); n != 2 {
		t.Fatalf("after cooldown: %d deliveries", n)
	}
	// Old events do not count: a fresh issue with events outside the window stays quiet.
	e.ingest(key, ev("RangeError", "cold", prod))
	e.exec(`UPDATE errors.events SET timestamp = now() - interval '1 hour' WHERE project_id = $1`, pid)
	e.ingest(key, ev("RangeError", "cold", prod))
	e.ingest(key, ev("RangeError", "cold", prod))
	if n := fired(); n != 2 {
		t.Fatalf("events outside the window counted: %d deliveries", n)
	}
}

func TestAlertWorker(t *testing.T) {
	rc := newReceiver(t)
	e := newAlertEnv(t, rc)
	o := e.org("web")
	pid := o.projects["web"]
	key := e.ingestKey(o, "web")
	// Leftovers of other tests in the shared database must not reach this receiver.
	e.exec(`UPDATE errors.alert_deliveries SET status = 'failed' WHERE status = 'pending'`)
	e.createRule(o, "web", rule("All new", map[string]any{"newIssue": true}, "https://hooks.example.com/hook/s3cret"))
	w := e.worker()
	ctx := context.Background()
	type row struct {
		Status, LastError string
		Attempts          int
		Wait              time.Duration
	}
	state := func() row {
		var r row
		var secs float64
		if err := e.pool.QueryRow(ctx, `SELECT status, last_error, attempts, EXTRACT(EPOCH FROM next_attempt_at - now())::float8
			FROM errors.alert_deliveries WHERE project_id = $1 ORDER BY created_at DESC LIMIT 1`, pid).Scan(&r.Status, &r.LastError, &r.Attempts, &secs); err != nil {
			t.Fatal(err)
		}
		r.Wait = time.Duration(secs * float64(time.Second))
		return r
	}
	due := func() {
		e.exec(`UPDATE errors.alert_deliveries SET next_attempt_at = now() WHERE project_id = $1 AND status = 'pending'`, pid)
	}

	rc.codes = []int{500, 503}
	e.ingest(key, ev("TypeError", "w1", nil))
	if err := w.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	s := state()
	if s.Status != "pending" || s.Attempts != 1 || s.LastError != "HTTP 500" || s.Wait < 25*time.Second || s.Wait > 35*time.Second {
		t.Fatalf("after attempt 1: %+v", s)
	}
	if err := w.deliverDue(ctx); err != nil { // not due yet
		t.Fatal(err)
	}
	if rc.count() != 1 {
		t.Fatalf("sent before the backoff passed: %d", rc.count())
	}
	due()
	_ = w.deliverDue(ctx)
	if s = state(); s.Attempts != 2 || s.Wait < 110*time.Second || s.Wait > 130*time.Second {
		t.Fatalf("after attempt 2: %+v", s)
	}
	due()
	_ = w.deliverDue(ctx)
	if s = state(); s.Status != "sent" || s.Attempts != 3 || s.LastError != "" {
		t.Fatalf("after attempt 3: %+v", s)
	}
	var got alertPayload
	if err := json.Unmarshal(rc.bodies[2], &got); err != nil || got.Event != "issue.new" || got.Issue.Title == "" || rc.paths[2] != "/hook/s3cret" {
		t.Fatalf("delivered %s to %s", rc.bodies[2], rc.paths[2])
	}

	// Five failures in a row: failed for good.
	rc.codes = []int{500, 500, 500, 500, 500, 500}
	e.ingest(key, ev("RangeError", "w2", nil))
	for range 5 {
		due()
		_ = w.deliverDue(ctx)
	}
	if s = state(); s.Status != "failed" || s.Attempts != 5 || s.LastError != "HTTP 500" {
		t.Fatalf("after 5 failures: %+v", s)
	}
	due()
	_ = w.deliverDue(ctx)
	if rc.count() != 8 {
		t.Fatalf("%d requests, want 8 (3 + 5)", rc.count())
	}
}

func TestAlertAPI(t *testing.T) {
	rc := newReceiver(t)
	e := newAlertEnv(t, rc)
	o := e.org("web", "api")
	base := o.base("web") + "/alerts"
	good := rule("Prod", map[string]any{"newIssue": true}, "https://hooks.slack.com/services/T0/B0/s3cret")

	// Permission matrix: errors.settings.manage (admin) or nothing (404).
	viewer, member, admin, stranger := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember), e.member(o, kernel.RoleAdmin), e.user()
	for _, u := range []string{viewer, member, stranger} {
		e.want("GET", base+"/rules", u, nil, 404)
		e.want("POST", base+"/rules", u, good, 404)
		e.want("GET", base+"/deliveries", u, nil, 404)
		e.want("POST", base+"/test", u, map[string]any{"targets": good["targets"]}, 404)
	}
	e.want("GET", base+"/rules", "", nil, 401)
	var created ruleResp
	_ = json.Unmarshal(e.want("POST", base+"/rules", admin, good, 201), &created)
	r := created.Rule
	if r.Name != "Prod" || len(r.Targets) != 1 || r.Targets[0].Type != "generic" || r.Targets[0].Host != "hooks.slack.com" {
		t.Fatalf("created: %+v", r)
	}

	// The URL is sealed at rest and never returned or audited.
	list := e.want("GET", base+"/rules", admin, nil, 200)
	var stored string
	if err := e.pool.QueryRow(context.Background(), `SELECT targets::text FROM errors.alert_rules WHERE id = $1`, r.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	audit, _ := json.Marshal(e.aud.events)
	for what, s := range map[string]string{"list": string(list), "db": stored, "audit": string(audit)} {
		if strings.Contains(s, "s3cret") {
			t.Errorf("webhook secret in %s: %s", what, s)
		}
	}
	if !strings.Contains(string(audit), "errors.alert_rule.created") {
		t.Errorf("no audit: %s", audit)
	}

	// Validation.
	var apiErr struct{ Error kernel.APIError }
	_ = json.Unmarshal(e.want("POST", base+"/rules", admin, map[string]any{"name": " "}, 422), &apiErr)
	for _, f := range []string{"name", "triggers", "targets"} {
		if apiErr.Error.Fields[f] == "" {
			t.Errorf("no field error for %s: %+v", f, apiErr.Error.Fields)
		}
	}
	bad := map[string]any{"name": "x", "triggers": map[string]any{"frequency": map[string]int{"count": 0, "minutes": 2000}},
		"filters": map[string]string{"minLevel": "loud"}, "cooldownMinutes": -1,
		"targets": []any{
			map[string]any{"type": "email", "url": "https://example.com/"},
			map[string]any{"type": "generic", "url": "http://127.0.0.1:8080/"},
			map[string]any{"type": "generic", "url": "http://169.254.169.254/latest"},
			map[string]any{"type": "generic"},
			map[string]any{"type": "generic", "id": "nope", "url": "https://example.com"},
		}}
	apiErr.Error.Fields = nil
	_ = json.Unmarshal(e.want("POST", base+"/rules", admin, bad, 422), &apiErr)
	for _, f := range []string{"triggers.frequency.count", "triggers.frequency.minutes", "filters.minLevel", "cooldownMinutes",
		"targets.0.type", "targets.1.url", "targets.2.url", "targets.3.url", "targets.4.id"} {
		if apiErr.Error.Fields[f] == "" {
			t.Errorf("no field error for %s: %+v", f, apiErr.Error.Fields)
		}
	}
	e.want("POST", base+"/rules", admin, map[string]any{"name": "x", "bogus": 1}, 400)

	// Update keeps the stored URL when the target has no url, and can change its type.
	upd := rule("Prod renamed", map[string]any{"regression": true}, "")
	upd["targets"] = []any{map[string]any{"id": r.Targets[0].ID, "type": "slack"}, map[string]any{"type": "discord", "url": "https://discord.com/api/webhooks/1/x"}}
	var updated ruleResp
	_ = json.Unmarshal(e.want("PUT", base+"/rules/"+r.ID, admin, upd, 200), &updated)
	u := updated.Rule
	if u.Name != "Prod renamed" || len(u.Targets) != 2 || u.Targets[0].ID != r.Targets[0].ID || u.Targets[0].Type != "slack" ||
		u.Targets[0].Host != "hooks.slack.com" || u.Targets[1].Host != "discord.com" || u.Triggers.NewIssue || !u.Triggers.Regression {
		t.Fatalf("updated: %+v", u)
	}
	var sealed string
	_ = e.pool.QueryRow(context.Background(), `SELECT targets->0->>'url' FROM errors.alert_rules WHERE id = $1`, r.ID).Scan(&sealed)
	cfg := loadAlertConfig()
	if plain, err := cfg.open(sealed); err != nil || plain != "https://hooks.slack.com/services/T0/B0/s3cret" {
		t.Fatalf("kept URL: %q %v", plain, err)
	}

	// Send test: uses the stored URL of the saved target, records the delivery, reports failures.
	rc.codes = []int{200, 500}
	var tr struct{ Results []testResult }
	_ = json.Unmarshal(e.want("POST", base+"/test", admin, map[string]any{"ruleId": r.ID, "name": "Prod renamed", "targets": upd["targets"]}, 200), &tr)
	if len(tr.Results) != 2 || !tr.Results[0].OK || tr.Results[1].OK || tr.Results[1].Error != "HTTP 500" {
		t.Fatalf("test results: %+v", tr.Results)
	}
	if !strings.Contains(string(rc.bodies[0]), `"blocks"`) || rc.paths[0] != "/services/T0/B0/s3cret" || !strings.Contains(string(rc.bodies[1]), `"embeds"`) {
		t.Fatalf("test sent %s to %s", rc.bodies[0], rc.paths[0])
	}
	e.want("POST", base+"/test", admin, map[string]any{"targets": []any{map[string]any{"type": "generic", "url": "http://10.0.0.1/"}}}, 422)
	var dl struct{ Deliveries []deliveryJSON }
	_ = json.Unmarshal(e.want("GET", base+"/deliveries?rule="+r.ID, admin, nil, 200), &dl)
	if len(dl.Deliveries) != 2 || dl.Deliveries[0].Trigger != "test" || *dl.Deliveries[0].RuleName != "Prod renamed" {
		t.Fatalf("deliveries: %+v", dl.Deliveries)
	}
	if !strings.Contains(string(mustJSON(e.aud.events)), "errors.alert_rule.tested") {
		t.Error("test not audited")
	}

	// Tenant isolation: another project of the org and another org cannot reach the rule.
	other := e.org("web")
	for _, c := range []struct{ base, user string }{{o.base("api") + "/alerts", o.owner}, {other.base("web") + "/alerts", other.owner}} {
		e.want("PUT", c.base+"/rules/"+r.ID, c.user, upd, 404)
		e.want("DELETE", c.base+"/rules/"+r.ID, c.user, nil, 404)
		e.want("POST", c.base+"/test", c.user, map[string]any{"ruleId": r.ID, "targets": upd["targets"]}, 404)
		var rl struct{ Rules []ruleJSON }
		_ = json.Unmarshal(e.want("GET", c.base+"/rules", c.user, nil, 200), &rl)
		_ = json.Unmarshal(e.want("GET", c.base+"/deliveries", c.user, nil, 200), &dl)
		if len(rl.Rules) != 0 || len(dl.Deliveries) != 0 {
			t.Fatalf("%s sees %d rules, %d deliveries", c.base, len(rl.Rules), len(dl.Deliveries))
		}
	}
	e.want("PUT", base+"/rules/not-a-uuid", admin, upd, 404)

	e.want("DELETE", base+"/rules/"+r.ID, admin, nil, 204)
	e.want("DELETE", base+"/rules/"+r.ID, admin, nil, 404)
	if !strings.Contains(string(mustJSON(e.aud.events)), "errors.alert_rule.deleted") {
		t.Error("delete not audited")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
