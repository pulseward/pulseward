package observe

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// hooks receives webhook posts; the module's client sends every request there.
type hooks struct {
	mu     sync.Mutex
	bodies []string
	srv    *httptest.Server
}

func newHooks(t *testing.T) *hooks {
	h := &hooks{}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, r.URL.Path+" "+string(b))
		h.mu.Unlock()
	}))
	t.Cleanup(h.srv.Close)
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example/")
	prev := newAlertClient
	newAlertClient = func() *http.Client {
		addr := h.srv.Listener.Addr().String()
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server, any host name
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}}}
	}
	t.Cleanup(func() { newAlertClient = prev })
	return h
}

func (h *hooks) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.bodies
	h.bodies = nil
	return out
}

func TestAlerts(t *testing.T) {
	h := newHooks(t)
	e := newEnv(t)
	p, other := e.project(), e.project()
	viewer := e.member(p, "viewer")
	key := e.key(p, "observe")
	// Rules of earlier runs in the shared test database must not fire here.
	if _, err := e.pool.Exec(context.Background(), `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	_, _ = e.pool.Exec(context.Background(), `UPDATE observe.alert_deliveries SET status = 'failed' WHERE status = 'pending'`)
	send := func(method, path, user string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": user, "Content-Type": "application/json"}, b)
		return code, out
	}
	rules := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	in := map[string]any{"name": "API errors", "enabled": true, "signal": "logs", "filters": "severity=error&service=api", "op": ">=", "threshold": 2,
		"windowMinutes": 5, "cooldownMinutes": 30, "targets": []map[string]string{{"type": "slack", "url": "https://hooks.example.com/services/T/B/secret"}}}
	if code, b := send("POST", rules, viewer, in); code != 404 {
		t.Errorf("viewer creates: %d %s", code, b)
	}
	for field, bad := range map[string]map[string]any{
		"op":        {"op": "!="},
		"targets.0": {"targets": []map[string]string{{"type": "slack", "url": "http://127.0.0.1/x"}}},
		"filters":   {"filters": "severity=loud"},
		"agg":       {"signal": "spans", "agg": "median"},
	} {
		x := map[string]any{}
		for k, v := range in {
			x[k] = v
		}
		for k, v := range bad {
			x[k] = v
		}
		if code, b := send("POST", rules, p.owner, x); code != 422 || !strings.Contains(string(b), `"`+field+`"`) {
			t.Errorf("invalid %s: %d %s", field, code, b)
		}
	}
	code, b := send("POST", rules, p.owner, in)
	var created struct{ Rule AlertRule }
	_ = json.Unmarshal(b, &created)
	if code != 201 || strings.Contains(string(b), "secret") || created.Rule.Targets[0].Host != "hooks.example.com" {
		t.Fatalf("create: %d %s", code, b)
	}
	spanRule := map[string]any{"name": "Slow checkout", "enabled": true, "signal": "spans", "agg": "p95", "filters": "service=api", "op": ">", "threshold": 100,
		"windowMinutes": 5, "targets": []map[string]string{{"type": "generic", "url": "https://hooks.example.com/generic"}}}
	if code, b := send("POST", rules, p.owner, spanRule); code != 201 {
		t.Fatalf("span rule: %d %s", code, b)
	}

	now := time.Now()
	e.export("/v1/logs", key, logsOf("api", "prod", logRecord(now.Add(-time.Minute), 17, "boom 1", nil), logRecord(now.Add(-time.Minute), 17, "boom 2", nil),
		logRecord(now.Add(-time.Minute), 9, "fine", nil)))
	e.export("/v1/traces", key, spansOfRes("api", "prod", span(randID(16), nil, "POST /checkout", tracepb.Span_SPAN_KIND_SERVER, now.Add(-time.Minute), 300*time.Millisecond, false)))
	ctx := context.Background()
	if err := e.mod.evaluateDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	got := h.take()
	if len(got) != 2 {
		var st, le string
		_ = e.pool.QueryRow(ctx, "SELECT state, last_error FROM observe.alert_rules WHERE id = $1", created.Rule.ID).Scan(&st, &le)
		rows, _ := e.pool.Query(ctx, "SELECT status || ' ' || last_error FROM observe.alert_deliveries WHERE project_id = $1", p.id)
		for rows.Next() {
			var x string
			_ = rows.Scan(&x)
			t.Log(x)
		}
		t.Fatalf("deliveries %q (state %s %s)", got, st, le)
	}
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "/services/T/B/secret ") || !strings.Contains(joined, "Alert firing: API errors (web)") ||
		!strings.Contains(joined, "logs count over 5 min = 2") || !strings.Contains(joined, `"event":"observe.alert.firing"`) ||
		!strings.Contains(joined, `"value":300`) || !strings.Contains(joined, "https://pw.example/"+p.org+"/web/observe/traces?") {
		t.Errorf("payloads %q", got)
	}
	// Still firing within the cooldown: nothing; a minute later out of the window: resolved.
	if err := e.mod.evaluateDue(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	_ = e.mod.deliverDue(ctx)
	if got := h.take(); len(got) != 0 {
		t.Errorf("cooldown sent %q", got)
	}
	if err := e.mod.evaluateDue(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	_ = e.mod.deliverDue(ctx)
	if got := strings.Join(h.take(), "\n"); strings.Count(got, "resolved") != 2 {
		t.Errorf("resolved %q", got)
	}
	// Listing is org-wide and never shows URLs; another org sees nothing; deliveries are listed.
	code, b = send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts", viewer, nil)
	if code != 200 || strings.Contains(string(b), "secret") || !strings.Contains(string(b), `"state":"ok"`) || !strings.Contains(string(b), `"project":"web"`) {
		t.Errorf("list: %d %s", code, b)
	}
	if code, b := send("GET", "/api/v1/orgs/"+other.org+"/observe/alerts", other.owner, nil); code != 200 || strings.Contains(string(b), "API errors") {
		t.Errorf("other org: %d %s", code, b)
	}
	if code, b := send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts/"+created.Rule.ID+"/deliveries", viewer, nil); code != 200 || strings.Count(string(b), `"status":"sent"`) != 2 {
		t.Errorf("deliveries: %d %s", code, b)
	}
	// Updating keeps the stored URL by target id; another org cannot touch the rule.
	in["targets"] = []map[string]string{{"id": created.Rule.Targets[0].ID, "type": "discord"}}
	if code, b := send("PUT", rules+"/"+created.Rule.ID, p.owner, in); code != 200 || !strings.Contains(string(b), `"type":"discord"`) {
		t.Errorf("update: %d %s", code, b)
	}
	if code, _ := send("DELETE", "/api/v1/orgs/"+other.org+"/projects/"+other.slug+"/observe/alerts/"+created.Rule.ID, other.owner, nil); code != 404 {
		t.Errorf("other org deletes: %d", code)
	}
	if code, b := send("POST", rules+"/"+created.Rule.ID+"/test", p.owner, nil); code != 200 {
		t.Errorf("test: %d %s", code, b)
	}
	_ = e.mod.deliverDue(ctx)
	if got := strings.Join(h.take(), "\n"); !strings.Contains(got, "Test alert: API errors") {
		t.Errorf("test delivery %q", got)
	}
	if code, _ := send("DELETE", rules+"/"+created.Rule.ID, p.owner, nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
}
