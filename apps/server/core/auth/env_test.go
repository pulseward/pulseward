// SPDX-License-Identifier: AGPL-3.0-only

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
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/mail"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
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
func (fakeTenancy) UserCan(context.Context, string, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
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

// RemoveUser refuses the user "owner@example.com" as an organization's only owner.
func (fakeTenancy) RemoveUser(_ context.Context, _ pgx.Tx, _, email string) (func(), error) {
	if email == "owner@example.com" {
		return nil, kernel.Errorf(http.StatusConflict, "last_owner", "You are the only owner of Acme.")
	}
	return func() {}, nil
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

// hasMeta reports whether an event of action carries meta key = v.
func (a *recAuditor) hasMeta(action, key string, v any) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Action == action && e.Meta[key] == v {
			return true
		}
	}
	return false
}

// fakeMailer records mail; disabled unless enabled is set.
type fakeMailer struct {
	mu      sync.Mutex
	enabled bool
	sent    []kernel.Mail
	sendErr error // returned by SendNow
}

func (f *fakeMailer) Enabled() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.enabled }
func (f *fakeMailer) Send(_ context.Context, m kernel.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enabled {
		f.sent = append(f.sent, m)
	}
	return nil
}
func (f *fakeMailer) SendNow(_ context.Context, m kernel.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, m)
	return nil
}
func (f *fakeMailer) Status() (string, string) {
	return "smtp.example.com:587", "Pulseward <pw@example.com>"
}
func (f *fakeMailer) Settings() mail.Settings {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.enabled {
		return mail.Settings{}
	}
	return mail.Settings{Enabled: true, Host: "smtp.example.com", Port: 587, From: "Pulseward <pw@example.com>", TLS: "starttls"}
}
func (f *fakeMailer) Save(_ context.Context, in mail.SettingsInput) (mail.Settings, error) {
	f.mu.Lock()
	f.enabled = in.Host != ""
	f.mu.Unlock()
	return f.Settings(), nil
}

func (f *fakeMailer) all() []kernel.Mail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kernel.Mail(nil), f.sent...)
}

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	srv   *httptest.Server
	mod   *Module
	audit *recAuditor
	mail  *fakeMailer
}

// newEnv resets the auth schema in the test database and serves the module through a real
// kernel.Platform. tweak may change the config (providers, open sign-up) before New.
func newEnv(t *testing.T, invites map[string]string, tweak func(*Config)) *env {
	t.Helper()
	dsn := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	dbtest.Reset(t, pool)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	aud := &recAuditor{}
	fm := &fakeMailer{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud, Mail: fm}
	cfg := Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: srv.URL}
	if tweak != nil {
		tweak(&cfg)
	}
	ten := fakeTenancy{invites}
	m := New(deps, ten, cfg)
	m.SetMail(fm)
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
	return &env{t: t, pool: pool, srv: srv, mod: m, audit: aud, mail: fm}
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
