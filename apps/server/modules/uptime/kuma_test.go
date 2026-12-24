// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Monitor types, options, Uptime Kuma backup import and push URL compatibility through the real platform (see uptime_test.go for the environment).

func (e *env) create(p proj, body map[string]any) map[string]any {
	e.t.Helper()
	body["project"] = "web"
	return e.must(201, "POST", p.api("/monitors"), p.owner, body)["monitor"].(map[string]any)
}

func (e *env) raw(method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestMonitorTypesValidationAndSecrets(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	for _, tc := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"name": "w", "type": "websocket", "config": map[string]any{"url": "https://echo.example"}}, "config.url"},
		{map[string]any{"name": "d", "type": "postgres", "config": map[string]any{"connectionString": "mysql://x@h/db"}}, "config.connectionString"},
		{map[string]any{"name": "d", "type": "postgres", "config": map[string]any{"connectionString": "postgres://u@/var/run/pg"}}, "config.connectionString"},
		{map[string]any{"name": "d", "type": "postgres", "config": map[string]any{}}, "config.connectionString"},
		{map[string]any{"name": "n", "type": "dns", "config": map[string]any{"host": "example.com", "resolver": "dns.example"}}, "config.resolver"},
		{map[string]any{"name": "j", "type": "http", "config": map[string]any{"url": "https://e.example", "jsonPath": "a", "jsonOp": ">", "jsonExpected": "x"}}, "config.jsonExpected"},
		{map[string]any{"name": "s", "type": "smtp", "config": map[string]any{"host": "mail.example", "security": "ssl"}}, "config.security"},
		{map[string]any{"name": "p", "type": "ping", "config": map[string]any{"host": "example.com", "count": 50}}, "config.count"},
		{map[string]any{"name": "r", "type": "http", "retryInterval": 5, "config": map[string]any{"url": "https://e.example"}}, "retryInterval"},
		{map[string]any{"name": "t", "type": "http", "tags": []map[string]string{{"name": "a,b"}}, "config": map[string]any{"url": "https://e.example"}}, "tags"},
		{map[string]any{"name": "c", "type": "http", "notifyMode": "only", "channelIds": []string{"bad"}, "config": map[string]any{"url": "https://e.example"}}, "channelIds"},
	} {
		tc.body["project"] = "web"
		code, body := e.do("POST", p.api("/monitors"), p.owner, tc.body)
		if code != 422 || !strings.Contains(string(body), `"`+tc.field+`"`) {
			t.Errorf("%v: %d %s", tc.body, code, body)
		}
	}
	// Every type can be created.
	for _, body := range []map[string]any{
		{"name": "ping", "type": "ping", "config": map[string]any{"host": "example.com"}},
		{"name": "grpc", "type": "grpc", "config": map[string]any{"host": "grpcb.in", "port": 9001, "tls": true}},
		{"name": "ws", "type": "websocket", "config": map[string]any{"url": "wss://echo.example/ws"}},
		{"name": "smtp", "type": "smtp", "config": map[string]any{"host": "mail.example"}},
		{"name": "mysql", "type": "mysql", "config": map[string]any{"connectionString": "mysql://u:p@db.example:3306/app"}},
		{"name": "redis", "type": "redis", "config": map[string]any{"connectionString": "rediss://:p@cache.example"}},
		{"name": "dns", "type": "dns", "config": map[string]any{"host": "example.com", "recordType": "SRV", "resolver": "1.1.1.1:53"}},
		{"name": "group", "type": "group"},
	} {
		mo := e.create(p, body)
		if body["type"] == "smtp" && mo["config"].(map[string]any)["port"] != 587.0 {
			t.Errorf("smtp default port: %v", mo["config"])
		}
		if body["type"] == "redis" && (mo["target"] != "cache.example:6379" || mo["config"].(map[string]any)["connectionString"] != nil) {
			t.Errorf("redis target/secret: %v %v", mo["target"], mo["config"])
		}
	}
	// Secrets are write-only and kept when left empty; a copy inherits them.
	var seen atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, pw, _ := r.BasicAuth()
		seen.Store(u + ":" + pw)
		_, _ = w.Write([]byte("hello body"))
	}))
	defer srv.Close()
	mo := e.create(p, map[string]any{"name": "auth", "type": "http", "config": map[string]any{"url": srv.URL, "authMethod": "basic", "basicUser": "ann", "basicPass": "s3cret"}})
	if mo["config"].(map[string]any)["basicPass"] != nil || mo["secrets"].(map[string]any)["basicPass"] != true {
		t.Fatalf("secret returned: %v %v", mo["config"], mo["secrets"])
	}
	id := mo["id"].(string)
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, map[string]any{"name": "auth2", "type": "http", "config": map[string]any{"url": srv.URL, "authMethod": "basic", "basicUser": "ann"}})
	e.tick(id)
	if seen.Load() != "ann:s3cret" {
		t.Fatalf("kept secret not sent: %v", seen.Load())
	}
	res := e.must(200, "POST", p.api("/monitors/test"), p.owner, map[string]any{"cloneFrom": id, "name": "copy", "type": "http",
		"config": map[string]any{"url": srv.URL, "authMethod": "basic", "basicUser": "bob"}})["result"].(map[string]any)
	if res["status"] != "up" || seen.Load() != "bob:s3cret" || res["body"] != "hello body" {
		t.Fatalf("test with clone source: %v %v", res, seen.Load())
	}
	// Stored secrets never follow the monitor (or a copy, or a test run) to another destination.
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Store("evil:" + r.Header.Get("Authorization")) }))
	defer evil.Close()
	for _, path := range []string{"/monitors/" + id, "/monitors/test"} {
		method := map[string]string{"/monitors/test": "POST"}[path]
		code, body := e.do(cmp(method, "PUT"), p.api(path), p.owner, map[string]any{"id": map[string]string{"/monitors/test": id}[path], "name": "x", "type": "http",
			"config": map[string]any{"url": evil.URL, "authMethod": "basic", "basicUser": "ann"}})
		if code != 422 || !strings.Contains(string(body), "destination changed") {
			t.Fatalf("%s to another destination: %d %s", path, code, body)
		}
	}
	code, body := e.do("POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "cloneFrom": id, "name": "c", "type": "http",
		"config": map[string]any{"url": evil.URL, "authMethod": "basic", "basicUser": "ann"}})
	if code != 422 || !strings.Contains(string(body), "config.basicPass") {
		t.Fatalf("clone to another destination: %d %s", code, body)
	}
	if v, _ := seen.Load().(string); strings.HasPrefix(v, "evil:") {
		t.Fatalf("secret reached another server: %s", v)
	}
	cp := e.create(p, map[string]any{"cloneFrom": id, "name": "auth (copy)", "type": "http", "config": map[string]any{"url": srv.URL, "authMethod": "basic", "basicUser": "ann"}})
	if cp["secrets"].(map[string]any)["basicPass"] != true {
		t.Fatalf("clone lost the secret: %v", cp)
	}
}

