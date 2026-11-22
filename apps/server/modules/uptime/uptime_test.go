package uptime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a31labs/pulseward/apps/server/core/auth"
	"github.com/a31labs/pulseward/apps/server/core/tenancy"
	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// These tests run the module through the real platform (tenancy, router, permission checks)
// against TEST_DATABASE_URL. Checks reach local test servers through the private opt-in.

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
}

type recAudit struct {
	mu      sync.Mutex
	actions []string
}

func (a *recAudit) Record(_ context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.actions = append(a.actions, e.Action)
}

type env struct {
	t     *testing.T
	h     http.Handler
	pool  *pgxpool.Pool
	ten   *tenancy.Module
	mod   *Module
	audit *recAudit
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("PULSEWARD_SECRET_KEY", "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example")
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud := &recAudit{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})), Audit: aud}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	mod := New(deps)
	mod.checks = newChecker(true, mod.sealer)
	mod.alerts = safehttp.New(safehttp.Options{AllowPrivate: true})
	if err := p.Add(au, ten, mod); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	mod.housekeep(ctx)
	return &env{t: t, h: mux, pool: pool, ten: ten, mod: mod, audit: aud}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) do(method, path, user string, body any) (int, []byte) {
	e.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Requested-With", "pulseward")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (e *env) must(want int, method, path, user string, body any) map[string]any {
	e.t.Helper()
	code, b := e.do(method, path, user, body)
	if code != want {
		e.t.Fatalf("%s %s: %d %s", method, path, code, b)
	}
	var v map[string]any
	_ = json.Unmarshal(b, &v)
	return v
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

type proj struct{ org, slug, id, owner string }

func (p proj) api(path string) string { return "/api/v1/orgs/" + p.org + "/uptime" + path }
func (p proj) projectAPI(path string) string {
	return "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/uptime" + path
}

func (e *env) project() proj {
	e.t.Helper()
	p := proj{org: "u-" + uniq(), slug: "web", owner: e.user()}
	e.must(201, "POST", "/api/v1/orgs", p.owner, map[string]string{"name": "Org", "slug": p.org})
	e.must(201, "POST", "/api/v1/orgs/"+p.org+"/projects", p.owner, map[string]string{"name": "Web", "slug": p.slug})
	o, _ := e.ten.Org(context.Background(), p.org)
	kp, _ := e.ten.Project(context.Background(), o, p.slug)
	p.id = kp.ID
	return p
}

// member adds a user with role to p's org through an invitation-free direct insert.
func (e *env) member(p proj, role string) string {
	e.t.Helper()
	u := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
		SELECT id, $2, $3 FROM tenancy.organizations WHERE slug = $1`, p.org, u, role); err != nil {
		e.t.Fatal(err)
	}
	return u
}

// tick makes monitor id due, runs one scheduler round and waits for its checks.
func (e *env) tick(id string) {
	e.t.Helper()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		e.t.Fatal(err)
	}
	if err := e.mod.dispatch(ctx); err != nil {
		e.t.Fatal(err)
	}
	e.mod.wg.Wait()
}

func (e *env) monitorStatus(id string) (status string, open int, deliveries map[string]int) {
	e.t.Helper()
	ctx := context.Background()
	_ = e.pool.QueryRow(ctx, `SELECT status, (SELECT count(*) FROM uptime.incidents WHERE monitor_id = $1 AND resolved_at IS NULL)
		FROM uptime.monitors WHERE id = $1`, id).Scan(&status, &open)
	deliveries = map[string]int{}
	rows, _ := e.pool.Query(ctx, `SELECT event, count(*) FROM uptime.alert_deliveries WHERE monitor_id = $1 GROUP BY 1`, id)
	for rows.Next() {
		var ev string
		var n int
		_ = rows.Scan(&ev, &n)
		deliveries[ev] = n
	}
	return
}

// receiver is a webhook endpoint that records alert bodies.
type receiver struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		r.mu.Lock()
		r.bodies = append(r.bodies, v)
		r.mu.Unlock()
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func TestMonitorLifecycleIncidentsAndAlerts(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	var healthy atomic.Bool
	healthy.Store(true)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy.Load() {
			_, _ = w.Write([]byte("status: all good"))
		} else {
			_, _ = w.Write([]byte("status: maintenance mode"))
		}
	}))
	defer target.Close()
	rcv := newReceiver(t)

	// The channel URL points at loopback: the API keeps refusing it (webhooks have no private opt-in),
	// so the test stores it directly.
	code, body := e.do("POST", p.projectAPI("/alerts/channels"), p.owner, map[string]any{"name": "Hook", "type": "generic", "url": rcv.srv.URL, "enabled": true})
	if code != 422 || !strings.Contains(string(body), "public address") {
		t.Fatalf("loopback webhook accepted: %d %s", code, body)
	}
	ch := e.must(201, "POST", p.projectAPI("/alerts/channels"), p.owner, map[string]any{"name": "Hook", "type": "generic",
		"url": "https://hooks.example/x", "enabled": true, "remindMinutes": 5})["channel"].(map[string]any)
	sealed, _ := e.mod.sealer.Seal(rcv.srv.URL)
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.alert_channels SET url = $2 WHERE id = $1`, ch["id"], sealed); err != nil {
		t.Fatal(err)
	}

	// Validation next to the fields.
	code, body = e.do("POST", p.api("/monitors"), p.owner, map[string]any{"name": "", "type": "http", "interval": 5,
		"config": map[string]any{"url": "ftp://x", "statusCodes": []string{"99"}}})
	for _, f := range []string{`"name"`, `"interval"`, `"config.url"`, `"config.statusCodes"`} {
		if code != 422 || !strings.Contains(string(body), f) {
			t.Fatalf("validation: %d %s (want %s)", code, body, f)
		}
	}

	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Site", "type": "http", "interval": 30, "timeout": 5,
		"retries": 1, "config": map[string]any{"url": target.URL, "keyword": "all good",
			"headers": []map[string]string{{"name": "X-Token", "value": "secret-value"}}}})["monitor"].(map[string]any)
	id := mon["id"].(string)
	if mon["project"] != "web" || strings.Contains(string(mustJSON(mon)), "secret-value") {
		t.Fatalf("monitor json: %v", mon)
	}

	e.tick(id)
	if s, open, _ := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("after ok check: %s open=%d", s, open)
	}
	healthy.Store(false) // keyword mismatch
	e.tick(id)
	if s, open, _ := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("first failure is tolerated (retries 1): %s open=%d", s, open)
	}
	e.tick(id)
	s, open, del := e.monitorStatus(id)
	if s != "down" || open != 1 || del["down"] != 1 {
		t.Fatalf("after second failure: %s open=%d deliveries=%v", s, open, del)
	}
	if err := e.mod.deliverDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(rcv.bodies) != 1 || rcv.bodies[0]["event"] != "monitor.down" ||
		rcv.bodies[0]["incident"].(map[string]any)["cause"] != `Keyword "all good" not found in the response` ||
		rcv.bodies[0]["monitor"].(map[string]any)["url"] != "https://pw.example/"+p.org+"/web/uptime/monitors/"+id {
		t.Fatalf("webhook: %v", rcv.bodies)
	}

	// Reminder once the last delivery to the channel is older than remindMinutes.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.alert_deliveries SET created_at = now() - interval '6 minutes' WHERE monitor_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.incidents SET started_at = now() - interval '7 minutes' WHERE monitor_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.mod.housekeep(t.Context())
	e.mod.housekeep(t.Context()) // a second run within the interval adds nothing
	if _, _, del := e.monitorStatus(id); del["reminder"] != 1 {
		t.Fatalf("reminders: %v", del)
	}

	healthy.Store(true)
	e.tick(id)
	s, open, del = e.monitorStatus(id)
	if s != "up" || open != 0 || del["up"] != 1 {
		t.Fatalf("after recovery: %s open=%d deliveries=%v", s, open, del)
	}
	inc := e.must(200, "GET", p.api("/incidents?monitor="+id), p.owner, nil)["incidents"].([]any)
	if len(inc) != 1 || inc[0].(map[string]any)["resolvedAt"] == nil {
		t.Fatalf("incidents: %v", inc)
	}
	detail := e.must(200, "GET", p.api("/incidents/"+inc[0].(map[string]any)["id"].(string)), p.owner, nil)
	types := ""
	for _, x := range detail["timeline"].([]any) {
		types += x.(map[string]any)["type"].(string) + " "
	}
	if !strings.HasPrefix(types, "started ") || !strings.Contains(types, "alert") || !strings.HasSuffix(types, "resolved ") {
		t.Fatalf("timeline: %s", types)
	}

	// Maintenance suppresses alerts but still records the incident.
	now := time.Now()
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Deploy",
		"startsAt": now.Add(-time.Minute), "endsAt": now.Add(time.Hour), "monitorIds": []string{id}})
	healthy.Store(false)
	e.tick(id)
	e.tick(id)
	if s, open, del := e.monitorStatus(id); s != "down" || open != 1 || del["down"] != 1 {
		t.Fatalf("in maintenance: %s open=%d deliveries=%v", s, open, del)
	}

	// Stats, results, chart.
	got := e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)
	st := got["stats"].(map[string]any)
	if up := st["uptime"].(map[string]any)["24h"].(float64); st["checks"].(float64) != 6 || up < 33.3 || up > 33.4 { // 2 of 6 passed
		t.Fatalf("stats: %v", st)
	}
	res := e.must(200, "GET", p.api("/monitors/"+id+"/results?status=down"), p.owner, nil)["results"].([]any)
	if len(res) != 4 {
		t.Fatalf("down results: %d", len(res))
	}
	if pts := e.must(200, "GET", p.api("/monitors/"+id+"/chart?range=7d"), p.owner, nil)["points"].([]any); len(pts) == 0 {
		t.Fatal("no chart points")
	}
	list := e.must(200, "GET", p.api("/monitors?status=down"), p.owner, nil)
	if c := list["counts"].(map[string]any); c["down"].(float64) != 1 || c["maintenance"].(float64) != 1 || len(list["monitors"].([]any)) != 1 {
		t.Fatalf("list: %v", list)
	}

	// Pause stops checks; resume and delete are audited.
	e.must(200, "POST", p.api("/monitors/"+id+"/pause"), p.owner, nil)
	e.tick(id)
	var n int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.check_results WHERE monitor_id = $1`, id).Scan(&n)
	if n != 6 {
		t.Fatalf("paused monitor checked: %d results", n)
	}
	e.must(200, "POST", p.api("/monitors/"+id+"/resume"), p.owner, nil)
	e.must(204, "DELETE", p.api("/monitors/"+id), p.owner, nil)
	for _, a := range []string{"uptime.alert_channel.created", "uptime.monitor.created", "uptime.maintenance.created",
		"uptime.monitor.paused", "uptime.monitor.resumed", "uptime.monitor.deleted"} {
		if !strings.Contains(strings.Join(e.audit.actions, " "), a) {
			t.Errorf("missing audit %s in %v", a, e.audit.actions)
		}
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestSchedulerLeasesWithoutOverlap(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	var hits, inflight, maxInflight atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
		n := inflight.Add(1)
		if n > maxInflight.Load() {
			maxInflight.Store(n)
		}
		time.Sleep(200 * time.Millisecond)
		inflight.Add(-1)
	}))
	defer target.Close()
	id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Slow", "type": "http", "interval": 20,
		"config": map[string]any{"url": target.URL}})["monitor"].(map[string]any)["id"].(string)
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET next_check_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	// Two "instances" claim at the same time, then again while the check runs.
	other := New(e.mod.deps)
	other.checks = e.mod.checks
	var wg sync.WaitGroup
	for _, m := range []*Module{e.mod, other, e.mod, other} {
		wg.Go(func() {
			if err := m.dispatch(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	e.mod.wg.Wait()
	other.wg.Wait()
	if hits.Load() != 1 || maxInflight.Load() != 1 {
		t.Fatalf("hits %d, max in flight %d", hits.Load(), maxInflight.Load())
	}
	var leased bool
	var next time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT lease_until IS NOT NULL, next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&leased, &next)
	if leased || time.Until(next) < 15*time.Second {
		t.Fatalf("after check: leased=%v next in %s", leased, time.Until(next))
	}
	// An expired lease (crashed worker) is claimed again.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET next_check_at = now(), lease_until = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_ = e.mod.dispatch(t.Context())
	e.mod.wg.Wait()
	if hits.Load() != 2 {
		t.Fatalf("expired lease not reclaimed: %d", hits.Load())
	}
}

func TestHeartbeats(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	code, body := e.do("POST", p.api("/monitors"), p.owner, map[string]any{"name": "Job", "type": "heartbeat", "config": map[string]any{"cron": "61 * * * *"}})
	if code != 422 || !strings.Contains(string(body), "config.cron") {
		t.Fatalf("bad cron: %d %s", code, body)
	}
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Nightly", "type": "heartbeat", "interval": 3600,
		"config": map[string]any{"graceSeconds": 60}})["monitor"].(map[string]any)
	id, push := mon["id"].(string), mon["pushPath"].(string)
	if !strings.HasPrefix(push, "/api/v1/uptime/heartbeat/") {
		t.Fatalf("push path %q", push)
	}
	e.must(404, "GET", "/api/v1/uptime/heartbeat/nope", "", nil)
	e.must(200, "POST", push+"/start", "", nil)
	time.Sleep(20 * time.Millisecond)
	e.must(200, "GET", push, "", nil)
	var ms *int
	var next time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT last_response_ms, next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&ms, &next)
	if s, _, _ := e.monitorStatus(id); s != "up" || ms == nil || *ms < 20 || time.Until(next) < 59*time.Minute {
		t.Fatalf("after ping: %s ms=%v next=%s", s, ms, next)
	}
	e.must(200, "GET", push, "", nil) // within a second: acknowledged, not recorded
	var n int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.check_results WHERE monitor_id = $1`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("results %d", n)
	}
	// Missed deadline.
	e.tick(id)
	if s, open, _ := e.monitorStatus(id); s != "down" || open != 1 {
		t.Fatalf("missed: %s open=%d", s, open)
	}
	// A ping arriving while the deadline is evaluated wins (the deadline moved).
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET last_ping_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.must(200, "GET", push, "", nil)
	if s, open, _ := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("recovered: %s open=%d", s, open)
	}

	// Ingest-key variant: only uptime ingest keys of the monitor's project.
	var key struct{ Secret string }
	_ = json.Unmarshal(mustJSON(e.must(201, "POST", "/api/v1/orgs/"+p.org+"/projects/web/keys", p.owner, map[string]string{"name": "k", "module": "uptime"})), &key)
	req := httptest.NewRequest("POST", "/ingest/uptime/v1/heartbeat/"+id+"/fail?key="+key.Secret, nil)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("ingest ping: %d %s", rec.Code, rec.Body)
	}
	if s, _, _ := e.monitorStatus(id); s != "down" {
		t.Fatalf("after /fail: %s", s)
	}
	other := e.project()
	otherID := e.must(201, "POST", other.api("/monitors"), other.owner, map[string]any{"name": "X", "type": "heartbeat", "interval": 3600})["monitor"].(map[string]any)["id"].(string)
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest("POST", "/ingest/uptime/v1/heartbeat/"+otherID+"?key="+key.Secret, nil))
	if rec.Code != 404 {
		t.Fatalf("other project's heartbeat with this key: %d", rec.Code)
	}
}

