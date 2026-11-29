// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLineDiff(t *testing.T) {
	diff, added, removed := lineDiff("a\nb\nc\nd\ne", "a\nb\nX\nY\nd\ne")
	if want := "  a\n  b\n- c\n+ X\n+ Y\n  d\n  e"; diff != want || added != 2 || removed != 1 {
		t.Fatalf("diff %q +%d -%d", diff, added, removed)
	}
	if c := compareContent([]byte("x\x00y"), nil); c.Text != nil || c.Size != 3 {
		t.Fatalf("binary content kept as text: %+v", c)
	}
	a, b := compareContent([]byte("v1 at 10:01"), []string{`\d\d:\d\d`}), compareContent([]byte("v1 at 10:02"), []string{`\d\d:\d\d`})
	if a.Hash != b.Hash {
		t.Fatal("ignored matches still compared")
	}
}

func TestChangeMonitor(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1"}})
	var page atomic.Value
	page.Store("<h1>Prices</h1>\n<p>10 EUR</p>\n<footer>rendered 12:00:01</footer>")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(page.Load().(string))) }))
	defer target.Close()

	code, body := e.do("POST", p.api("/monitors"), p.owner, map[string]any{"name": "x", "type": "change", "config": map[string]any{"url": target.URL, "ignore": []string{"("}}})
	if code != 422 || !strings.Contains(string(body), "config.ignore") {
		t.Fatalf("bad pattern: %d %s", code, body)
	}
	mon := e.create(p, map[string]any{"name": "Prices", "type": "change", "config": map[string]any{"url": target.URL, "ignore": []string{`rendered [\d:]+`}}})
	id := mon["id"].(string)
	// Created in the dashboard: due at once.
	var due time.Time
	_ = e.pool.QueryRow(t.Context(), `SELECT next_check_at FROM uptime.monitors WHERE id = $1`, id).Scan(&due)
	if time.Until(due) > time.Second {
		t.Fatalf("first check in %s", time.Until(due))
	}

	e.tick(id) // baseline
	page.Store("<h1>Prices</h1>\n<p>10 EUR</p>\n<footer>rendered 12:05:00</footer>")
	e.tick(id) // only the ignored part changed
	if ev := e.notes.events(); strings.Contains(ev, "content.changed") {
		t.Fatalf("baseline or ignored change alerted: %s", ev)
	}
	page.Store("<h1>Prices</h1>\n<p>12 EUR</p>\n<footer>rendered 12:10:00</footer>")
	e.tick(id)
	if s, _ := e.monitorStatus(id); s != "up" || !strings.Contains(e.notes.events(), "content.changed") {
		t.Fatalf("status %s, events %s", s, e.notes.events())
	}
	n := e.notes.sent[len(e.notes.sent)-1]
	if !strings.Contains(n.Body, "- <p>10 EUR</p>") || !strings.Contains(n.Body, "+ <p>12 EUR</p>") {
		t.Fatalf("alert body: %q", n.Body)
	}
	changes := e.must(200, "GET", p.api("/monitors/"+id+"/changes"), p.owner, nil)["changes"].([]any)
	if len(changes) != 1 || changes[0].(map[string]any)["added"].(float64) != 1 {
		t.Fatalf("changes: %v", changes)
	}

	// Another org's owner cannot read them.
	other := e.project()
	if code, _ := e.do("GET", "/api/v1/orgs/"+other.org+"/uptime/monitors/"+id+"/changes", other.owner, nil); code != 404 {
		t.Fatalf("foreign changes: %d", code)
	}
}
