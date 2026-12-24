// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

// allocated is what f allocates, in MiB.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return (b.TotalAlloc - a.TotalAlloc) >> 20
}

// A target decides neither how much memory a check takes nor whether its failure is recorded.
func TestHostileTargets(t *testing.T) {
	body := []byte(`{"a":1,"b":[` + strings.Repeat(`{"":0},`, (httpMaxBody-30)/7) + `0]}`)
	if mb := allocated(func() {
		if v, err := jsonPath(body, "a"); v != "1" || err != nil {
			t.Errorf("%q %v", v, err)
		}
	}); mb > 150 {
		t.Errorf("a 10 MiB JSON body took %d MiB", mb)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Read(make([]byte, 4096))
				_, _ = c.Write(binary.BigEndian.AppendUint32([]byte{'R'}, 600<<20))
				_, _ = c.Read(make([]byte, 1))
			}()
		}
	}()
	c := testChecker(t)
	sealed, _ := c.sealer.Seal("postgres://u:p@" + ln.Addr().String() + "/d?sslmode=disable")
	if mb := allocated(func() {
		if r := c.run(context.Background(), monitor{Type: "postgres", Config: config{ConnectionString: sealed}, Interval: 60, Timeout: 2}); r.Status != resDown {
			t.Errorf("%+v", r)
		}
	}); mb > 20 {
		t.Errorf("an announced message took %d MiB", mb)
	}

	var got http.Header
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer other.Close()
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer first.Close()
	token, _ := c.sealer.Seal("token")
	if r := c.run(context.Background(), httpMon(first.URL, config{AuthMethod: "bearer", BearerToken: token, FollowRedirects: true})); r.Status != resUp || got.Get("Authorization") != "" {
		t.Errorf("%+v, another port got %q", r, got.Get("Authorization"))
	}
}

func TestJSONPath(t *testing.T) {
	const body = `{"a":{"b":[1,{"c":"x"},null]},"n":1.50,"o":{"z":1,"y":[2]},"d":1,"d":2,"e":null}`
	for path, want := range map[string]string{"a.b[0]": "1", "$.a.b[1].c": "x", "a.b[2]": "null", "n": "1.50", "o": `{"y":[2],"z":1}`, "d": "2", "e": "null"} {
		if got, err := jsonPath([]byte(body), path); got != want || err != nil {
			t.Errorf("%s: %q %v, want %q", path, got, err, want)
		}
	}
	for _, path := range []string{"x", "a.b[3]", "a.b[-1]", "a.b.c", "n.x", "a.b[1].d"} {
		if got, err := jsonPath([]byte(body), path); err == nil {
			t.Errorf("%s: %q, want an error", path, got)
		}
	}
	if _, err := jsonPath([]byte(`{"a":1`), "a"); err == nil {
		t.Error("cut JSON accepted")
	}
}

func TestBinaryTextIsRecorded(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("bad\x00gate\xffway")) }))
	defer srv.Close()
	id := e.create(p, map[string]any{"name": "A", "type": "http", "retries": 0, "config": map[string]any{"url": srv.URL, "keyword": "all good"}})["id"].(string)
	e.tick(id)
	if s, open := e.monitorStatus(id); s != "down" || open != 1 {
		t.Errorf("%s, %d incidents", s, open)
	}
	push := e.create(p, map[string]any{"name": "B", "type": "heartbeat", "interval": 60})["pushPath"].(string)
	for _, r := range [][2]string{{push, "log\x00line"}, {push + "?msg=a%00b", ""}, {push + "?msg=a%ffb", ""}} {
		if rec := e.raw("POST", r[0], r[1]); rec.Code != 200 {
			t.Errorf("%q: %d %s", r, rec.Code, rec.Body)
		}
	}
}

