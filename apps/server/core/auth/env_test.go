package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeTenancy knows no tenants; invites maps invitation tokens to emails.
type fakeTenancy struct{ invites map[string]string }

func (fakeTenancy) Org(context.Context, string) (kernel.Org, error) {
	return kernel.Org{}, kernel.ErrNotFound
}
func (fakeTenancy) Project(context.Context, kernel.Org, string) (kernel.Project, error) {
	return kernel.Project{}, kernel.ErrNotFound
}
func (fakeTenancy) Can(context.Context, kernel.Principal, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
}
func (f fakeTenancy) InvitationEmail(_ context.Context, tok string) (string, error) {
	if e, ok := f.invites[tok]; ok {
		return e, nil
	}
	return "", kernel.ErrNotFound
}
func (fakeTenancy) ResolveKey(context.Context, string, kernel.KeyKind, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}

type recAuditor struct {
	mu     sync.Mutex
	events []kernel.AuditEvent
	actors []string
}

func (a *recAuditor) Record(ctx context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := kernel.PrincipalFrom(ctx)
	a.events = append(a.events, e)
	a.actors = append(a.actors, p.UserID)
}

func (a *recAuditor) has(action string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Action == action {
			return true
		}
	}
	return false
}

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	srv   *httptest.Server
	mod   *Module
	audit *recAuditor
}

// newEnv resets the auth schema in TEST_DATABASE_URL and serves the module through a real
// kernel.Platform. tweak may change the config (providers, open sign-up) before New.
func newEnv(t *testing.T, invites map[string]string, tweak func(*Config)) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, "auth_reset", fstest.MapFS{}); err != nil { // creates schema_migrations
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS auth CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.schema_migrations WHERE scope = 'auth'`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	aud := &recAuditor{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud}
	cfg := Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: srv.URL}
	if tweak != nil {
		tweak(&cfg)
	}
	ten := fakeTenancy{invites}
	m := New(deps, ten, cfg)
	p := kernel.NewPlatform(deps, mux)
	p.SetCore(m, ten, ten)
	if err := p.Add(m); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, pool: pool, srv: srv, mod: m, audit: aud}
}

type client struct {
	t    *testing.T
	base string
	http *http.Client
	xrw  bool
}

// client returns a browser-like client with its own cookie jar; it does not follow redirects.
func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: e.t, base: e.srv.URL, xrw: true, http: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// do sends a JSON request and returns the status and the raw body.
func (c *client) do(method, path string, body any) (int, string) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	if c.xrw {
		req.Header.Set("X-Requested-With", "pulseward")
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode == http.StatusFound {
		return res.StatusCode, res.Header.Get("Location")
	}
	return res.StatusCode, string(b)
}

// must asserts the status and that the body contains want, and returns the decoded body.
func (c *client) must(wantStatus int, want, method, path string, body any) map[string]any {
	c.t.Helper()
	status, raw := c.do(method, path, body)
	if status != wantStatus || !strings.Contains(raw, want) {
		c.t.Fatalf("%s %s: got %d %s, want %d containing %q", method, path, status, raw, wantStatus, want)
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func (c *client) cookie(name string) string {
	u, _ := url.Parse(c.base)
	for _, ck := range c.http.Jar.Cookies(u) {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

const pw = "a long enough password"

func (e *env) setupAdmin() *client {
	c := e.client()
	c.must(200, `"ok"`, "POST", "/api/v1/auth/setup", map[string]string{"name": "Admin", "email": "admin@example.com", "password": pw})
	return c
}

func (fakeTenancy) ProjectsWith(context.Context, kernel.Principal, string, kernel.Org) ([]kernel.Project, error) {
	return nil, nil
}