func TestPermissionsAndIsolation(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	other := e.project()
	id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Mine", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["monitor"].(map[string]any)["id"].(string)
	viewer, member := e.member(p, "viewer"), e.member(p, "member")

	e.must(200, "GET", p.api("/monitors/"+id), viewer, nil)
	e.must(404, "POST", p.api("/monitors"), viewer, map[string]any{"name": "x", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 1}})
	e.must(404, "DELETE", p.api("/monitors/"+id), viewer, nil)
	e.must(404, "GET", p.projectAPI("/alerts/channels"), member, nil) // admin setting
	e.must(404, "POST", p.api("/status-pages"), member, map[string]any{"project": "web", "slug": "x-" + uniq(), "title": "x"})
	e.must(200, "POST", p.api("/monitors/"+id+"/pause"), member, nil)

	// Another org's owner sees nothing of p.
	e.must(404, "GET", p.api("/monitors"), other.owner, nil)
	e.must(404, "GET", other.api("/monitors/"+id), other.owner, nil)
	e.must(404, "PUT", other.api("/monitors/"+id), other.owner, map[string]any{"name": "x", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 1}})
	if l := e.must(200, "GET", other.api("/monitors"), other.owner, nil)["monitors"].([]any); len(l) != 0 {
		t.Fatalf("other org lists %v", l)
	}
	// Monitors of another org cannot be put on a status page or in a maintenance window.
	code, _ := e.do("POST", other.api("/status-pages"), other.owner, map[string]any{"project": "web", "slug": "s-" + uniq(), "title": "S",
		"monitors": []map[string]string{{"monitorId": id, "displayName": "Stolen"}}})
	if code != 422 {
		t.Fatalf("foreign monitor on status page: %d", code)
	}
	code, _ = e.do("POST", other.api("/maintenance"), other.owner, map[string]any{"project": "web", "title": "M",
		"startsAt": time.Now(), "endsAt": time.Now().Add(time.Hour), "monitorIds": []string{id}})
	if code != 422 {
		t.Fatalf("foreign monitor in maintenance: %d", code)
	}
	// Private targets are refused without the opt-in.
	e.mod.checks.allowPrivate = false
	code, body := e.do("POST", p.api("/monitors"), p.owner, map[string]any{"name": "x", "type": "http", "config": map[string]any{"url": "http://127.0.0.1:8080/"}})
	if code != 422 || !strings.Contains(string(body), "config.url") {
		t.Fatalf("private target: %d %s", code, body)
	}
}

