// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// within fails the test instead of hanging when f does not return.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s: no answer after %s", what, d)
	}
}

func (e *env) rule(p proj, degraded bool) {
	e.t.Helper()
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1"}, "onDegraded": degraded, "onRecovery": true})
}

// statusServer is a local server answering with the current status code.
func statusServer(t *testing.T) (*atomic.Int32, string) {
	t.Helper()
	code := &atomic.Int32{}
	code.Store(200)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Millisecond) // over a maxResponseMs of 1
		w.WriteHeader(int(code.Load()))
	}))
	t.Cleanup(s.Close)
	return code, s.URL
}

func TestCronDaylightSaving(t *testing.T) {
	for _, tc := range []struct{ expr, zone, from, want string }{
		// Local times a spring change skips; at midnight in Santiago.
		{"0 3 14 3 *", "America/New_York", "2027-01-01T00:00:00Z", "2027-03-14T07:00:00Z"},
		{"30 2 * * *", "America/New_York", "2027-03-13T08:00:00Z", "2027-03-15T06:30:00Z"},
		{"0 12 * * *", "America/Santiago", "2026-09-05T18:00:00Z", "2026-09-06T15:00:00Z"},
		{"30 2 * * *", "Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z"},
		// 02:30 occurs twice on 25 October: once for a daily job, twice for an hourly one.
		{"30 2 * * *", "Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T00:30:00Z"},
		{"30 2 * * *", "Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
		{"30 * * * *", "Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-25T01:30:00Z"},
		{"30 9 * * *", "Asia/Kolkata", "2026-11-22T00:00:00Z", "2026-11-22T04:00:00Z"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		c, err := parseCron(tc.expr)
		if err != nil {
			t.Fatal(err)
		}
		from, _ := time.Parse(time.RFC3339, tc.from)
		within(t, 5*time.Second, tc.expr+" "+tc.zone, func() {
			if got := c.next(from.In(loc)).UTC().Format(time.RFC3339); got != tc.want {
				t.Errorf("%s in %s from %s: %s, want %s", tc.expr, tc.zone, tc.from, got, tc.want)
			}
		})
	}
	e := newEnv(t)
	p := e.project()
	viewer := e.member(p, "viewer")
	within(t, 5*time.Second, "GET /cron/next", func() {
		if code, b := e.do("GET", p.api("/cron/next?timezone=America/New_York&cron="+url.QueryEscape("0 3 14 3 *")), viewer, nil); code != 200 {
			t.Errorf("%d %s", code, b)
		}
	})
}

// An outage that starts in a maintenance window and outlasts it is alerted once, by the first check after it.
func TestAlertAfterMaintenance(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.rule(p, true)
	code, addr := statusServer(t)
	id := e.create(p, map[string]any{"name": "A", "type": "http", "config": map[string]any{"url": addr}})["id"].(string)
	e.tick(id)
	w := e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"title": "x", "mode": "manual", "active": true})["window"].(map[string]any)
	code.Store(500)
	e.tick(id)
	e.tick(id)
	if ev := e.notes.events(); ev != "" {
		t.Fatalf("alerted in the window: %s", ev)
	}
	e.must(204, "DELETE", p.api("/maintenance/"+w["id"].(string)), p.owner, nil)
	for range 3 {
		e.tick(id)
	}
	if ev := e.notes.events(); ev != "monitor.down" {
		t.Fatalf("after the window: %q", ev)
	}
	code.Store(200)
	e.tick(id)
	if ev := e.notes.events(); ev != "monitor.down monitor.up" {
		t.Fatalf("after recovery: %q", ev)
	}
}

