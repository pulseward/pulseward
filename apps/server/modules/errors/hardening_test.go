// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// post sends body with the DSN header; ctx bounds how long it waits for memory.
func post(ctx context.Context, h http.Handler, w http.ResponseWriter, path, key string, body io.Reader, gz bool) {
	r := httptest.NewRequestWithContext(ctx, "POST", path, body)
	r.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
	if gz {
		r.Header.Set("Content-Encoding", "gzip")
	}
	h.ServeHTTP(w, r)
}

func TestIngestSizeLimits(t *testing.T) {
	e := setup(t)
	key, _, webID, _ := e.tenant()
	bomb := `{"extra":{"a":[` + strings.Repeat("{},", maxEventItem/3) + `{}]}}`
	for name, c := range map[string]struct{ path, body string }{
		"event item": {envelopePath, "{}\n{\"type\":\"event\"}\n" + bomb + "\n"},
		"store":      {"/ingest/errors/api/1/store/", bomb},
		"security":   {"/ingest/errors/api/1/security/", bomb},
		"items":      {envelopePath, "{}\n" + strings.Repeat("{\"type\":\"x\"}\n{}\n", maxItems+1)},
	} {
		rec := httptest.NewRecorder()
		post(t.Context(), e.h, rec, c.path, key, bytes.NewReader(compress(t, "gzip", []byte(c.body))), true)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	// A large legitimate envelope: an event over the stored size, 1000 spans and a 40 MB attachment.
	event := ev("TypeError", "large", nil)
	extra := map[string]any{}
	for i := range 90 {
		extra[fmt.Sprint("k", i)] = strings.Repeat("x", maxStringBytes)
	}
	event["extra"] = extra
	env := append(envelopeOf(event), strings.Repeat("{\"type\":\"span\"}\n{\"op\":\"db\"}\n", 1000)...)
	env = append(env, fmt.Sprintf("{\"type\":\"attachment\",\"length\":%d}\n", 40<<20)...)
	env = append(env, make([]byte, 40<<20)...)
	rec := httptest.NewRecorder()
	post(t.Context(), e.h, rec, envelopePath, key, bytes.NewReader(env), false)
	if rec.Code != 200 || e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID) != 1 {
		t.Fatalf("large envelope: %d %s", rec.Code, rec.Body)
	}
	if len(e.mod.projectMem) != 0 || !e.mod.mem.TryAcquire(memBudget) {
		t.Fatal("memory not released")
	}
}

func TestIngestMemoryBudget(t *testing.T) {
	e := setup(t)
	key, apiKey, webID, _ := e.tenant()
	send := func(key string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		rec := httptest.NewRecorder()
		post(ctx, e.h, rec, envelopePath, key, bytes.NewReader(envelopeOf(ev("E", "x", nil))), false)
		return rec
	}
	// web holds its whole part: refused once the wait is over, other projects go on.
	web := e.mod.charge(t.Context(), httptest.NewRecorder(), webID)
	if web.take(projectMemBudget) != nil {
		t.Fatal("could not hold the project's budget")
	}
	if rec := send(key); rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("project budget: %d %s", rec.Code, rec.Body)
	}
	if rec := send(apiKey); rec.Code != 200 {
		t.Fatalf("other project: %d %s", rec.Code, rec.Body)
	}
	// A request waiting for the budget goes on when it is free again.
	time.AfterFunc(100*time.Millisecond, web.release)
	if rec := send(key); rec.Code != 200 {
		t.Fatalf("after the wait: %d %s", rec.Code, rec.Body)
	}
	if !e.mod.mem.TryAcquire(memBudget) {
		t.Fatal("budget not free")
	}
	if rec := send(key); rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("global budget: %d %s", rec.Code, rec.Body)
	}
}

// slowBody fails like a connection whose read deadline passed; deadlineWriter records the deadlines set.
type slowBody struct{ first io.Reader }

func (s slowBody) Read(p []byte) (int, error) {
	if n, _ := s.first.Read(p); n > 0 {
		return n, nil
	}
	return 0, os.ErrDeadlineExceeded
}

type deadlineWriter struct {
	*httptest.ResponseRecorder
	set []time.Time
}

func (d *deadlineWriter) SetReadDeadline(t time.Time) error { d.set = append(d.set, t); return nil }

