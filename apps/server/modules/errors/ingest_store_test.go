// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakeAuth struct{}

func (fakeAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	if id := r.Header.Get("X-Test-User"); id != "" {
		return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
	}
	return kernel.Principal{}, kernel.ErrUnauthenticated
}

type noAudit struct{}

func (noAudit) Record(context.Context, kernel.AuditEvent) {}

// other is a second product module, to issue keys that must not open errors ingestion.
type other struct{}

func (other) Info() kernel.Info                { return kernel.Info{ID: "other", Label: "Other"} }
func (other) Migrations() fs.FS                { return nil }
func (other) Register(*kernel.Router) error    { return nil }
func (other) Permissions() []kernel.Permission { return nil }

type env struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	mod  *Module
}

func setup(t *testing.T) *env {
	t.Helper()
	url := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: noAudit{}}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(fakeAuth{}, ten, ten)
	mod := New(deps)
	if err := p.Add(au, ten, mod, other{}); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, mod: mod}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) api(method, path, user string, body any) map[string]any {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Requested-With", "pulseward")
	req.Header.Set("X-Test-User", user)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		e.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// tenant creates an org with projects "web" and "api" and returns an errors key per project,
// the web project's ID and a key for another module.
func (e *env) tenant() (webKey, apiKey, webID, otherKey string) {
	e.t.Helper()
	var user string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, 'T') RETURNING id::text`,
		uniq()+"@example.com").Scan(&user); err != nil {
		e.t.Fatal(err)
	}
	slug := "e-" + uniq()
	e.api("POST", "/api/v1/orgs", user, map[string]string{"name": slug, "slug": slug})
	keys := map[string]string{}
	for _, p := range []string{"web", "api"} {
		e.api("POST", "/api/v1/orgs/"+slug+"/projects", user, map[string]string{"name": p, "slug": p})
		r := e.api("POST", "/api/v1/orgs/"+slug+"/projects/"+p+"/keys", user, map[string]string{"name": "k", "module": "errors"})
		keys[p] = r["secret"].(string)
	}
	if err := e.pool.QueryRow(context.Background(), `SELECT p.id::text FROM tenancy.projects p
		JOIN tenancy.organizations o ON o.id = p.org_id WHERE o.slug = $1 AND p.slug = 'web'`, slug).Scan(&webID); err != nil {
		e.t.Fatal(err)
	}
	r := e.api("POST", "/api/v1/orgs/"+slug+"/projects/web/keys", user, map[string]string{"name": "o", "module": "other"})
	return keys["web"], keys["api"], webID, r["secret"].(string)
}

type result struct {
	code int
	body string
	hdr  http.Header
}

func (e *env) send(path, key string, body []byte, hdr ...string) result {
	e.t.Helper()
	req := httptest.NewRequest("POST", path, bytes.NewReader(body))
	if key != "" {
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key+", sentry_client=test/1.0")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return result{rec.Code, rec.Body.String(), rec.Header()}
}

const envelopePath = "/ingest/errors/api/1/envelope/"

func envelopeOf(event map[string]any) []byte {
	b, _ := json.Marshal(event)
	return []byte(`{"sent_at":"2026-11-22T12:00:00Z"}` + "\n" + `{"type":"event"}` + "\n" + string(b) + "\n")
}

func newID() string { return newEventID() }

func ev(typ, value string, extra map[string]any) map[string]any {
	m := map[string]any{"event_id": newID(), "exception": map[string]any{"values": []any{map[string]any{"type": typ, "value": value,
		"stacktrace": map[string]any{"frames": []any{map[string]any{"filename": "app.js", "function": "run", "in_app": true, "lineno": 1.0}}}}}}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

type issueRow struct {
	ID, Title, Status, Level, FirstRelease, LastRelease string
	Number, Count                                       int64
	ChangedAt                                           *time.Time
}

func (e *env) issues(projectID string) []issueRow {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id::text, title, status, level, first_release, last_release, number, event_count, status_changed_at
		FROM errors.issues WHERE project_id = $1 ORDER BY number`, projectID)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []issueRow
	for rows.Next() {
		var r issueRow
		if err := rows.Scan(&r.ID, &r.Title, &r.Status, &r.Level, &r.FirstRelease, &r.LastRelease, &r.Number, &r.Count, &r.ChangedAt); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (e *env) count(sql string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestIngestPersistence(t *testing.T) {
	e := setup(t)
	webKey, apiKey, webID, otherKey := e.tenant()
	want := func(r result, code int) {
		t.Helper()
		if r.code != code {
			t.Fatalf("got %d %s, want %d", r.code, r.body, code)
		}
	}

	// Real SDK payload, then the same error again with another value: one issue, two events.
	raw, _ := os.ReadFile("testdata/node.json")
	r := e.send(envelopePath, webKey, []byte("{}\n{\"type\":\"event\",\"length\":"+fmt.Sprint(len(raw))+"}\n"+string(raw)))
	want(r, 200)
	if r.body != `{"id":"a3c1e2d4b5f647898abcdef012345678"}`+"\n" {
		t.Errorf("body %s", r.body)
	}
	first := ev("TypeError", "a is undefined", map[string]any{"release": "1.0", "environment": "staging", "level": "warning"})
	want(e.send(envelopePath, webKey, envelopeOf(first)), 200)
	want(e.send(envelopePath, webKey, envelopeOf(ev("TypeError", "b is undefined", map[string]any{"release": "1.1"}))), 200)
	is := e.issues(webID)
	if len(is) != 2 || is[0].Number != 1 || is[1].Number != 2 || is[1].Count != 2 || is[1].FirstRelease != "1.0" || is[1].LastRelease != "1.1" ||
		is[1].Level != "error" || is[1].Title != "TypeError: a is undefined" { // first event's title, highest level

		t.Fatalf("issues %+v", is)
	}
	if n := e.count(`SELECT count(*) FROM errors.issue_environments WHERE issue_id = $1`, is[1].ID); n != 2 {
		t.Errorf("environments %d", n)
	}
	if n := e.count(`SELECT event_count FROM errors.issue_environments WHERE issue_id = $1 AND environment = 'production'`, is[1].ID); n != 1 {
		t.Errorf("production count %d", n)
	}
	if n := e.count(`SELECT count(*) FROM errors.releases WHERE project_id = $1 AND version IN ('1.0', '1.1', 'api@2.0.0')`, webID); n != 3 {
		t.Errorf("releases %d", n)
	}

	// Duplicate event_id: 200, nothing counted twice.
	want(e.send(envelopePath, webKey, envelopeOf(first)), 200)
	if is := e.issues(webID); is[1].Count != 2 || e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID) != 3 {
		t.Errorf("duplicate counted: %+v", is)
	}

	// Regression: resolved -> unresolved; ignored stays ignored.
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE errors.issues SET status = 'resolved', status_changed_at = now() - interval '1 day' WHERE id = $1`, is[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE errors.issues SET status = 'ignored' WHERE id = $1`, is[0].ID); err != nil {
		t.Fatal(err)
	}
	want(e.send(envelopePath, webKey, envelopeOf(ev("TypeError", "c", nil))), 200)
	want(e.send(envelopePath, webKey, raw), 400) // a bare event is not an envelope
	r = e.send("/ingest/errors/api/1/store/", webKey, bytes.ReplaceAll(raw, []byte("a3c1e2d4"), []byte("b3c1e2d4")))
	want(r, 200)
	is = e.issues(webID)
	if is[1].Status != "unresolved" || is[1].ChangedAt == nil || time.Since(*is[1].ChangedAt) > time.Minute || is[0].Status != "ignored" || is[0].Count != 2 {
		t.Errorf("regression %+v", is)
	}

	// Keys: another project's key writes there; another module's key and no key get 401.
	want(e.send(envelopePath, apiKey, envelopeOf(ev("TypeError", "a", nil))), 200)
	if len(e.issues(webID)) != 2 || e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID) != 5 {
		t.Error("project B key wrote to project A")
	}
	want(e.send(envelopePath, otherKey, envelopeOf(ev("E", "x", nil))), 401)
	want(e.send(envelopePath, "", envelopeOf(ev("E", "x", nil))), 401)
	want(e.send("/ingest/errors/api/abc/envelope/", webKey, envelopeOf(ev("E", "x", nil))), 404)

	// Key locations end to end, compression, discarded item types, unsupported encoding.
	want(e.send("/ingest/errors/api/1/envelope?sentry_key="+webKey, "", envelopeOf(ev("E", "q", nil))), 200)
	body := compress(t, "br", []byte(`{"dsn":"http://`+webKey+`@localhost/ingest/errors/1"}`+"\n"+`{"type":"event"}`+"\n"+`{"message":"via tunnel"}`))
	want(e.send(envelopePath, "", body, "Content-Encoding", "br"), 200)
	want(e.send(envelopePath, webKey, compress(t, "gzip", envelopeOf(ev("E", "gz", nil))), "Content-Encoding", "gzip"), 200)
	before := e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID)
	r = e.send(envelopePath, webKey, []byte("{\"event_id\":\"5d1f3a7c9b2e4f60a1b2c3d4e5f60718\"}\n{\"type\":\"session\"}\n{}\n{\"type\":\"transaction\"}\n{}\n{\"type\":\"client_report\"}\n{}"))
	want(r, 200)
	if r.body != `{"id":"5d1f3a7c9b2e4f60a1b2c3d4e5f60718"}`+"\n" || e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID) != before {
		t.Errorf("non-event items: %s", r.body)
	}
	want(e.send(envelopePath, webKey, []byte("x"), "Content-Encoding", "zstd"), 415)
	want(e.send(envelopePath, webKey, []byte("junk")), 400)

	// Stored data is the normalized, scrubbed event.
	var data string
	if err := e.pool.QueryRow(ctx, `SELECT data::text FROM errors.events WHERE project_id = $1 AND event_id = 'a3c1e2d4b5f647898abcdef012345678'`, webID).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "sk_live_123") || !strings.Contains(data, `"eventId": "a3c1e2d4b5f647898abcdef012345678"`) {
		t.Errorf("stored data %s", data)
	}
}