// More retries than before do not turn the failures of a monitor that is down into uptime.
func TestRetriesRaisedWhileDown(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	up, url := statusServer(t)
	up.Store(500)
	in := map[string]any{"project": "web", "name": "G", "type": "http", "interval": 60, "retries": 0, "config": map[string]any{"url": url}}
	id := e.create(p, in)["id"].(string)
	e.tick(id)
	in["retries"] = 5
	e.must(200, "PUT", p.api("/monitors/"+id), p.owner, in)
	e.tick(id)
	var good, bad int
	if err := e.pool.QueryRow(context.Background(), `SELECT up, down FROM uptime.daily_stats WHERE monitor_id = $1`, id).Scan(&good, &bad); err != nil || good != 0 || bad != 2 {
		t.Errorf("up %d, down %d, %v", good, bad, err)
	}
}

// Two children recovering at the same moment leave their group up.
func TestRollupConcurrent(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	ctx := context.Background()
	g := e.create(p, map[string]any{"name": "g", "type": "group"})["id"].(string)
	child := func(name string) string {
		return e.create(p, map[string]any{"name": name, "type": "http", "parentId": g, "config": map[string]any{"url": "https://e.example"}})["id"].(string)
	}
	a, b := child("a"), child("b")
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET status = 'down' WHERE id = ANY($1::uuid[])`, []string{a, b, g}); err != nil {
		t.Fatal(err)
	}
	t1, _ := e.pool.Begin(ctx)
	t2, _ := e.pool.Begin(ctx)
	_, _ = t1.Exec(ctx, `UPDATE uptime.monitors SET status = 'up' WHERE id = $1`, a)
	_, _ = t2.Exec(ctx, `UPDATE uptime.monitors SET status = 'up' WHERE id = $1`, b)
	if err := rollup(ctx, t1, g); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() { second <- rollup(ctx, t2, g) }()
	time.Sleep(200 * time.Millisecond)
	if err := t1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if err := t2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.monitorStatus(g); s != "up" {
		t.Errorf("group is %s", s)
	}
}

// A heartbeat whose deadline passed while nobody was running gets a new one instead of an alert.
func TestHeartbeatAfterOutage(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	ctx := context.Background()
	mo := e.create(p, map[string]any{"name": "job", "type": "heartbeat", "interval": 60, "retries": 0})
	id := mo["id"].(string)
	e.raw("POST", mo["pushPath"].(string), "")
	late := func() {
		if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if err := e.mod.dispatch(ctx); err != nil {
			t.Fatal(err)
		}
		e.mod.wg.Wait()
	}
	late()
	var next time.Time
	if err := e.pool.QueryRow(ctx, `SELECT next_check_at FROM uptime.monitors WHERE id = $1 AND lease_until IS NULL`, id).Scan(&next); err != nil || time.Until(next) < 50*time.Second {
		t.Fatalf("next %v %v", next, err)
	}
	if s, open := e.monitorStatus(id); s != "up" || open != 0 {
		t.Fatalf("after the outage: %s, %d incidents", s, open)
	}
	e.mod.resumedAt = time.Now().Add(-time.Hour) // running for long: a miss is a miss
	late()
	if s, open := e.monitorStatus(id); s != "down" || open != 1 {
		t.Errorf("missed: %s, %d incidents", s, open)
	}
}

// An organization with many due monitors does not keep another's waiting.
func TestDispatchFairness(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	big, small := e.project(), e.project()
	_, url := statusServer(t)
	add := func(p proj) string {
		return e.create(p, map[string]any{"name": "m", "type": "http", "config": map[string]any{"url": url}})["id"].(string)
	}
	for range 5 {
		add(big)
	}
	id := add(small)
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = now() - CASE WHEN id = $1 THEN interval '1 second' ELSE interval '1 minute' END`, id); err != nil {
		t.Fatal(err)
	}
	e.mod.slots = make(chan struct{}, 2)
	if err := e.mod.dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	e.mod.wg.Wait()
	if s, _ := e.monitorStatus(id); s != "up" {
		t.Errorf("the other organization's monitor is %s", s)
	}
}