func TestRetryIntervalResendUpsideDownAndCertChange(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1"}, "onDegraded": true, "onRecovery": true})
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer dead.Close()

	// Retry interval: a tolerated failure is rechecked after retryInterval.
	id := e.create(p, map[string]any{"name": "r", "type": "http", "retries": 2, "retryInterval": 45, "config": map[string]any{"url": dead.URL}})["id"].(string)
	e.tick(id)
	var next time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&next)
	if d := time.Until(next); d < 40*time.Second || d > 50*time.Second {
		t.Fatalf("retry interval: next in %s", d)
	}

	// Resend every 2 down checks; the alert goes to the monitor's own channels.
	id = e.create(p, map[string]any{"name": "resend", "type": "http", "resendEvery": 2, "notifyMode": "only", "channelIds": []string{"c2"}, "config": map[string]any{"url": dead.URL}})["id"].(string)
	before := len(e.notes.sent)
	for range 3 {
		e.tick(id)
	}
	e.notes.mu.Lock()
	got := e.notes.sent[before:]
	chans := e.notes.channels[before:]
	e.notes.mu.Unlock()
	if len(got) != 2 || got[0].Title != "Down: resend" || got[1].Title != "Still down: resend" || chans[0][0] != "c2" {
		t.Fatalf("resend: %+v %v", got, chans)
	}
	// Acknowledged: no more repeats.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.incidents SET acknowledged_at = now() WHERE monitor_id = $1 AND resolved_at IS NULL`, id); err != nil {
		t.Fatal(err)
	}
	before = len(e.notes.sent)
	for range 4 {
		e.tick(id)
	}
	if n := len(e.notes.sent) - before; n != 0 {
		t.Fatalf("repeated %d times while acknowledged", n)
	}

	// Upside down: an unreachable target is up.
	id = e.create(p, map[string]any{"name": "ud", "type": "http", "upsideDown": true, "config": map[string]any{"url": dead.URL}})["id"].(string)
	e.tick(id)
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Fatalf("upside down: %s", s)
	}

	// A new certificate fingerprint notifies certificate.changed (no incident).
	var mon monitor
	if err := e.pool.QueryRow(t.Context(), `SELECT `+monitorCols+` FROM uptime.monitors m WHERE m.id = $1`, id).Scan(monitorPtrs(&mon)...); err != nil {
		t.Fatal(err)
	}
	before = len(e.notes.sent)
	for _, fp := range []string{"aa", "aa", "bb"} {
		if err := e.mod.record(t.Context(), mon, result{Status: resUp, TLS: &tlsInfo{Fingerprint: fp, Subject: "x.example", Issuer: "CA", NotAfter: time.Now().Add(time.Hour)}}, srcCheck); err != nil {
			t.Fatal(err)
		}
	}
	if ev := e.notes.events(); !strings.HasSuffix(ev, "certificate.changed") || len(e.notes.sent) != before+1 {
		t.Fatalf("cert change: %s", ev)
	}
	var fp string
	_ = e.pool.QueryRow(t.Context(), `SELECT tls_info->>'fingerprint' FROM uptime.monitors WHERE id = $1`, id).Scan(&fp)
	if fp != "bb" {
		t.Fatalf("stored fingerprint %q", fp)
	}
}

func TestGroups(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	var healthy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	g := e.create(p, map[string]any{"name": "API", "type": "group"})["id"].(string)
	a := e.create(p, map[string]any{"name": "a", "type": "http", "parentId": g, "config": map[string]any{"url": srv.URL}})["id"].(string)
	b := e.create(p, map[string]any{"name": "b", "type": "http", "parentId": g, "config": map[string]any{"url": srv.URL + "/b"}})["id"].(string)
	healthy.Store(true)
	e.tick(a)
	e.tick(b)
	if s, _ := e.monitorStatus(g); s != "up" {
		t.Fatalf("group up: %s", s)
	}
	healthy.Store(false)
	e.tick(b)
	if s, _ := e.monitorStatus(g); s != "down" {
		t.Fatalf("group shows the worst child: %s", s)
	}
	e.must(200, "POST", p.api("/monitors/"+b+"/pause"), p.owner, nil)
	if s, _ := e.monitorStatus(g); s != "up" {
		t.Fatalf("paused children do not count: %s", s)
	}
	e.must(409, "POST", p.api("/monitors/"+g+"/check"), p.owner, nil)
	// Pausing a group pauses its children.
	e.must(200, "POST", p.api("/monitors/"+g+"/pause"), p.owner, nil)
	var paused bool
	_ = e.pool.QueryRow(t.Context(), `SELECT paused FROM uptime.monitors WHERE id = $1`, a).Scan(&paused)
	if !paused {
		t.Fatal("child of a paused group still runs")
	}
	// No cycles, no foreign parents.
	g2 := e.create(p, map[string]any{"name": "inner", "type": "group", "parentId": g})["id"].(string)
	code, body := e.do("PUT", p.api("/monitors/"+g), p.owner, map[string]any{"name": "API", "type": "group", "parentId": g2})
	if code != 422 || !strings.Contains(string(body), "parentId") {
		t.Fatalf("cycle: %d %s", code, body)
	}
	code, _ = e.do("POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "x", "type": "http", "parentId": a, "config": map[string]any{"url": srv.URL}})
	if code != 422 {
		t.Fatalf("non-group parent: %d", code)
	}
	var due time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT next_check_at FROM uptime.monitors WHERE id = $1`, g).Scan(&due)
	if due.Before(time.Now().AddDate(100, 0, 0)) {
		t.Fatalf("groups are never due: %s", due)
	}
}

func TestPushKumaAndHealthchecks(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	mon := e.create(p, map[string]any{"name": "job", "type": "heartbeat", "interval": 3600})
	id, token := mon["id"].(string), mon["pushToken"].(string)
	if mon["kumaPushPath"] != nil {
		t.Fatalf("own token got a Kuma push path: %v", mon["kumaPushPath"])
	}
	hb := "/api/v1/uptime/heartbeat/" + token

	// Uptime Kuma: /api/push/{token}?status=&msg=&ping=
	if rec := e.raw("GET", "/api/push/"+token+"?status=down&msg=disk%20full&ping=12", ""); rec.Code != 200 {
		t.Fatalf("kuma push: %d %s", rec.Code, rec.Body)
	}
	var status, msg string
	var ms *int
	_ = e.pool.QueryRow(t.Context(), `SELECT status, last_message, last_response_ms FROM uptime.monitors WHERE id = $1`, id).Scan(&status, &msg, &ms)
	if status != "down" || msg != "disk full" || ms == nil || *ms != 12 {
		t.Fatalf("kuma down: %s %q %v", status, msg, ms)
	}
	e.raw("GET", "/api/push/"+token+"?status=up&msg=OK&ping=5", "")
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Fatalf("kuma up: %s", s)
	}
	if rec := e.raw("GET", "/api/push/nope", ""); rec.Code != 404 {
		t.Fatalf("unknown token: %d", rec.Code)
	}

	// Healthchecks.io: /start, /log, /<exit status> with a body.
	time.Sleep(1100 * time.Millisecond)
	e.raw("POST", hb+"/start", "")
	e.raw("POST", hb+"/log", "step 1 done")
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Fatalf("log changed the status: %s", s)
	}
	e.raw("POST", hb+"/2", "backup failed: no space\nmore details")
	_ = e.pool.QueryRow(t.Context(), `SELECT status, last_message FROM uptime.monitors WHERE id = $1`, id).Scan(&status, &msg)
	if status != "down" || msg != "Exit status 2: backup failed: no space" {
		t.Fatalf("exit status: %s %q", status, msg)
	}
	if rec := e.raw("GET", hb+"/256", ""); rec.Code != 404 {
		t.Fatalf("exit 256: %d", rec.Code)
	}
	e.raw("GET", hb+"/0", "")
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Fatalf("exit 0: %s", s)
	}
	pings := e.must(200, "GET", p.api("/monitors/"+id+"/pings"), p.owner, nil)["pings"].([]any)
	kinds := []string{}
	for _, x := range pings {
		kinds = append(kinds, x.(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, " ") != "success fail log start success fail" {
		t.Fatalf("ping log: %v", kinds)
	}
	fail := pings[1].(map[string]any)
	if fail["exitCode"] != 2.0 || fail["body"] != "backup failed: no space\nmore details" || fail["durationMs"] == nil {
		t.Fatalf("fail ping: %v", fail)
	}
	// Bounded: more than 5 pings a second are not recorded.
	for range 8 {
		e.raw("POST", hb+"/log", "x")
	}
	var n int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM uptime.pings WHERE monitor_id = $1 AND received_at > now() - interval '1 second'`, id).Scan(&n)
	if n > 5 {
		t.Fatalf("flood recorded %d pings", n)
	}
}