func TestIngestReadDeadline(t *testing.T) {
	e := setup(t)
	key, _, _, _ := e.tenant()
	for _, gz := range []bool{false, true} {
		body := envelopeOf(ev("E", "slow", nil))
		if gz {
			body = compress(t, "gzip", body)
		}
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		post(t.Context(), e.h, w, envelopePath, key, slowBody{bytes.NewReader(body[:len(body)/2])}, gz)
		if w.Code != http.StatusRequestTimeout || len(w.set) != 1 || time.Until(w.set[0]) > readTimeout {
			t.Errorf("gzip %v: %d %s, deadlines %v", gz, w.Code, w.Body, w.set)
		}
	}
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	post(t.Context(), e.h, w, envelopePath, key, bytes.NewReader(envelopeOf(ev("E", "ok", nil))), false)
	if w.Code != 200 || len(w.set) != 2 || !w.set[1].IsZero() {
		t.Errorf("%d, deadlines %v: must be cleared before the event is stored", w.Code, w.set)
	}
}

func TestCheckInRateLimit(t *testing.T) {
	a := newAlertEnv(t)
	hb := &fakeHeartbeats{}
	a.m.SetHeartbeats(hb)
	old := limits
	limits = ratelimit.New(0.1) // burst 1
	t.Cleanup(func() { limits = old })
	limits.Allow(a.webID, 1, time.Now()) // an error flood used up the events
	item := `{"type":"check_in"}` + "\n" + `{"monitor_slug":"nightly","status":"ok"}` + "\n"
	rec := httptest.NewRecorder()
	post(t.Context(), a.h, rec, envelopePath, a.key, strings.NewReader("{}\n"+strings.Repeat(item, 5)), false)
	if rec.Code != 200 || len(hb.got) != 1 || !strings.HasSuffix(rec.Header().Get("X-Sentry-Rate-Limits"), ":monitor:organization") {
		t.Fatalf("%d, %d check-ins, %q", rec.Code, len(hb.got), rec.Header().Get("X-Sentry-Rate-Limits"))
	}
}

