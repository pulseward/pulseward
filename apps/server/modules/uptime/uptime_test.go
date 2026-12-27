// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// These tests run the module through the real platform (tenancy, router, permission checks)
// against the test database. Checks reach local test servers through the private opt-in.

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
	last    kernel.AuditEvent
}

func (a *recAudit) Record(_ context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.actions = append(a.actions, e.Action)
	a.last = e
}

// fakeNotify records notifications; channel "bad" is unknown.
type fakeNotify struct {
	mu       sync.Mutex
	sent     []kernel.Notification
	channels [][]string
	imported []string
}

func (f *fakeNotify) Notify(_ context.Context, _ kernel.Org, ids []string, n kernel.Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, n)
	f.channels = append(f.channels, ids)
	return nil
}

func (f *fakeNotify) ValidChannels(_ context.Context, _ kernel.Org, ids []string) ([]string, error) {
	var bad []string
	for _, id := range ids {
		if id == "bad" {
			bad = append(bad, id)
		}
	}
	return bad, nil
}

// ImportWebhook implements kernel.ChannelImporter: it records "type name url" and returns a fake ID.
func (f *fakeNotify) ImportWebhook(_ context.Context, _ kernel.Org, name, typ, url string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imported = append(f.imported, typ+" "+name+" "+url)
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", len(f.imported)), nil
}

func (f *fakeNotify) events() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range f.sent {
		out = append(out, n.Event)
	}
	return strings.Join(out, " ")
}

type env struct {
	t     *testing.T
	h     http.Handler
	pool  *pgxpool.Pool
	ten   *tenancy.Module
	mod   *Module
	audit *recAudit
	notes *fakeNotify
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := dbtest.URL(t)
	t.Setenv("PULSEWARD_SECRET_KEY", "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example")
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud := &recAudit{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})), Audit: aud, Notify: &fakeNotify{}, Mail: &fakeMail{}}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	mod := New(deps)
	mod.checks = newChecker(true, mod.sealer)
	mod.SetCore(au, ten)
	// core/notify's permission, checked by the Kuma import before it creates channels.
	if err := p.Perms.Add("notify", []kernel.Permission{{Key: "notify.channels.manage", Label: "Manage channels", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin}}); err != nil {
		t.Fatal(err)
	}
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
	// The test database is shared and disposable: monitors of earlier runs would compete for the
	// scheduler's slots.
	if _, err := pool.Exec(ctx, `DELETE FROM uptime.monitors`); err != nil {
		t.Fatal(err)
	}
	mod.housekeep(ctx)
	return &env{t: t, h: mux, pool: pool, ten: ten, mod: mod, audit: aud, notes: deps.Notify.(*fakeNotify)}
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
	e.mod.lastClaim = time.Now() // not the first round after an outage
	if err := e.mod.dispatch(ctx); err != nil {
		e.t.Fatal(err)
	}
	e.mod.wg.Wait()
}