func TestRecurringAndManualMaintenance(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	id := e.create(p, map[string]any{"name": "m", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	code, body := e.do("POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "x", "mode": "recurring", "cron": "61 * * * *", "durationMinutes": 10})
	if code != 422 || !strings.Contains(string(body), "cron") {
		t.Fatalf("bad cron: %d %s", code, body)
	}
	inMaint := func() bool {
		return e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)["monitor"].(map[string]any)["inMaintenance"].(bool)
	}
	// Every minute for 5 minutes: active now.
	w := e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Nightly", "mode": "recurring",
		"cron": "* * * * *", "timezone": "Europe/Vienna", "durationMinutes": 5, "monitorIds": []string{id}})["window"].(map[string]any)
	if !w["active"].(bool) || w["endsAt"] != nil || !inMaint() {
		t.Fatalf("recurring window: %v", w)
	}
	e.must(204, "DELETE", p.api("/maintenance/"+w["id"].(string)), p.owner, nil)
	// A recurring window in the future is not active; housekeeping keeps its occurrence current.
	w = e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Weekly", "mode": "recurring",
		"cron": "0 3 * * sun", "durationMinutes": 60})["window"].(map[string]any)
	if w["active"].(bool) || w["nextStart"] == nil || inMaint() {
		t.Fatalf("future window: %v", w)
	}
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.maintenance_windows SET occ_start = now() - interval '2 hours', occ_end = now() - interval '1 hour' WHERE id = $1`, w["id"]); err != nil {
		t.Fatal(err)
	}
	e.mod.housekeep(t.Context())
	var occ time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT occ_start FROM uptime.maintenance_windows WHERE id = $1`, w["id"]).Scan(&occ)
	if !occ.After(time.Now()) || occ.Weekday() != time.Sunday {
		t.Fatalf("next occurrence after housekeeping: %s", occ)
	}
	// Manual: active until switched off.
	m := e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Hotfix", "mode": "manual", "active": true})["window"].(map[string]any)
	if !m["active"].(bool) || !inMaint() {
		t.Fatalf("manual on: %v", m)
	}
	m = e.must(200, "PUT", p.api("/maintenance/"+m["id"].(string)), p.owner, map[string]any{"title": "Hotfix", "mode": "manual", "active": false})["window"].(map[string]any)
	if m["active"].(bool) || inMaint() {
		t.Fatalf("manual off: %v", m)
	}
}