func TestIngestRateLimit(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	// Overdraw the bucket by rate-1 tokens: the next event waits just under a second (Retry-After 1).
	limits.Allow(webID, int(11*envRate()-1), time.Now())
	r := e.send(envelopePath, webKey, envelopeOf(ev("E", "x", nil)))
	if r.code != 429 || r.hdr.Get("Retry-After") != "1" || r.hdr.Get("X-Sentry-Rate-Limits") != "1::organization" {
		t.Fatalf("got %d %v", r.code, r.hdr)
	}
	if len(e.issues(webID)) != 0 {
		t.Error("limited event stored")
	}
}

func TestRetention(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	ctx := context.Background()
	for _, v := range []string{"old", "mixed", "mixed", "new"} {
		if r := e.send(envelopePath, webKey, envelopeOf(ev("E"+v, v, map[string]any{"release": v}))); r.code != 200 {
			t.Fatal(r.body)
		}
	}
	old := time.Now().AddDate(0, 0, -100)
	// "old": issue, event and release past the cutoff. "mixed": one old and one recent event.
	for _, q := range []string{
		`UPDATE errors.events SET received_at = $2 WHERE project_id = $1 AND release = 'old'`,
		`UPDATE errors.events SET received_at = $2 WHERE id = (SELECT min(id::text)::uuid FROM errors.events WHERE project_id = $1 AND release = 'mixed')`,
		`UPDATE errors.issues SET last_seen = $2 WHERE project_id = $1 AND type IN ('Eold', 'Emixed')`,
		`UPDATE errors.releases SET last_seen = $2 WHERE project_id = $1 AND version = 'old'`,
	} {
		if _, err := e.pool.Exec(ctx, q, webID, old); err != nil {
			t.Fatal(err)
		}
	}
	ev, is, rel, err := e.mod.retain(ctx, time.Now().AddDate(0, 0, -90))
	if err != nil || ev < 2 || is < 1 || rel < 1 {
		t.Fatalf("retain = %d %d %d %v", ev, is, rel, err)
	}
	var types []string
	for _, i := range e.issues(webID) {
		types = append(types, i.Title)
	}
	if strings.Join(types, ",") != "Emixed: mixed,Enew: new" {
		t.Errorf("issues left %v", types)
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, webID); n != 2 {
		t.Errorf("events left %d", n)
	}
	if n := e.count(`SELECT count(*) FROM errors.releases WHERE project_id = $1`, webID); n != 2 {
		t.Errorf("releases left %d", n)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := e.mod.runRetention(cctx); err != nil {
		t.Errorf("runRetention on cancelled ctx: %v", err)
	}
}

// Release counts are buffered after the commit and flushed later (countRelease): the row exists
// with the event, the counts follow the flush, a duplicate event counts nothing.
func TestReleaseCountsBuffered(t *testing.T) {
	e := setup(t)
	key, _, webID, _ := e.tenant()
	dup := ev("TypeError", "x", map[string]any{"release": "r1"})
	for _, m := range []map[string]any{dup, dup, ev("TypeError", "x", map[string]any{"release": "r1"})} {
		if r := e.send(envelopePath, key, envelopeOf(m)); r.code != 200 {
			t.Fatalf("send: %d %s", r.code, r.body)
		}
	}
	count := func() (n int64) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), `SELECT event_count FROM errors.releases WHERE project_id = $1 AND version = 'r1'`,
			webID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	if err := e.mod.flushReleaseCounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Another test's flush may have written them already; together they are the two events.
	if after := count(); after != 2 || before != 0 && before != 2 {
		t.Fatalf("event_count before flush %d, after %d, want 2", before, after)
	}
}