func TestPublicStatusPage(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	mk := func(name string) string {
		return e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": name, "type": "http",
			"config": map[string]any{"url": target.URL + "/internal-path"}})["monitor"].(map[string]any)["id"].(string)
	}
	shown, hidden := mk("db-primary-secret"), mk("Hidden one")
	e.tick(shown)
	slug := "acme-" + uniq()
	page := e.must(201, "POST", p.api("/status-pages"), p.owner, map[string]any{"project": "web", "slug": slug, "title": "Acme status",
		"logoUrl": "https://acme.example/logo.png", "monitors": []map[string]string{{"monitorId": shown, "displayName": "Website", "group": "Web"}}})["page"].(map[string]any)
	pid := page["id"].(string)
	e.must(404, "GET", "/api/v1/uptime/public/status-pages/"+slug, "", nil) // not published yet
	e.must(200, "GET", p.api("/status-pages/"+pid+"/preview"), p.owner, nil)
	page["published"] = true
	delete(page, "id")
	page["monitors"] = []map[string]string{{"monitorId": shown, "displayName": "Website", "group": "Web"}}
	for _, k := range []string{"project", "createdAt", "updatedAt", "posts"} {
		delete(page, k)
	}
	e.must(200, "PUT", p.api("/status-pages/"+pid), p.owner, page)
	e.must(201, "POST", p.api("/status-pages/"+pid+"/posts"), p.owner, map[string]any{"title": "Website errors", "impact": "major",
		"status": "investigating", "body": "Looking into it."})
	code, b := e.do("GET", "/api/v1/uptime/public/status-pages/"+slug, "", nil)
	if code != 200 {
		t.Fatalf("public: %d %s", code, b)
	}
	s := string(b)
	for _, leak := range []string{"db-primary-secret", "Hidden one", "internal-path", "127.0.0.1", "HTTP 500", shown, hidden, p.id, p.org} {
		if strings.Contains(s, leak) {
			t.Errorf("public page leaks %q: %s", leak, s)
		}
	}
	var pub publicPageJSON
	_ = json.Unmarshal(b, &pub)
	if pub.Status != "major_outage" || len(pub.Groups) != 1 || pub.Groups[0].Name != "Web" || pub.Groups[0].Monitors[0].Name != "Website" ||
		len(pub.Groups[0].Monitors[0].Days) != 90 || len(pub.Posts) != 1 || pub.Posts[0].Updates[0].Body != "Looking into it." {
		t.Fatalf("public page: %+v", pub)
	}
	code, _ = e.do("POST", p.api("/status-pages"), p.owner, map[string]any{"project": "web", "slug": slug, "title": "Dup"})
	if code != 422 {
		t.Fatalf("duplicate slug: %d", code)
	}
}