func TestTagsBulkImportExport(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	a := e.create(p, map[string]any{"name": "a", "type": "tcp", "tags": []map[string]string{{"name": "prod", "color": "#ff0000"}, {"name": "eu"}},
		"config": map[string]any{"host": "example.com", "port": 443}})
	b := e.create(p, map[string]any{"name": "b", "type": "tcp", "tags": []map[string]string{{"name": "prod"}}, "config": map[string]any{"host": "example.com", "port": 80}})
	if tags := a["tags"].([]any); len(tags) != 2 || tags[0].(map[string]any)["color"] != "#ff0000" {
		t.Fatalf("tags: %v", tags)
	}
	tags := e.must(200, "GET", p.api("/tags"), p.owner, nil)["tags"].([]any)
	if len(tags) != 2 || tags[1].(map[string]any)["name"] != "prod" || tags[1].(map[string]any)["count"] != 2.0 {
		t.Fatalf("tag list: %v", tags)
	}
	if l := e.must(200, "GET", p.api("/monitors?tag=eu"), p.owner, nil)["monitors"].([]any); len(l) != 1 {
		t.Fatalf("tag filter: %v", l)
	}
	// Bulk: another org's IDs are skipped.
	other := e.project()
	foreign := e.create(other, map[string]any{"name": "f", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	r := e.must(200, "POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": []string{a["id"].(string), b["id"].(string), foreign}, "action": "pause"})
	if r["affected"] != 2.0 {
		t.Fatalf("bulk: %v", r)
	}
	viewer := e.member(p, "viewer")
	e.must(404, "POST", p.api("/monitors/bulk"), viewer, map[string]any{"ids": []string{a["id"].(string)}, "action": "delete"})

	// Export and import into another org: secrets are not exported (a monitor needing one is created paused).
	e.create(p, map[string]any{"name": "db", "type": "redis", "config": map[string]any{"connectionString": "redis://:pw@cache.example"}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", p.api("/monitors/export"), nil)
	req.Header.Set("X-Test-User", p.owner)
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "pw@") || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	e.must(404, "GET", p.api("/monitors/export"), other.owner, nil)
	res := e.must(200, "POST", other.api("/monitors/import"), other.owner, map[string]any{"project": "web", "data": json.RawMessage(rec.Body.Bytes())})
	if res["created"] != 3.0 || len(res["skipped"].([]any)) != 0 || !strings.Contains(fmt.Sprint(res["notes"]), "created paused: enter connectionString") {
		t.Fatalf("import: %v", res)
	}

	// An Uptime Kuma backup: groups, keyword, push (token kept), port, dns; docker is skipped.
	kuma := `{"version":"1.23.11","notificationList":[],"monitorList":[
		{"id":1,"name":"Web","type":"group","interval":60,"active":1},
		{"id":2,"name":"Shop","type":"keyword","url":"https://shop.example","method":"GET","keyword":"Add to cart","invertKeyword":false,"parent":1,
			"interval":60,"retryInterval":30,"maxretries":2,"timeout":48,"accepted_statuscodes":["200-299"],"maxredirects":10,"expiryNotification":true,
			"headers":"{\"X-Env\":\"prod\"}","tags":[{"name":"env","color":"#059669","value":"prod"}],"active":true},
		{"id":3,"name":"Backup","type":"push","pushToken":"kumaTokenABC123","interval":86400,"active":true},
		{"id":4,"name":"SSH","type":"port","hostname":"ssh.example","port":22,"interval":120,"active":false},
		{"id":5,"name":"DNS","type":"dns","hostname":"example.com","dns_resolve_type":"MX","dns_resolve_server":"1.1.1.1","port":53,"interval":300},
		{"id":6,"name":"Docker","type":"docker","interval":60}]}`
	res = e.must(200, "POST", other.api("/monitors/import"), other.owner, map[string]any{"project": "web", "data": json.RawMessage(kuma)})
	if res["created"] != 5.0 || !strings.Contains(fmt.Sprint(res["skipped"]), "docker") {
		t.Fatalf("kuma import: %v", res)
	}
	list := e.must(200, "GET", other.api("/monitors"), other.owner, nil)["monitors"].([]any)
	byName := map[string]map[string]any{}
	for _, x := range list {
		byName[x.(map[string]any)["name"].(string)] = x.(map[string]any)
	}
	shop, ssh := byName["Shop"], byName["SSH"]
	if shop["parentId"] != byName["Web"]["id"] || shop["config"].(map[string]any)["keyword"] != "Add to cart" || shop["retries"] != 2.0 ||
		shop["config"].(map[string]any)["warnDays"] != 14.0 || shop["tags"].([]any)[0].(map[string]any)["name"] != "env:prod" || len(shop["headers"].([]any)) != 1 {
		t.Fatalf("kuma keyword monitor: %v", shop)
	}
	if !ssh["paused"].(bool) || ssh["type"] != "tcp" {
		t.Fatalf("kuma port monitor: %v", ssh)
	}
	if byName["Backup"]["kumaPushPath"] != "/api/push/kumaTokenABC123" {
		t.Fatalf("kuma push path: %v", byName["Backup"]["kumaPushPath"])
	}
	if rec := e.raw("GET", "/api/push/kumaTokenABC123?status=up&msg=OK", ""); rec.Code != 200 {
		t.Fatalf("kept push token: %d", rec.Code)
	}
}

func TestBadgesAndMetrics(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	id := e.create(p, map[string]any{"name": "Public API", "type": "http", "config": map[string]any{"url": srv.URL}})["id"].(string)
	e.tick(id)
	viewer := e.member(p, "viewer")
	e.must(404, "POST", p.api("/monitors/"+id+"/badge"), viewer, map[string]any{"enabled": true})
	token := e.must(200, "POST", p.api("/monitors/"+id+"/badge"), p.owner, map[string]any{"enabled": true})["monitor"].(map[string]any)["badgeToken"].(string)
	for kind, want := range map[string]string{"status": "Public API: up", "uptime?duration=24h": "uptime 24h: 100.00%", "response": "response time: ", "cert-exp": "certificate: no data"} {
		path, q, _ := strings.Cut(kind, "?")
		rec := e.raw("GET", "/api/v1/uptime/badge/"+token+"/"+path+".svg?"+q, "")
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("badge %s: %d %s", kind, rec.Code, rec.Body)
		}
	}
	if rec := e.raw("GET", "/api/v1/uptime/badge/nope/status.svg", ""); rec.Code != 404 {
		t.Fatalf("unknown badge: %d", rec.Code)
	}
	e.must(200, "POST", p.api("/monitors/"+id+"/badge"), p.owner, map[string]any{"enabled": false})
	if rec := e.raw("GET", "/api/v1/uptime/badge/"+token+"/status.svg", ""); rec.Code != 404 {
		t.Fatalf("disabled badge: %d", rec.Code)
	}

	// Metrics: only with the project's metrics token, never with an ingest (push) key.
	other := e.project()
	e.create(other, map[string]any{"name": "Secret", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})
	e.create(p, map[string]any{"name": "WithCreds", "type": "http", "config": map[string]any{"url": "https://api.example/x?token=abc"}})
	var key struct{ Secret string }
	_ = json.Unmarshal(mustJSON(e.must(201, "POST", "/api/v1/orgs/"+p.org+"/projects/web/keys", p.owner, map[string]string{"name": "k", "module": "uptime"})), &key)
	for _, auth := range []string{"", "Bearer " + key.Secret, "Bearer nope"} {
		req := httptest.NewRequest("GET", "/api/v1/uptime/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("metrics with %q: %d", auth, rec.Code)
		}
	}
	e.must(404, "POST", p.projectAPI("/metrics-token"), viewer, nil)
	secret := e.must(201, "POST", p.projectAPI("/metrics-token"), p.owner, nil)["secret"].(string)
	if tok := e.must(200, "GET", p.projectAPI("/metrics-token"), p.owner, nil)["token"].(map[string]any); tok["prefix"] != secret[:8] {
		t.Fatalf("token info: %v", tok)
	}
	req := httptest.NewRequest("GET", "/api/v1/uptime/metrics", nil)
	req.SetBasicAuth("prometheus", secret)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `monitor_status{monitor_id="`+id+`",monitor_name="Public API",monitor_type="http"`) || strings.Contains(body, "Secret") ||
		!strings.Contains(body, "monitor_response_time{") || !strings.Contains(body, `monitor_uptime_ratio{`) ||
		!strings.Contains(body, `monitor_url="https://api.example/x"`) || strings.Contains(body, "pw@") || strings.Contains(body, "token=abc") {
		t.Fatalf("metrics: %d %s", rec.Code, body)
	}
	e.must(204, "DELETE", p.projectAPI("/metrics-token"), p.owner, nil)
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("revoked token: %d", rec.Code)
	}
}