// The recovery of an alerted outage is sent inside a maintenance window too, one that was never alerted stays silent.
func TestRecoveryInMaintenance(t *testing.T) {
	for _, to := range []string{"up", "degraded"} {
		t.Run(to, func(t *testing.T) {
			e := newEnv(t)
			p := e.project()
			e.rule(p, true)
			code, addr := statusServer(t)
			id := e.create(p, map[string]any{"name": "A", "type": "http", "config": map[string]any{"url": addr}})["id"].(string)
			e.tick(id)
			code.Store(500)
			e.tick(id)
			e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"title": "x", "mode": "manual", "active": true})
			if to == "degraded" {
				if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET config = config || '{"maxResponseMs": 1}' WHERE id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			code.Store(200)
			e.tick(id)
			if ev := e.notes.events(); ev != "monitor.down monitor.up" {
				t.Fatalf("recovered in the window: %q", ev)
			}
			code.Store(500)
			e.tick(id)
			code.Store(200)
			e.tick(id)
			if ev := e.notes.events(); ev != "monitor.down monitor.up" {
				t.Fatalf("an outage inside the window: %q", ev)
			}
		})
	}
}

func TestDownKeepsInterval(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	code, addr := statusServer(t)
	code.Store(500)
	id := e.create(p, map[string]any{"name": "A", "type": "http", "interval": 60, "config": map[string]any{"url": addr}})["id"].(string)
	for range 4 {
		e.tick(id)
	}
	var next float64
	_ = e.pool.QueryRow(t.Context(), `SELECT extract(epoch FROM next_check_at - now())::float8 FROM uptime.monitors WHERE id = $1`, id).Scan(&next)
	if next < 50 || next > 61 {
		t.Fatalf("next check of a down monitor in %.0f s, want its interval (60 s)", next)
	}
}

