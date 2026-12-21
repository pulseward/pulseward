// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// notes records notifications; channels "c1" and "c2" exist.
type notes struct {
	mu   sync.Mutex
	sent []kernel.Notification
	orgs []kernel.Org
	ids  [][]string
}

func (n *notes) Notify(_ context.Context, org kernel.Org, ids []string, x kernel.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent, n.orgs, n.ids = append(n.sent, x), append(n.orgs, org), append(n.ids, ids)
	return nil
}

func (n *notes) ValidChannels(_ context.Context, _ kernel.Org, ids []string) ([]string, error) {
	var unknown []string
	for _, id := range ids {
		if id != "c1" && id != "c2" {
			unknown = append(unknown, id)
		}
	}
	return unknown, nil
}

func (n *notes) take() []kernel.Notification {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.sent
	n.sent = nil
	return out
}

func TestAlerts(t *testing.T) {
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example/")
	e := newEnv(t)
	n := &notes{}
	e.mod.deps.Notify = n
	p, other := e.project(), e.project()
	viewer := e.member(p, "viewer")
	key := e.key(p, "observe")
	// Rules of earlier runs in the shared test database must not fire here.
	if _, err := e.pool.Exec(context.Background(), `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, user string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": user, "Content-Type": "application/json"}, b)
		return code, out
	}
	rules := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	in := map[string]any{"name": "API errors", "enabled": true, "signal": "logs", "filters": "severity=error&service=api", "op": ">=", "threshold": 2,
		"windowMinutes": 5, "cooldownMinutes": 30, "channels": []string{"c1", "c1"}}
	if code, b := send("POST", rules, viewer, in); code != 404 {
		t.Errorf("viewer creates: %d %s", code, b)
	}
	for field, bad := range map[string]map[string]any{
		"op":       {"op": "!="},
		"channels": {"channels": []string{"c1", "nope"}},
		"filters":  {"filters": "severity=loud"},
		"agg":      {"signal": "spans", "agg": "median"},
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
	if code, b := send("POST", rules, p.owner, map[string]any{"name": "x", "signal": "logs", "op": ">", "windowMinutes": 5, "channels": []string{}}); code != 422 ||
		!strings.Contains(string(b), `"channels"`) {
		t.Errorf("no channels: %d %s", code, b)
	}
	code, b := send("POST", rules, p.owner, in)
	var created struct{ Rule AlertRule }
	_ = json.Unmarshal(b, &created)
	if code != 201 || strings.Join(created.Rule.Channels, ",") != "c1" {
		t.Fatalf("create: %d %s", code, b)
	}
	spanRule := map[string]any{"name": "Slow checkout", "enabled": true, "signal": "spans", "agg": "p95", "filters": "service=api", "op": ">", "threshold": 100,
		"windowMinutes": 5, "channels": []string{"c2"}}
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
	got := n.take()
	if len(got) != 2 {
		t.Fatalf("notifications %+v", got)
	}
	byTitle := map[string]kernel.Notification{}
	for _, x := range got {
		byTitle[x.Title] = x
	}
	logN, spanN := byTitle["Warning: API errors"], byTitle["Warning: Slow checkout"]
	if logN.Source != "observe" || logN.Event != "alert.firing" || logN.Severity != kernel.SeverityWarning || !strings.Contains(logN.Body, "logs count over 5 min = 2") ||
		logN.Project == nil || logN.Project.ID != p.id || logN.Data["value"] != 2.0 || logN.DedupKey != "observe.alert:"+created.Rule.ID ||
		!strings.HasPrefix(logN.URL, "https://pw.example/"+p.org+"/observe/logs?") || !strings.Contains(logN.URL, "project=web") {
		t.Errorf("log notification %+v", logN)
	}
	if spanN.Data["value"] != 300.0 {
		t.Errorf("span notification %+v", spanN)
	}
	for i, org := range n.orgs {
		if org.Slug != p.org || org.ID == "" || len(n.ids[i]) != 1 {
			t.Errorf("notified org %+v channels %v", org, n.ids[i])
		}
	}
	// Still firing within the cooldown: nothing; out of the window: resolved.
	if err := e.mod.evaluateDue(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 0 {
		t.Errorf("cooldown sent %+v", got)
	}
	if err := e.mod.evaluateDue(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// The log count resolves; the p95 rule has no data now and keeps firing (noData defaults to keep).
	if got := n.take(); len(got) != 1 || got[0].Event != "alert.resolved" || got[0].Severity != kernel.SeverityResolved {
		t.Errorf("resolved %+v", got)
	}
	var spanState, spanNoData string
	if err := e.pool.QueryRow(ctx, `SELECT state, no_data FROM observe.alert_rules WHERE project_id = $1 AND name = 'Slow checkout'`, p.id).Scan(&spanState, &spanNoData); err != nil ||
		spanState != "firing" || spanNoData != "keep" {
		t.Errorf("p95 rule without data: %s %s %v", spanState, spanNoData, err)
	}
	// Listing is org-wide; another org sees nothing.
	code, b = send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts", viewer, nil)
	if code != 200 || !strings.Contains(string(b), `"state":"ok"`) || !strings.Contains(string(b), `"project":"web"`) || !strings.Contains(string(b), `"channels":["c1"]`) {
		t.Errorf("list: %d %s", code, b)
	}
	if code, b := send("GET", "/api/v1/orgs/"+other.org+"/observe/alerts", other.owner, nil); code != 200 || strings.Contains(string(b), "API errors") {
		t.Errorf("other org: %d %s", code, b)
	}
	in["channels"] = []string{"c2"}
	if code, b := send("PUT", rules+"/"+created.Rule.ID, p.owner, in); code != 200 || !strings.Contains(string(b), `"channels":["c2"]`) {
		t.Errorf("update: %d %s", code, b)
	}
	if code, _ := send("DELETE", "/api/v1/orgs/"+other.org+"/projects/"+other.slug+"/observe/alerts/"+created.Rule.ID, other.owner, nil); code != 404 {
		t.Errorf("other org deletes: %d", code)
	}
	if code, b := send("POST", rules+"/"+created.Rule.ID+"/test", p.owner, nil); code != 200 {
		t.Errorf("test: %d %s", code, b)
	}
	if got := n.take(); len(got) != 1 || got[0].Event != "test" || got[0].Title != "Test alert: API errors" {
		t.Errorf("test notification %+v", got)
	}
	if code, _ := send("DELETE", rules+"/"+created.Rule.ID, p.owner, nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
}

func TestAlertTransition(t *testing.T) {
	now := time.Now()
	long, recent := now.Add(-time.Hour), now.Add(-time.Minute)
	one, six, ten := 1.0, 6.0, 10.0
	for _, c := range []struct {
		noData, state, level, firedLevel string
		fired                            *time.Time
		v                                *float64
		want, wantLevel, event           string
	}{
		{"ok", "firing", "warning", "warning", &recent, nil, "ok", "", "alert.resolved"},
		{"keep", "firing", "critical", "critical", &recent, nil, "firing", "critical", ""},
		{"keep", "ok", "", "", nil, nil, "ok", "", ""},
		{"keep", "error", "", "", nil, nil, "ok", "", ""},
		{"alert", "ok", "", "", nil, nil, "no_data", "", "alert.no_data"},
		{"alert", "no_data", "", "", &recent, nil, "no_data", "", ""},
		{"alert", "no_data", "", "", &long, nil, "no_data", "", "alert.no_data"},
		{"alert", "firing", "warning", "warning", &recent, nil, "no_data", "", "alert.no_data"},
		{"alert", "no_data", "", "", &recent, &one, "ok", "", "alert.resolved"},
		{"alert", "no_data", "", "", &recent, &six, "firing", "warning", "alert.firing"},
		{"ok", "ok", "", "", nil, &ten, "firing", "critical", "alert.firing"},
		{"keep", "firing", "warning", "warning", &recent, &six, "firing", "warning", ""},
		{"keep", "firing", "warning", "warning", &long, &six, "firing", "warning", "alert.firing"},
		// warning -> critical escalates within the cooldown; critical -> warning stays quiet.
		{"ok", "firing", "warning", "warning", &recent, &ten, "firing", "critical", "alert.escalated"},
		{"ok", "firing", "critical", "critical", &recent, &six, "firing", "warning", ""},
		// Back to critical after a dip within the cooldown: already notified at critical.
		{"ok", "firing", "warning", "critical", &recent, &ten, "firing", "critical", ""},
		{"ok", "firing", "warning", "critical", &long, &ten, "firing", "critical", "alert.firing"},
		{"ok", "ok", "", "", nil, &one, "ok", "", ""},
	} {
		w, crit := 5.0, 8.0
		r := AlertRule{NoData: c.noData, State: c.state, Level: c.level, FiredLevel: c.firedLevel, LastFiredAt: c.fired, Op: ">", Threshold: &w, Critical: &crit, CooldownMinutes: 30}
		if state, level, event, _ := transition(r, c.v, now); state != c.want || level != c.wantLevel || event != c.event {
			t.Errorf("%+v: %s %s %q", c, state, level, event)
		}
	}
	// A rule with only a critical level (below: lower is worse).
	crit := 2.0
	r := AlertRule{NoData: "ok", State: "ok", Op: "<", Critical: &crit, CooldownMinutes: 30}
	if state, level, event, _ := transition(r, &one, now); state != "firing" || level != "critical" || event != "alert.firing" {
		t.Errorf("critical only: %s %s %s", state, level, event)
	}
	m := &Module{}
	n := &notes{}
	m.deps.Notify = n
	if err := m.notify(context.Background(), AlertRule{Name: "CPU", Signal: "metrics", Metric: "cpu", Agg: "avg", WindowMinutes: 5, NoData: "alert"}, "alert.no_data", "", "", nil, now); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 1 || got[0].Title != "No data: CPU" || got[0].Severity != kernel.SeverityWarning || got[0].Body != "cpu avg reported no data over the last 5 min" {
		t.Errorf("no data notification %+v", got)
	}
}