func (e *env) monitorStatus(id string) (status string, open int) {
	e.t.Helper()
	_ = e.pool.QueryRow(context.Background(), `SELECT status, (SELECT count(*) FROM uptime.incidents WHERE monitor_id = $1 AND resolved_at IS NULL)
		FROM uptime.monitors WHERE id = $1`, id).Scan(&status, &open)
	return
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
	// Alert rule: unknown channels are refused next to the field.
	code, body := e.do("PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1", "bad"}, "onDegraded": true, "onRecovery": true, "remindMinutes": 5})
	if code != 422 || !strings.Contains(string(body), "channelIds") {
		t.Fatalf("unknown channel: %d %s", code, body)
	}
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1"}, "onDegraded": true, "onRecovery": true, "remindMinutes": 5})
	e.must(202, "POST", p.projectAPI("/alerts/test"), p.owner, map[string]any{"channelIds": []string{"c1"}})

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
	if s, open := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("after ok check: %s open=%d", s, open)
	}
	healthy.Store(false) // keyword mismatch
	e.tick(id)
	if s, open := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("first failure is tolerated (retries 1): %s open=%d", s, open)
	}
	e.tick(id)
	s, open := e.monitorStatus(id)
	if s != "down" || open != 1 || e.notes.events() != "test monitor.down" {
		t.Fatalf("after second failure: %s open=%d notes=%s", s, open, e.notes.events())
	}
	n := e.notes.sent[1]
	if !strings.HasPrefix(n.Body, `Keyword "all good" not found in the response`) || n.URL != "https://pw.example/"+p.org+"/uptime/monitors/"+id+"?project=web" || n.Project.ID != p.id {
		t.Fatalf("notification: %+v", n)
	}

	// Reminder once the last alert is older than remindMinutes; a second run adds nothing.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.incidents SET started_at = now() - interval '7 minutes', notified_at = now() - interval '6 minutes',
		last_notified_at = now() - interval '6 minutes' WHERE monitor_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.mod.housekeep(t.Context())
	e.mod.housekeep(t.Context())
	if e.notes.events() != "test monitor.down monitor.down" || e.notes.sent[2].Data["reminder"] != true {
		t.Fatalf("reminders: %s", e.notes.events())
	}

	healthy.Store(true)
	e.tick(id)
	s, open = e.monitorStatus(id)
	if s != "up" || open != 0 || !strings.HasSuffix(e.notes.events(), "monitor.up") {
		t.Fatalf("after recovery: %s open=%d notes=%s", s, open, e.notes.events())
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
	before := e.notes.events()
	e.mod.housekeep(t.Context())
	if s, open := e.monitorStatus(id); s != "down" || open != 1 || e.notes.events() != before {
		t.Fatalf("in maintenance: %s open=%d notes=%s", s, open, e.notes.events())
	}

	// Stats, results, chart.
	got := e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)
	st := got["stats"].(map[string]any)
	if up := st["uptime"].(map[string]any)["24h"].(float64); st["checks"].(float64) != 6 || up < 66.6 || up > 66.7 { // 2 passed, 2 tolerated (pending), 2 down
		t.Fatalf("stats: %v", st)
	}
	res := e.must(200, "GET", p.api("/monitors/"+id+"/results?status=down"), p.owner, nil)["results"].([]any)
	if len(res) != 2 {
		t.Fatalf("down results: %d", len(res))
	}
	if res := e.must(200, "GET", p.api("/monitors/"+id+"/results?status=problems"), p.owner, nil)["results"].([]any); len(res) != 4 {
		t.Fatalf("problem results (incl. pending): %d", len(res))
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
	var count int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.check_results WHERE monitor_id = $1`, id).Scan(&count)
	if count != 6 {
		t.Fatalf("paused monitor checked: %d results", count)
	}
	e.must(200, "POST", p.api("/monitors/"+id+"/resume"), p.owner, nil)
	e.must(204, "DELETE", p.api("/monitors/"+id), p.owner, nil)
	for _, a := range []string{"uptime.alert_rule.updated", "uptime.monitor.created", "uptime.maintenance.created",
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
	var due time.Time
	if err := e.pool.QueryRow(t.Context(), `UPDATE uptime.monitors SET next_check_at = now() - interval '1 second' WHERE id = $1 RETURNING next_check_at`, id).Scan(&due); err != nil {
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
	if leased || !next.Equal(due.Add(20*time.Second)) { // on the grid: the check's duration does not shift it
		t.Fatalf("after check: leased=%v next %s, want %s", leased, next, due.Add(20*time.Second))
	}
	// An expired lease (crashed worker) is claimed again; 30 s overdue it is logged as late and
	// leaves the grid (due + 20 s has passed), restarting from now.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET next_check_at = now() - interval '30 seconds', lease_until = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	deps := e.mod.deps
	deps.Log = slog.New(slog.NewTextHandler(&logs, nil))
	late := New(deps)
	late.checks = e.mod.checks
	_ = late.dispatch(t.Context())
	late.wg.Wait()
	if hits.Load() != 2 {
		t.Fatalf("expired lease not reclaimed: %d", hits.Load())
	}
	if !strings.Contains(logs.String(), "uptime checks started late") || !strings.Contains(logs.String(), "late=1") {
		t.Fatalf("no late warning: %s", logs.String())
	}
	_ = e.pool.QueryRow(t.Context(), `SELECT next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&next)
	if d := time.Until(next); d < 15*time.Second || d > 22*time.Second {
		t.Fatalf("off the grid: next in %s, want ~20s from now", d)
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
	if s, _ := e.monitorStatus(id); s != "up" || ms == nil || *ms < 20 || time.Until(next) < 59*time.Minute {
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
	if s, open := e.monitorStatus(id); s != "down" || open != 1 {
		t.Fatalf("missed: %s open=%d", s, open)
	}
	// A ping arriving while the deadline is evaluated wins (the deadline moved).
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET last_ping_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.must(200, "GET", push, "", nil)
	if s, open := e.monitorStatus(id); s != "up" || open != 0 {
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
	if s, _ := e.monitorStatus(id); s != "down" {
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

// A miss the retries tolerate is stored as pending: not down in uptime, bars or charts.
func TestToleratedMissIsPending(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Bot", "type": "heartbeat", "interval": 60, "retries": 2,
		"config": map[string]any{"graceSeconds": 300}})["monitor"].(map[string]any)
	id, push := mon["id"].(string), mon["pushPath"].(string)
	e.must(200, "GET", push, "", nil)
	e.tick(id)
	if s, open := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("tolerated miss: %s open=%d", s, open)
	}
	list := e.must(200, "GET", p.api("/monitors"), p.owner, nil)["monitors"].([]any)
	if beats := list[0].(map[string]any)["beats"].([]any); beats[len(beats)-1].(map[string]any)["s"] != "pending" {
		t.Fatalf("beats %v", beats)
	}
	got := e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)
	if up := got["stats"].(map[string]any)["uptime"].(map[string]any)["24h"]; up != 100.0 {
		t.Fatalf("uptime 24h %v", up)
	}
	var down, ups int
	_ = e.pool.QueryRow(t.Context(), `SELECT down, up FROM uptime.daily_stats WHERE monitor_id = $1`, id).Scan(&down, &ups)
	if down != 0 || ups != 2 {
		t.Fatalf("daily stats down=%d up=%d", down, ups)
	}
	e.tick(id)
	e.tick(id) // the third miss in a row is beyond the retries: down
	var statuses []int
	rows, _ := e.pool.Query(t.Context(), `SELECT status FROM uptime.check_results WHERE monitor_id = $1 ORDER BY checked_at`, id)
	statuses, _ = pgx.CollectRows(rows, pgx.RowTo[int])
	if s, _ := e.monitorStatus(id); s != "down" || fmt.Sprint(statuses) != "[1 3 3 0]" {
		t.Fatalf("after three misses: %s %v", s, statuses)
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
	e.must(404, "GET", p.projectAPI("/alerts"), member, nil) // admin setting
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
	for _, k := range []string{"project", "createdAt", "updatedAt", "posts", "subscribers"} {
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

func TestRetentionAndCleanup(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	p := e.project()
	id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "R", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["monitor"].(map[string]any)["id"].(string)
	old := day(time.Now()).AddDate(0, 0, -(e.mod.retention.Get() + 3))
	name := partition.Name("check_results", old)
	if _, err := e.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS uptime.`+name+` PARTITION OF uptime.check_results FOR VALUES FROM ('`+
		old.Format(time.RFC3339)+`') TO ('`+old.AddDate(0, 0, 1).Format(time.RFC3339)+`')`); err != nil {
		t.Fatal(err)
	}
	oldPing := func() {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.pings (monitor_id, kind, received_at) VALUES ($1, 'success', $2)`, id, old); err != nil {
			t.Fatal(err)
		}
	}
	pings := func() (n int) {
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM uptime.pings WHERE monitor_id = $1`, id).Scan(&n)
		return n
	}
	// The cleanup deletes run once per cleanupEvery, not on every round (newEnv ran one).
	oldPing()
	e.mod.housekeep(ctx)
	var exists bool
	_ = e.pool.QueryRow(ctx, `SELECT to_regclass('uptime.`+name+`') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Fatal("partition past retention not dropped")
	}
	_ = e.pool.QueryRow(ctx, `SELECT to_regclass('uptime.`+partition.Name("check_results", day(time.Now()).AddDate(0, 0, 2))+`') IS NOT NULL`).Scan(&exists)
	if !exists {
		t.Fatal("partition two days ahead missing")
	}
	if n := pings(); n != 1 {
		t.Fatalf("cleanup ran again within the hour: %d pings", n)
	}
	e.mod.cleanedAt = time.Now().Add(-cleanupEvery)
	e.mod.housekeep(ctx)
	if n := pings(); n != 0 {
		t.Fatalf("ping past retention kept after an hour: %d", n)
	}
}