// An event that waits for a merge holding its issue must land on the merged issue, not on a new
// one with a fingerprint that is an alias now.
func TestIngestDuringMerge(t *testing.T) {
	e := setup(t)
	key, _, webID, _ := e.tenant()
	event := func(fp string) []byte {
		return envelopeOf(ev("MergeRace", fp, map[string]any{"fingerprint": []string{fp}}))
	}
	for _, fp := range []string{"a", "a", "b"} {
		if r := e.send(envelopePath, key, event(fp)); r.code != 200 {
			t.Fatal(r)
		}
	}
	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // no-op after commit
	if _, _, _, err := merge(t.Context(), tx, webID, []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	done := make(chan result)
	go func() { done <- e.send(envelopePath, key, event("b")) }()
	select {
	case r := <-done:
		t.Fatalf("did not wait for the merge: %+v", r)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.code != 200 {
		t.Fatal(r)
	}
	if l := e.issues(webID); len(l) != 1 || l[0].Count != 4 {
		t.Fatalf("issues %+v", l)
	}
}

func TestFilterStatsDeletedProject(t *testing.T) {
	e := setup(t)
	_, _, webID, _ := e.tenant()
	gone := newUUID()
	now := time.Now()
	countFiltered(gone, filterLocalhost, now)
	countFiltered(webID, filterLocalhost, now)
	countFiltered(webID, filterLocalhost, now)
	for range 2 { // the second flush must not count anything again
		if err := e.mod.flushFilterStats(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(`SELECT COALESCE(sum(count), 0) FROM errors.filter_stats WHERE project_id = $1`, webID); n != 2 {
		t.Fatalf("count %d", n)
	}
	filterStats.Lock()
	defer filterStats.Unlock()
	for k := range filterStats.m {
		if k.project == gone {
			t.Fatal("counts of a deleted project kept")
		}
	}
}

// swapMaps gives the test its own source map cache.
func swapMaps(t *testing.T, capBytes int64) {
	old := maps
	maps = newMapCache(capBytes)
	t.Cleanup(func() { maps = old })
}

func TestSymbolicateKeepsBundleUsed(t *testing.T) {
	swapMaps(t, mapCacheBytes)
	s := smSetup(t)
	const id = "aaaaaaaa-0000-4000-8000-0000000000aa"
	mp, _ := os.ReadFile("testdata/sourcemaps/a.min.js.map")
	s.upload(s.upKey, testBundle(t, nil, testFile{"_/_/a.js.map", "~/a.js.map", "source_map", map[string]string{"debug-id": id}, mp}), "")
	file := "https://app.example.com/a.js"
	send := func() {
		t.Helper()
		if r := s.send(envelopePath, s.key, envelopeOf(jsEvent("a", file, "", map[string]any{"images": []any{map[string]any{"type": "sourcemap", "code_file": file, "debug_id": id}}}))); r.code != 200 {
			t.Fatal(r)
		}
	}
	send()
	if _, err := s.pool.Exec(t.Context(), `UPDATE errors.artifact_bundles SET last_used_at = now() - interval '2 days' WHERE project_id = $1`, s.webID); err != nil {
		t.Fatal(err)
	}
	if len(maps.items) == 0 {
		t.Fatal("map not cached")
	}
	for _, el := range maps.items { // time passes
		e := el.Value.(*cacheEntry)
		if left := time.Until(e.expires); left < 24*time.Hour || left > 26*time.Hour {
			t.Fatalf("cached map expires in %s", left)
		}
		e.expires = time.Now().Add(-time.Second)
	}
	send()
	if n := s.count(`SELECT count(*) FROM errors.artifact_bundles WHERE project_id = $1 AND last_used_at > now() - interval '1 hour'`, s.webID); n != 1 {
		t.Fatal("a map in use does not keep its bundle: retention would delete it")
	}
}

func TestSymbolicateBounds(t *testing.T) {
	s := smSetup(t)
	const id = "aaaaaaaa-0000-4000-8000-0000000000ab"
	s.upload(s.upKey, testBundle(t, nil, testFile{"_/_/a.js.map", "~/a.js.map", "source_map", map[string]string{"debug-id": id}, []byte("broken")}), "")
	var log bytes.Buffer
	s.mod.deps.Log = slog.New(slog.NewTextHandler(&log, nil))
	file := "https://app.example.com/a.js"
	raw := map[string]any{"debug_meta": map[string]any{"images": []any{map[string]any{"type": "sourcemap", "code_file": file, "debug_id": id}}}}
	frames := func(locs ...string) *normalized {
		st := &Stacktrace{}
		for _, l := range locs {
			st.Frames = append(st.Frames, Frame{AbsPath: l, Lineno: 1, Colno: 1})
		}
		return &normalized{Event: Event{Exceptions: []Exception{{Stacktrace: st}}}}
	}

	// Nothing fits the cache: the map of three frames is still loaded once.
	swapMaps(t, 0)
	s.mod.symbolicate(t.Context(), s.webID, raw, frames(file, file, file))
	if n := strings.Count(log.String(), "bad source map"); n != 1 {
		t.Errorf("map parsed %d times for one event", n)
	}

	swapMaps(t, mapCacheBytes)
	var locs []string
	for i := range 3 * maxEventMaps {
		locs = append(locs, fmt.Sprintf("https://app.example.com/%d.js", i))
	}
	n := frames(locs...)
	n.Release = "r1"
	s.mod.symbolicate(t.Context(), s.webID, nil, n)
	if len(maps.items) != maxEventMaps {
		t.Errorf("%d map lookups for one event", len(maps.items))
	}

	big := &sourceMap{contents: []string{strings.Repeat("x", 400)}}
	c := newMapCache(1000)
	c.put("big", "p", big)
	if _, ok := c.get("big"); !ok {
		t.Error("a map of nearly half the cache is not cached")
	}
	if _, _, err := decodeMappings(strings.Repeat("A,", maxSegments+1), 0, 0); err != errSegments {
		t.Errorf("mappings over the cap: %v", err)
	}
}

func TestNormalizeChainAndThreadCaps(t *testing.T) {
	st := map[string]any{"frames": []any{map[string]any{"function": "f"}}}
	var excs, ths []any
	for i := range 3 * maxThreads {
		excs = append(excs, map[string]any{"type": fmt.Sprint("E", i)})
		ths = append(ths, map[string]any{"id": float64(i), "stacktrace": st, "crashed": i == 3*maxThreads-1})
	}
	n := normalize(map[string]any{"exception": map[string]any{"values": excs}, "threads": map[string]any{"values": ths}}, "", time.Now())
	if len(n.Exceptions) != maxExceptions || n.Exceptions[maxExceptions-1].Type != fmt.Sprint("E", 3*maxThreads-1) {
		t.Errorf("%d exceptions, last %+v", len(n.Exceptions), n.Exceptions[len(n.Exceptions)-1])
	}
	if len(n.Threads) != maxThreads || !mainThread(n.Threads).Crashed || n.Threads[0].ID != "0" {
		t.Errorf("%d threads, main %+v", len(n.Threads), mainThread(n.Threads))
	}
}

// Incompressible long values of indexed columns exceed a btree row.
func TestIngestLongIndexedValues(t *testing.T) {
	e := setup(t)
	key, _, webID, _ := e.tenant()
	b := make([]byte, 6000)
	for i := range b {
		b[i] = byte('!' + rand.IntN(90))
	}
	long := string(b)
	trace := strings.Repeat("ab", 16)
	for name, extra := range map[string]map[string]any{
		"release":     {"release": long},
		"environment": {"environment": long},
		"trace":       {"contexts": map[string]any{"trace": map[string]any{"trace_id": long, "op": "x"}}},
		"valid trace": {"contexts": map[string]any{"trace": map[string]any{"trace_id": trace}}},
	} {
		if r := e.send(envelopePath, key, envelopeOf(ev("E", name, extra))); r.code != 200 {
			t.Errorf("%s: %d %s", name, r.code, r.body)
		}
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1 AND data->'contexts'->'trace'->>'trace_id' = $2`, webID, trace); n != 1 {
		t.Error("valid trace ID lost")
	}
	raw := testBundle(t, nil, testFile{"a.js", "~/" + long, "minified_source", nil, []byte("x")})
	if _, err := readBundle(raw, 1<<20); err == nil {
		t.Error("bundle with an unindexable URL accepted")
	}
}

func TestDuplicateEventNotMetered(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	key := e.ingestKey(o, "web")
	fu := &fakeUsage{over: map[string]bool{}, recorded: map[string]int64{}}
	e.m.deps.Usage = fu
	event := ev("TypeError", "again", nil)
	for range 3 {
		e.ingest(key, event)
	}
	if got := fu.recorded[o.id+"/errors/events"]; got != 1 {
		t.Fatalf("recorded %d events for one stored", got)
	}
}

// cancelNotifier cancels the request on its first notification, like a client that goes away.
type cancelNotifier struct {
	*fakeNotifier
	cancel context.CancelFunc
	failed int
}

func (c *cancelNotifier) Notify(ctx context.Context, org kernel.Org, ids []string, n kernel.Notification) error {
	c.cancel()
	if ctx.Err() != nil {
		c.failed++
		return ctx.Err()
	}
	return c.fakeNotifier.Notify(ctx, org, ids, n)
}

func TestAlertsSurviveClientGone(t *testing.T) {
	a := newAlertEnv(t)
	a.createRule(a.o, rule("one", a.ch, trig("new_issue")))
	a.createRule(a.o, rule("feedback", a.ch, trig("feedback")))
	report, _ := json.Marshal(map[string]any{"event_id": newID(), "name": "A", "email": "a@example.com", "comments": "broken"})
	for name, body := range map[string][]byte{
		"event":    envelopeOf(ev("TypeError", "gone", nil)),
		"feedback": append([]byte("{}\n{\"type\":\"user_report\"}\n"), append(report, '\n')...),
	} {
		ctx, cancel := context.WithCancel(t.Context())
		cn := &cancelNotifier{fakeNotifier: a.ntf, cancel: cancel}
		a.m.deps.Notify = cn
		before := len(a.ntf.events(a.o.id))
		post(ctx, a.h, httptest.NewRecorder(), envelopePath, a.key, bytes.NewReader(body), false)
		cancel()
		if cn.failed != 0 || len(a.ntf.events(a.o.id)) != before+1 {
			t.Errorf("%s: %d notifications failed with the request", name, cn.failed)
		}
	}
}