func TestChartRawAndDownsampled(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	id := e.create(p, map[string]any{"name": "c", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	// 3 hours of checks every 20 s (540), one down in the middle.
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO uptime.check_results (monitor_id, checked_at, status, response_ms, message)
		SELECT $1, now() - make_interval(secs => g * 20), CASE WHEN g = 270 THEN 0 ELSE 1 END, 100 + g % 7, CASE WHEN g = 270 THEN 'boom' END
		FROM generate_series(1, 540) g`, id); err != nil {
		t.Fatal(err)
	}
	raw := e.must(200, "GET", p.api("/monitors/"+id+"/chart?range=1h"), p.owner, nil)
	if raw["bucketSeconds"] != 0.0 || len(raw["points"].([]any)) < 178 {
		t.Fatalf("1h raw: %v points, bucket %v", len(raw["points"].([]any)), raw["bucketSeconds"])
	}
	agg := e.must(200, "GET", p.api("/monitors/"+id+"/chart?range=3h&max=200"), p.owner, nil)
	pts := agg["points"].([]any)
	if agg["bucketSeconds"] != 60.0 || len(pts) > 200 {
		t.Fatalf("3h downsampled: bucket %v, %d points", agg["bucketSeconds"], len(pts))
	}
	worst := 0
	for _, x := range pts {
		pt := x.(map[string]any)
		if pt["status"] == "down" {
			worst++
		}
		if pt["minMs"].(float64) > pt["maxMs"].(float64) {
			t.Fatalf("min > max: %v", pt)
		}
	}
	if worst != 1 {
		t.Fatalf("worst status per bucket: %d down buckets", worst)
	}
	// Keyset pagination of the raw checks within a range.
	from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	page := e.must(200, "GET", p.api("/monitors/"+id+"/results?from="+from), p.owner, nil)
	next := page["nextCursor"].(string)
	page2 := e.must(200, "GET", p.api("/monitors/"+id+"/results?from="+from+"&before="+url.QueryEscape(next)), p.owner, nil)
	if len(page["results"].([]any)) != 50 || len(page2["results"].([]any)) != 50 || page2["results"].([]any)[0].(map[string]any)["checkedAt"].(string) >= next {
		t.Fatalf("pagination: %v", page2["results"].([]any)[0])
	}
}

func TestEffectiveChannels(t *testing.T) {
	defaults := []string{"a", "b"}
	for mode, want := range map[string]string{"default": "a b", "add": "a b c", "only": "c", "none": ""} {
		if got := strings.Join(effectiveChannels(defaults, monitor{NotifyMode: mode, ChannelIDs: []string{"c", "a"}}), " "); got != strings.Join(strings.Fields(want), " ") && !(mode == "only" && got == "c a") {
			t.Errorf("%s: %q, want %q", mode, got, want)
		}
	}
}

func TestChannelChange(t *testing.T) {
	for _, c := range []struct {
		mode, cur string
		add       bool
		want      string // "mode ids" or "skip"
	}{
		{"default", "", true, "add x"},
		{"add", "a", true, "add a x"},
		{"only", "a x", true, "only a x"},
		{"none", "", true, "skip"},
		{"default", "", false, "skip"},
		{"none", "", false, "skip"},
		{"add", "a x", false, "add a"},
		{"add", "x", false, "default"},
		{"only", "x", false, "none"},
		{"only", "a", false, "skip"},
	} {
		mode, ids, ok := channelChange(c.mode, strings.Fields(c.cur), c.add, []string{"x"})
		got := strings.TrimSpace(mode + " " + strings.Join(ids, " "))
		if !ok {
			got = "skip"
		}
		if got != c.want {
			t.Errorf("%s %q add=%v: %q, want %q", c.mode, c.cur, c.add, got, c.want)
		}
	}
	many := make([]string, 20)
	for i := range many {
		many[i] = fmt.Sprintf("c%d", i)
	}
	if _, _, ok := channelChange("only", many, true, []string{"x"}); ok {
		t.Error("21 channels accepted")
	}
}

func TestBulkChannels(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	tcp := func(name, mode string, ids ...string) string {
		return e.create(p, map[string]any{"name": name, "type": "tcp", "notifyMode": mode, "channelIds": ids,
			"config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	}
	def, only, off := tcp("def", "default"), tcp("only", "only", "a"), tcp("off", "none")
	foreign := e.create(e.project(), map[string]any{"name": "f", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	bulk := func(action string, ids []string, channels ...string) map[string]any {
		return e.must(200, "POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": ids, "action": action, "channelIds": channels})
	}
	if r := bulk("add_channels", []string{def, only, off, foreign}, "x"); r["affected"] != 2.0 || r["skipped"] != 1.0 {
		t.Fatalf("add: %v", r)
	}
	mode := func(id string) string {
		m := e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)["monitor"].(map[string]any)
		ids := []string{}
		for _, c := range m["channelIds"].([]any) {
			ids = append(ids, c.(string))
		}
		return m["notifyMode"].(string) + " " + strings.Join(ids, " ")
	}
	if mode(def) != "add x" || mode(only) != "only a x" || mode(off) != "none " {
		t.Fatalf("after add: %q %q %q", mode(def), mode(only), mode(off))
	}
	if r := bulk("remove_channels", []string{def, only}, "x"); r["affected"] != 2.0 {
		t.Fatalf("remove: %v", r)
	}
	if mode(def) != "default " || mode(only) != "only a" {
		t.Fatalf("after remove: %q %q", mode(def), mode(only))
	}
	if code, _ := e.do("POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": []string{def}, "action": "add_channels", "channelIds": []string{"bad"}}); code != 422 {
		t.Fatalf("unknown channel: %d", code)
	}
	if code, _ := e.do("POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": []string{def}, "action": "add_channels"}); code != 422 {
		t.Fatalf("no channels: %d", code)
	}
}

// The push URL reports a job up or down without signing in, so viewers do not get it.
func TestPushURLOnlyForManagers(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	id := e.create(p, map[string]any{"name": "job", "type": "heartbeat", "interval": 3600})["id"].(string)
	for role, want := range map[string]bool{"viewer": false, "member": true} {
		u := e.member(p, role)
		one := e.must(200, "GET", p.api("/monitors/"+id), u, nil)["monitor"].(map[string]any)
		list := e.must(200, "GET", p.api("/monitors"), u, nil)["monitors"].([]any)[0].(map[string]any)
		for _, m := range []map[string]any{one, list} {
			if m["pushPath"] != nil != want || m["pushToken"] != nil != want {
				t.Errorf("%s: pushPath %v, pushToken %v", role, m["pushPath"], m["pushToken"])
			}
		}
	}
}

func TestBulkChannelsAudited(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	id := e.create(p, map[string]any{"name": "a", "type": "tcp", "notifyMode": "only", "channelIds": []string{"x"}, "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	n := len(e.audit.actions)
	e.must(200, "POST", p.api("/monitors/bulk"), e.member(p, "member"), map[string]any{"ids": []string{id}, "action": "remove_channels", "channelIds": []string{"x"}})
	if got := e.audit.actions[n:]; len(got) != 1 || got[0] != "uptime.monitor.updated" {
		t.Errorf("audit %v", got)
	}
}

func TestBulkEdit(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	tcp := e.create(p, map[string]any{"name": "tcp", "type": "tcp", "interval": 60, "timeout": 10, "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	hb := e.create(p, map[string]any{"name": "hb", "type": "heartbeat", "interval": 3600})["id"].(string)
	grp := e.create(p, map[string]any{"name": "grp", "type": "group"})["id"].(string)
	foreign := e.create(e.project(), map[string]any{"name": "f", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	bulk := func(want int, ids []string, settings map[string]any) map[string]any {
		return e.must(want, "POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": ids, "action": "edit", "settings": settings})
	}
	get := func(id string) map[string]any {
		return e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)["monitor"].(map[string]any)
	}
	if r := bulk(200, []string{tcp, hb, grp, foreign}, map[string]any{"retries": 1, "resendEvery": 5}); r["affected"] != 2.0 || r["skipped"] != 1.0 {
		t.Fatalf("retries: %v", r)
	}
	if m := get(tcp); m["retries"] != 1.0 || m["resendEvery"] != 5.0 || m["interval"] != 60.0 || m["timeout"] != 10.0 {
		t.Fatalf("tcp after edit: %v", m)
	}
	if a := e.audit.last; a.Action != "uptime.monitor.updated" || a.Meta["bulk"] != true ||
		fmt.Sprint(a.Meta["changes"]) != "map[resendEvery:5 retries:1]" {
		t.Fatalf("audit: %+v", a)
	}
	if m := get(hb); m["retries"] != 1.0 || m["interval"] != 3600.0 {
		t.Fatalf("heartbeat after edit: %v", m)
	}
	// A timeout over the new interval skips the monitor; heartbeats have no timeout.
	if r := bulk(200, []string{tcp, hb}, map[string]any{"interval": 20, "timeout": 30}); r["affected"] != 0.0 || r["skipped"] != 2.0 {
		t.Fatalf("timeout over interval: %v", r)
	}
	if r := bulk(200, []string{tcp, hb}, map[string]any{"interval": 120}); r["affected"] != 2.0 || get(hb)["interval"] != 120.0 {
		t.Fatalf("interval: %v", r)
	}
	// Tags apply to every type, groups too; removing ignores case, a monitor without change is skipped.
	tagsOf := func(id string) string {
		var names []string
		for _, t := range get(id)["tags"].([]any) {
			names = append(names, t.(map[string]any)["name"].(string))
		}
		return strings.Join(names, ",")
	}
	if r := bulk(200, []string{tcp, hb, grp}, map[string]any{"addTags": []string{"prod", " team:api "}}); r["affected"] != 3.0 {
		t.Fatalf("add tags: %v", r)
	}
	if tagsOf(grp) != "prod,team:api" {
		t.Fatalf("group tags: %q", tagsOf(grp))
	}
	if r := bulk(200, []string{tcp, hb}, map[string]any{"removeTags": []string{"PROD"}, "addTags": []string{"db"}}); r["affected"] != 2.0 || tagsOf(tcp) != "team:api,db" {
		t.Fatalf("remove tags: %v %q", r, tagsOf(tcp))
	}
	if r := bulk(200, []string{tcp}, map[string]any{"removeTags": []string{"missing"}}); r["affected"] != 0.0 || r["skipped"] != 1.0 {
		t.Fatalf("remove missing tag: %v", r)
	}
	if code, body := e.do("POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": []string{tcp}, "action": "edit", "settings": map[string]any{"addTags": []string{"a,b"}}}); code != 422 || !strings.Contains(string(body), "settings.addTags") {
		t.Fatalf("bad tag: %d %s", code, body)
	}
	// The WHERE re-checks the stored row: a timeout saved after the read blocks a shorter interval,
	// and fields not sent keep the newer value.
	ctx := context.Background()
	rows, _ := e.pool.Query(ctx, `SELECT `+monitorCols+` FROM uptime.monitors m WHERE m.id = $1`, tcp)
	stale, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[monitor])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET timeout_s = 30, retries = 7 WHERE id = $1`, tcp); err != nil {
		t.Fatal(err)
	}
	twenty, three := 20, 3
	if ok, err := e.mod.bulkEdit(ctx, stale, bulkSettings{Interval: &twenty}); err != nil || ok {
		t.Fatalf("stale timeout: %v %v", ok, err)
	}
	if ok, err := e.mod.bulkEdit(ctx, stale, bulkSettings{ResendEvery: &three}); err != nil || !ok {
		t.Fatalf("resend: %v %v", ok, err)
	}
	if m := get(tcp); m["retries"] != 7.0 || m["timeout"] != 30.0 || m["resendEvery"] != 3.0 {
		t.Fatalf("after stale edits: %v", m)
	}
	bulk(422, []string{tcp}, map[string]any{})
	if code, body := e.do("POST", p.api("/monitors/bulk"), p.owner, map[string]any{"ids": []string{tcp}, "action": "edit", "settings": map[string]any{"retries": 11}}); code != 422 || !strings.Contains(string(body), "settings.retries") {
		t.Fatalf("retries 11: %d %s", code, body)
	}
}

func TestNotificationRouting(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer dead.Close()
	admin := e.member(p, "member")
	e.must(404, "PUT", "/api/v1/orgs/"+p.org+"/uptime/alerts/default", admin, map[string]any{"channelIds": []string{"org"}})
	code, _ := e.do("PUT", "/api/v1/orgs/"+p.org+"/uptime/alerts/default", p.owner, map[string]any{"channelIds": []string{"bad"}})
	if code != 422 {
		t.Fatalf("unknown default channel: %d", code)
	}
	e.must(200, "PUT", "/api/v1/orgs/"+p.org+"/uptime/alerts/default", p.owner, map[string]any{"channelIds": []string{}, "onDegraded": true})
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"onDegraded": true})
	e.must(204, "DELETE", p.projectAPI("/alerts"), p.owner, nil)
	e.must(200, "PUT", "/api/v1/orgs/"+p.org+"/uptime/alerts/default", p.owner, map[string]any{"channelIds": []string{"org"}, "onDegraded": true, "onRecovery": true})
	sentTo := func(body map[string]any) string {
		t.Helper()
		body["type"], body["config"] = "http", map[string]any{"url": dead.URL}
		mo := e.create(p, body)
		id := mo["id"].(string)
		e.notes.mu.Lock()
		before := len(e.notes.channels)
		e.notes.mu.Unlock()
		e.tick(id)
		e.notes.mu.Lock()
		defer e.notes.mu.Unlock()
		if len(e.notes.channels) == before {
			return "-"
		}
		return strings.Join(e.notes.channels[before], " ")
	}
	if got := sentTo(map[string]any{"name": "d"}); got != "org" {
		t.Fatalf("org defaults: %s", got)
	}
	if got := sentTo(map[string]any{"name": "a", "notifyMode": "add", "channelIds": []string{"own"}}); got != "org own" {
		t.Fatalf("add: %s", got)
	}
	if got := sentTo(map[string]any{"name": "o", "notifyMode": "only", "channelIds": []string{"own"}}); got != "own" {
		t.Fatalf("only: %s", got)
	}
	if got := sentTo(map[string]any{"name": "n", "notifyMode": "none"}); got != "-" {
		t.Fatalf("none: %s", got)
	}
	// A project rule replaces the org defaults; deleting it brings them back.
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"proj"}, "onDegraded": true, "onRecovery": true})
	if got := sentTo(map[string]any{"name": "p"}); got != "proj" {
		t.Fatalf("project rule: %s", got)
	}
	id := e.create(p, map[string]any{"name": "eff", "type": "tcp", "notifyMode": "add", "channelIds": []string{"own"}, "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	eff := e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)["monitor"].(map[string]any)["effectiveChannels"].(map[string]any)
	if eff["source"] != "project" || fmt.Sprint(eff["channels"]) != "[own proj]" {
		t.Fatalf("effective: %v", eff)
	}
	e.must(204, "DELETE", p.projectAPI("/alerts"), p.owner, nil)
	eff = e.must(200, "GET", p.api("/monitors/"+id), p.owner, nil)["monitor"].(map[string]any)["effectiveChannels"].(map[string]any)
	if eff["source"] != "org" || fmt.Sprint(eff["channels"]) != "[org own]" {
		t.Fatalf("effective after delete: %v", eff)
	}
	// Import keeps known channels and drops unknown ones (another org's).
	data := `{"format":"pulseward-uptime","version":1,"monitors":[{"name":"i","type":"tcp","config":{"host":"example.com","port":1},"interval":60,"timeout":5,
		"notifyMode":"only","channelIds":["bad"]},{"name":"j","type":"tcp","config":{"host":"example.com","port":2},"interval":60,"timeout":5,"notifyMode":"add","channelIds":["own","bad"]}]}`
	if r := e.must(200, "POST", p.api("/monitors/import"), p.owner, map[string]any{"project": "web", "data": json.RawMessage(data)}); r["created"] != 2.0 {
		t.Fatalf("import: %v", r)
	}
	for _, x := range e.must(200, "GET", p.api("/monitors?q=example"), p.owner, nil)["monitors"].([]any) {
		mo := x.(map[string]any)
		if mo["name"] == "i" && mo["notifyMode"] != "default" || mo["name"] == "j" && fmt.Sprint(mo["channelIds"]) != "[own]" {
			t.Fatalf("imported channels: %v %v", mo["notifyMode"], mo["channelIds"])
		}
	}
}

func TestKumaImportNotificationsAndTypes(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	// A Kuma 1.23 backup: notifications (config as a JSON string), monitors linked through
	// notificationIDList, an SMTP and a gRPC keyword monitor, and types Pulseward lacks.
	kuma := `{"version":"1.23.16","notificationList":[
		{"id":1,"name":"Ops Slack","active":true,"isDefault":false,"config":"{\"name\":\"Ops Slack\",\"type\":\"slack\",\"slackwebhookURL\":\"https://hooks.slack.com/services/T/B/x\"}"},
		{"id":2,"name":"Mail","active":true,"config":"{\"type\":\"smtp\",\"smtpHost\":\"mail.example\",\"smtpTo\":\"ops@example.com\"}"},
		{"id":3,"name":"Hook","active":1,"config":{"type":"webhook","webhookURL":"https://hooks.example.com/k","webhookContentType":"form-data"}},
		{"id":4,"name":"Pager","active":true,"config":"{\"type\":\"pagerduty\",\"pagerdutyIntegrationKey\":\"k\"}"},
		{"id":5,"name":"Unused","active":true,"config":"{\"type\":\"discord\",\"discordWebhookUrl\":\"https://discord.com/api/webhooks/1/x\"}"}],
	"monitorList":[
		{"id":1,"name":"Site","type":"http","url":"https://example.com","method":"GET","interval":60,"active":true,"notificationIDList":{"1":true,"3":true}},
		{"id":2,"name":"Mailer","type":"smtp","hostname":"mail.example","port":465,"smtpSecurity":"secure","interval":60,"active":true,"notificationIDList":{"2":true,"4":true}},
		{"id":3,"name":"RPC","type":"grpc-keyword","grpcUrl":"rpc.example:50051","grpcEnableTls":true,"grpcServiceName":"Health","grpcMethod":"Check","keyword":"SERVING","interval":60,"active":true},
		{"id":4,"name":"Broker","type":"mqtt","hostname":"mq.example","interval":60},
		{"id":5,"name":"Bad RPC","type":"grpc-keyword","grpcUrl":"no-port","interval":60}]}`
	imp := func(user string) map[string]any {
		return e.must(200, "POST", p.api("/monitors/import"), user, map[string]any{"project": "web", "data": json.RawMessage(kuma)})
	}

	// A member may import monitors but not create notification channels.
	member := e.member(p, "member")
	res := imp(member)
	if res["created"] != 3.0 || res["channels"] != 0.0 || len(e.notes.imported) != 0 || !strings.Contains(fmt.Sprint(res["notes"]), "permission to manage them") {
		t.Fatalf("member import: %v %v", res, e.notes.imported)
	}
	if _, err := e.pool.Exec(t.Context(), `DELETE FROM uptime.monitors WHERE project_id = $1`, p.id); err != nil {
		t.Fatal(err)
	}

	res = imp(p.owner)
	skipped, notes := fmt.Sprint(res["skipped"]), fmt.Sprint(res["notes"])
	if res["created"] != 3.0 || res["channels"] != 2.0 || !strings.Contains(skipped, "Broker") || !strings.Contains(skipped, `"mqtt"`) ||
		!strings.Contains(skipped, "Bad RPC") {
		t.Fatalf("import: %v", res)
	}
	for _, want := range []string{`Notification "Mail"`, "Email channel", `Notification "Pager"`, `"pagerduty"`, "form-data", "RPC", `keyword "SERVING"`,
		"Mailer"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q: %s", want, notes)
		}
	}
	// Only notifications a monitor uses become channels.
	if got := strings.Join(e.notes.imported, "|"); got != "slack Ops Slack https://hooks.slack.com/services/T/B/x|webhook Hook https://hooks.example.com/k" {
		t.Fatalf("channels: %s", got)
	}
	byName := map[string]map[string]any{}
	for _, x := range e.must(200, "GET", p.api("/monitors"), p.owner, nil)["monitors"].([]any) {
		byName[x.(map[string]any)["name"].(string)] = x.(map[string]any)
	}
	site, mailer, rpc := byName["Site"], byName["Mailer"], byName["RPC"]
	if site["notifyMode"] != "only" || len(site["channelIds"].([]any)) != 2 {
		t.Fatalf("site channels: %v %v", site["notifyMode"], site["channelIds"])
	}
	if mailer["type"] != "smtp" || mailer["config"].(map[string]any)["security"] != "tls" || mailer["config"].(map[string]any)["port"] != 465.0 || mailer["notifyMode"] != "default" {
		t.Fatalf("smtp: %v", mailer)
	}
	if c := rpc["config"].(map[string]any); rpc["type"] != "grpc" || c["host"] != "rpc.example" || c["port"] != 50051.0 || c["tls"] != true {
		t.Fatalf("grpc: %v", rpc)
	}
}