func TestRetentionAndRollups(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p := e.project()
	id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "R", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["monitor"].(map[string]any)["id"].(string)
	old := day(time.Now()).AddDate(0, 0, -(e.mod.retention + 3))
	name := partitionName(old)
	if _, err := e.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS uptime.`+name+` PARTITION OF uptime.check_results FOR VALUES FROM ('`+
		old.Format(time.RFC3339)+`') TO ('`+old.AddDate(0, 0, 1).Format(time.RFC3339)+`')`); err != nil {
		t.Fatal(err)
	}
	for i, ms := range []int{10, 20, 30, 40, 1000} {
		if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.check_results VALUES ($1, now() - make_interval(mins => $2), 1, $3, NULL)`, id, i+1, ms); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.daily_stats (monitor_id, day, up) VALUES ($1, (now() AT TIME ZONE 'UTC')::date, 5)`, id); err != nil {
		t.Fatal(err)
	}
	e.mod.housekeep(ctx)
	var exists bool
	_ = e.pool.QueryRow(ctx, `SELECT to_regclass('uptime.`+name+`') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Fatal("partition past retention not dropped")
	}
	_ = e.pool.QueryRow(ctx, `SELECT to_regclass('uptime.`+partitionName(day(time.Now()).AddDate(0, 0, 2))+`') IS NOT NULL`).Scan(&exists)
	if !exists {
		t.Fatal("partition two days ahead missing")
	}
	var p50, p95 int
	_ = e.pool.QueryRow(ctx, `SELECT p50_ms, p95_ms FROM uptime.daily_stats WHERE monitor_id = $1`, id).Scan(&p50, &p95)
	if p50 != 30 || p95 != 1000 {
		t.Fatalf("percentiles p50 %d p95 %d", p50, p95)
	}
}