// A server that never ends its line is cut off, not buffered until the timeout.
func TestEndlessLine(t *testing.T) {
	port := lineServer(t, func(c net.Conn) {
		b := []byte(strings.Repeat("2", 64<<10))
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	})
	c := testChecker(t)
	conn, err := c.sealer.Seal(fmt.Sprintf("redis://127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"redis", "smtp"} {
		r := c.run(t.Context(), monitor{Type: typ, Timeout: 1, Config: config{Host: "127.0.0.1", Port: port, ConnectionString: conn}})
		if r.Status != resDown || !strings.Contains(r.Msg, "more than 256 KiB") {
			t.Errorf("%s: %d %q", typ, r.Status, r.Msg)
		}
	}
}

func TestDomainOfThisInstance(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	body := func(domain string) map[string]any {
		return map[string]any{"project": p.slug, "slug": "pg-" + uniq(), "title": "S", "published": true, "domain": domain}
	}
	// The host the request came to (httptest: example.com), although PULSEWARD_BASE_URL names another.
	if code, b := e.do("POST", p.api("/status-pages"), p.owner, body("example.com")); code != 422 || !strings.Contains(string(b), `"domain"`) {
		t.Fatalf("request host: %d %s", code, b)
	}
	saved := body("status-" + uniq() + ".example.com")
	pg := e.must(201, "POST", p.api("/status-pages"), p.owner, saved)["page"].(map[string]any)
	for _, own := range []string{"", "localhost", "127.0.0.1"} {
		e.mod.ownHost = own
		if code, b := e.do("POST", p.api("/status-pages"), p.owner, body("status-"+uniq()+".example.com")); code != 422 || !strings.Contains(string(b), "PULSEWARD_BASE_URL") {
			t.Fatalf("base URL host %q: %d %s", own, code, b)
		}
	}
	e.must(200, "PUT", p.api("/status-pages/"+pg["id"].(string)), p.owner, saved) // a domain saved earlier stays
}

// More due monitors than slots do not wait for the next tick.
func TestSchedulerBacklog(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	_, addr := statusServer(t)
	id := e.create(p, map[string]any{"name": "A", "type": "http", "interval": 3600, "config": map[string]any{"url": addr}})["id"].(string)
	const n = 10 * maxConcurrent
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO uptime.monitors (project_id, org_slug, project_slug, name, type, config, interval_s, timeout_s, org_id, next_check_at)
		SELECT project_id, org_slug, project_slug, 'm' || g, type, config, 3600, 10, org_id, now() FROM uptime.monitors, generate_series(2, $2::int) g WHERE id = $1`, id, n); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); e.mod.runScheduler(ctx) }()
	defer func() { cancel(); <-stopped; e.mod.wg.Wait() }()
	start := time.Now()
	for { // one claim per tick would need 9 s
		var left int
		if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.monitors WHERE next_check_at <= now()`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			break
		}
		if time.Since(start) > 7*time.Second {
			t.Fatalf("%d of %d monitors still due after 7 s", left, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestDayCountsAreCached(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	code, addr := statusServer(t)
	id := e.create(p, map[string]any{"name": "A", "type": "http", "config": map[string]any{"url": addr}})["id"].(string)
	uptime := func() any {
		return e.must(200, "GET", p.api("/monitors"), p.owner, nil)["monitors"].([]any)[0].(map[string]any)["uptime24h"]
	}
	e.tick(id)
	if u := uptime(); u != 100.0 {
		t.Fatalf("uptime %v", u)
	}
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO uptime.check_results (monitor_id, checked_at, status) VALUES ($1, now(), 0)`, id); err != nil {
		t.Fatal(err)
	}
	if u := uptime(); u != 100.0 {
		t.Fatalf("counted again on every request: %v", u)
	}
	code.Store(500)
	e.tick(id) // a status change counts anew: 1 of 3 passed
	if u, _ := uptime().(float64); u < 33 || u > 34 {
		t.Fatalf("after going down: %v", u)
	}
}

// With degraded alerts off, an alerted outage easing into degraded sends its recovery notice.
func TestRecoveryIntoMutedDegraded(t *testing.T) {
	for _, degraded := range []bool{false, true} {
		e := newEnv(t)
		p := e.project()
		e.rule(p, degraded)
		var mode atomic.Value
		mode.Store("up")
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch mode.Load() {
			case "down":
				w.WriteHeader(500)
			case "slow":
				time.Sleep(300 * time.Millisecond)
			}
		}))
		defer s.Close()
		id := e.create(p, map[string]any{"name": "A", "type": "http", "config": map[string]any{"url": s.URL, "maxResponseMs": 250}})["id"].(string)
		for _, m := range []string{"up", "down", "slow", "slow", "up"} {
			mode.Store(m)
			e.tick(id)
		}
		want := "monitor.down monitor.up"
		if degraded {
			want = "monitor.down monitor.degraded monitor.up"
		}
		if ev := e.notes.events(); ev != want {
			t.Errorf("onDegraded %v: %q, want %q", degraded, ev, want)
		}
	}
}

func TestChangeMonitorEditIsNoChange(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.rule(p, true)
	var text atomic.Value
	text.Store("hello\ntime=123\n")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, text.Load()) }))
	defer s.Close()
	body := map[string]any{"name": "A", "type": "change", "config": map[string]any{"url": s.URL}}
	id := e.create(p, body)["id"].(string)
	e.tick(id)
	body["config"] = map[string]any{"url": s.URL, "ignore": []string{`time=\d+`}}
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, body)
	e.tick(id)
	if ev := e.notes.events(); ev != "" {
		t.Fatalf("the edit alerted: %s", ev)
	}
	// Other settings keep the baseline: a real change is still found.
	body["name"] = "B"
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, body)
	text.Store("bye\n")
	e.tick(id)
	if ev := e.notes.events(); ev != "content.changed" {
		t.Fatalf("after a real change: %q", ev)
	}
}

// The result of a check that ran while its monitor was edited is dropped; the new settings are checked at once.
func TestEditDuringCheck(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	started, gate := make(chan struct{}, 1), make(chan struct{})
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { started <- struct{}{}; <-gate; w.WriteHeader(500) }))
	defer bad.Close()
	_, good := statusServer(t)
	body := map[string]any{"name": "A", "type": "http", "interval": 3600, "timeout": 30, "config": map[string]any{"url": bad.URL}}
	id := e.create(p, body)["id"].(string)
	if err := e.mod.dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-started
	body["config"] = map[string]any{"url": good}
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, body)
	close(gate)
	e.mod.wg.Wait()
	if s, open := e.monitorStatus(id); s != "pending" || open != 0 {
		t.Fatalf("old result recorded: %s open=%d", s, open)
	}
	if err := e.mod.dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.mod.wg.Wait()
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Fatalf("new settings not checked at once: %s", s)
	}
}

func TestRedirectDropsConfiguredHeaders(t *testing.T) {
	var got http.Header
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
	defer s.Close()
	c := testChecker(t)
	key, _ := c.sealer.Seal("secret-key")
	r := c.run(t.Context(), monitor{Type: "http", Timeout: 5, Config: config{URL: s.URL, FollowRedirects: true, Headers: []header{{"X-API-Key", key}}}})
	if r.Status != resUp || got == nil || got.Get("X-API-Key") != "" {
		t.Fatalf("status %d (%s), other origin got %q", r.Status, r.Msg, got.Get("X-API-Key"))
	}
}

func TestNestedGroups(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.rule(p, true)
	code, addr := statusServer(t)
	code.Store(500)
	top := e.create(p, map[string]any{"name": "Top", "type": "group"})["id"].(string)
	sub := e.create(p, map[string]any{"name": "Sub", "type": "group", "parentId": top})["id"].(string)
	id := e.create(p, map[string]any{"name": "A", "type": "http", "parentId": sub, "config": map[string]any{"url": addr}})["id"].(string)
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"title": "Planned", "mode": "manual", "active": true, "monitorIds": []string{top}})
	e.tick(id)
	if s, _ := e.monitorStatus(id); s != "down" || e.notes.events() != "" {
		t.Fatalf("window on the top group: %s, alerts %q", s, e.notes.events())
	}
	pg := e.page(p, map[string]any{"monitors": []map[string]any{{"monitorId": id, "displayName": "Shop"}}})
	pub := string(mustJSON(e.must(200, "GET", "/api/v1/uptime/public/status-pages/"+pg["slug"].(string), "", nil)["maintenance"]))
	if !strings.Contains(pub, "Planned") || !strings.Contains(pub, "Shop") {
		t.Fatalf("public maintenance: %s", pub)
	}
	paused := func() (n int) {
		_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.monitors WHERE paused AND id = ANY ($1::uuid[])`, []string{top, sub, id}).Scan(&n)
		return n
	}
	e.must(200, "POST", p.api("/monitors/"+top+"/pause"), p.owner, nil)
	if n := paused(); n != 3 {
		t.Fatalf("%d of 3 paused with the top group", n)
	}
	e.must(200, "POST", p.api("/monitors/"+top+"/resume"), p.owner, nil)
	if n := paused(); n != 0 {
		t.Fatalf("%d of 3 still paused", n)
	}
}

func TestHeartbeatEditKeepsDeadline(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	body := map[string]any{"name": "HB", "type": "heartbeat", "interval": 3600}
	id := e.create(p, body)["id"].(string)
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET last_ping_at = now() - interval '3 days', status = 'up' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.must(200, "POST", p.api("/monitors/"+id+"/pause"), p.owner, nil)
	e.must(200, "POST", p.api("/monitors/"+id+"/resume"), p.owner, nil)
	due := func() (d time.Time) {
		_ = e.pool.QueryRow(t.Context(), `SELECT next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&d)
		return d
	}
	resumed := due()
	body["name"] = "Renamed"
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, body)
	if d := due(); !d.Equal(resumed) {
		t.Fatalf("renaming moved the deadline from %s to %s", resumed, d)
	}
	body["interval"] = 7200
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, body)
	if d := time.Until(due()); d < 119*time.Minute {
		t.Fatalf("new interval: due in %s, counted from the ping before the pause", d)
	}
}

// Beyond the org's shorter retention a chart reads the daily rollups, not the deleted raw results.
func TestChartOrgRetention(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.mod.deps.Usage = &fakeUsage{rules: []kernel.Retention{{Days: 3, ProjectIDs: []string{p.id}}}}
	id := e.create(p, map[string]any{"name": "A", "type": "heartbeat", "interval": 3600})["id"].(string)
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO uptime.daily_stats (monitor_id, day, up, down) VALUES ($1, (now() AT TIME ZONE 'utc')::date - 5, 10, 0)`, id); err != nil {
		t.Fatal(err)
	}
	from := time.Now().AddDate(0, 0, -7).UTC().Format(time.RFC3339)
	got := e.must(200, "GET", p.api("/monitors/"+id+"/chart?from="+from), p.owner, nil)
	if pts, _ := got["points"].([]any); len(pts) == 0 {
		t.Fatalf("no points: %v", got)
	}
}