func TestImportSecretsGroupsDryRun(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	group := e.create(p, map[string]any{"name": "Prod", "type": "group"})["id"].(string)
	// The API stays strict about a missing secret; followRedirects defaults to true there.
	e.must(422, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "x", "type": "http",
		"config": map[string]any{"url": "https://example.com", "authMethod": "bearer"}})
	if next := e.must(200, "GET", p.api("/cron/next?cron=0+3+*+*+*&timezone=Europe/Vienna"), p.owner, nil)["next"].([]any); len(next) != 3 ||
		!strings.Contains(next[0].(string), "T03:00:00+0") {
		t.Fatalf("cron next: %v", next)
	}
	e.must(422, "GET", p.api("/cron/next?cron=61+*+*+*+*"), p.owner, nil)
	e.must(422, "GET", p.api("/cron/next?cron=*+*+*+*+*&timezone=Mars/Base"), p.owner, nil)
	h := e.create(p, map[string]any{"name": "h", "type": "http", "config": map[string]any{"url": "https://example.com"}})
	if h["config"].(map[string]any)["followRedirects"] != true {
		t.Fatalf("followRedirects default: %v", h["config"])
	}
	// Off, then a PUT without the field (a GET omits false) keeps it off.
	put := map[string]any{"name": "h", "type": "http", "config": map[string]any{"url": "https://example.com", "followRedirects": false}}
	e.must(200, "PUT", p.api("/monitors/"+h["id"].(string)), p.owner, put)
	put["config"] = map[string]any{"url": "https://example.com"}
	if c := e.must(200, "PUT", p.api("/monitors/"+h["id"].(string)), p.owner, put)["monitor"].(map[string]any)["config"].(map[string]any); c["followRedirects"] != nil {
		t.Fatalf("followRedirects after PUT: %v", c)
	}
	data := `{"format":"pulseward-uptime","version":1,"monitors":[
		{"name":"api","type":"http","group":"Prod","config":{"url":"https://example.com","authMethod":"bearer","headers":[{"name":"X-Key"}]},"interval":60,"timeout":5,"colour":"red","size":1},
		{"name":"cron","type":"heartbeat","group":"Nope","interval":3600,"timeout":0},
		{"name":"bad","type":"tcp","config":{"port":0,"hots":"x"},"interval":5,"timeout":5}]}`
	body := map[string]any{"project": "web", "data": json.RawMessage(data)}
	dry := e.must(200, "POST", p.api("/monitors/import?dryRun=true"), p.owner, body)
	if dry["created"] != 2.0 || dry["dryRun"] != true || len(e.must(200, "GET", p.api("/monitors"), p.owner, nil)["monitors"].([]any)) != 2 {
		t.Fatalf("dry run: %v", dry)
	}
	res := e.must(200, "POST", p.api("/monitors/import"), p.owner, body)
	notes, skipped := fmt.Sprint(res["notes"]), fmt.Sprint(res["skipped"])
	if res["created"] != 2.0 || !strings.Contains(notes, `unknown fields "colour", "size" ignored`) || !strings.Contains(notes, `unknown fields "config.hots" ignored`) || !strings.Contains(notes, "enter header X-Key, bearerToken") ||
		!strings.Contains(notes, `group "Nope" not found`) || !strings.Contains(skipped, "config.host: ") || !strings.Contains(skipped, "; config.port: ") ||
		!strings.Contains(skipped, "; interval: ") {
		t.Fatalf("import: %v", res)
	}
	byName := map[string]map[string]any{}
	for _, x := range res["monitors"].([]any) {
		byName[x.(map[string]any)["name"].(string)] = x.(map[string]any)
	}
	if !strings.HasPrefix(byName["cron"]["pushPath"].(string), "/api/v1/uptime/heartbeat/") || byName["api"]["paused"] != true {
		t.Fatalf("created: %v", res["monitors"])
	}
	api := e.must(200, "GET", p.api("/monitors/"+byName["api"]["id"].(string)), p.owner, nil)["monitor"].(map[string]any)
	if api["parentId"] != group || api["paused"] != true || api["config"].(map[string]any)["followRedirects"] != nil {
		t.Fatalf("imported monitor: %v", api)
	}
	if r := e.must(200, "GET", p.api("/incidents"), p.owner, nil); r["nextCursor"] != nil {
		t.Fatalf("incident cursor: %v", r)
	}
	e.must(422, "GET", p.api("/incidents?before=x"), p.owner, nil)
	e.must(200, "GET", p.api("/incidents?before=2026-01-01T00:00:00Z_"+group), p.owner, nil)
}
