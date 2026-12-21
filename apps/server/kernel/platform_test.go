// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeCore: user "u1" (cookie "s=u1") is a member of org "acme" with permission "demo.items.view"
// in project "web" only. Key "k1" belongs to acme/web. Org "strict" requires 2FA, which u1 lacks.
type fakeCore struct{}

func (fakeCore) Authenticate(r *http.Request) (Principal, error) {
	if k := BearerKey(r); k != "" {
		if k == "t1" { // u1's API token
			return Principal{Kind: PrincipalUser, UserID: "u1", TokenID: "t1", Scopes: []string{"*"}}, nil
		}
		return Principal{}, ErrUnauthenticated
	}
	if c, err := r.Cookie("s"); err == nil && c.Value == "u1" {
		return Principal{Kind: PrincipalUser, UserID: "u1"}, nil
	}
	return Principal{}, ErrUnauthenticated
}

func (fakeCore) ResolveKey(_ context.Context, module string, kind KeyKind, raw string) (Principal, Org, Project, error) {
	if (raw == "k1" && module == "demo" && kind == KeyIngest) || (raw == "k-other" && module == "other") || (raw == "k-up" && module == "demo" && kind == KeyUpload) {
		return Principal{Kind: PrincipalKey, KeyID: "k1"}, Org{ID: "o1", Slug: "acme"}, Project{ID: "p1", OrgID: "o1", Slug: "web"}, nil
	}
	if raw == "k-dbdown" {
		return Principal{}, Org{}, Project{}, errors.New("connection refused")
	}
	return Principal{}, Org{}, Project{}, ErrUnauthenticated
}

func (fakeCore) Org(_ context.Context, slug string) (Org, error) {
	if slug == "acme" || slug == "strict" || slug == "sso" {
		return Org{ID: "o-" + slug, Slug: slug}, nil
	}
	return Org{}, ErrNotFound
}

func (fakeCore) Project(_ context.Context, org Org, slug string) (Project, error) {
	if slug == "web" || slug == "api" {
		return Project{ID: "p-" + slug, OrgID: org.ID, Slug: slug}, nil
	}
	return Project{}, ErrNotFound
}

func (fakeCore) UserCan(context.Context, string, string, Org, *Project) (bool, error) {
	return false, nil
}

func (fakeCore) Can(_ context.Context, p Principal, perm string, org Org, project *Project) (bool, error) {
	if org.Slug == "strict" && !p.TwoFactor {
		return false, ErrTwoFactorRequired
	}
	if org.Slug == "sso" && p.Method != "oauth:okta" {
		return false, ErrSignInMethod
	}
	return p.UserID == "u1" && perm == "demo.items.view" && project != nil && project.Slug == "web", nil
}

// ProjectsWith: u1 sees "web" and "api" in acme (api only by perm demo.items.view), u2 none.
func (f fakeCore) ProjectsWith(ctx context.Context, p Principal, perm string, org Org) ([]Project, error) {
	if org.Slug == "strict" && !p.TwoFactor {
		return nil, ErrTwoFactorRequired
	}
	if p.UserID != "u1" || perm != "demo.items.view" || org.Slug != "acme" {
		return nil, nil
	}
	return []Project{{ID: "p-api", OrgID: org.ID, Slug: "api"}, {ID: "p-web", OrgID: org.ID, Slug: "web"}}, nil
}

func (fakeCore) InvitationEmail(context.Context, string) (string, error) { return "", ErrNotFound }

type demo struct{ register func(r *Router) }

func (demo) Info() Info        { return Info{ID: "demo", Label: "Demo"} }
func (demo) Migrations() fs.FS { return nil }
func (demo) Permissions() []Permission {
	return []Permission{
		{Key: "demo.items.view", Label: "View items", Scope: ScopeProject, MinRole: RoleViewer},
		{Key: "demo.settings.manage", Label: "Manage settings", Scope: ScopeOrg, MinRole: RoleAdmin},
	}
}
func (d demo) Register(r *Router) error { d.register(r); return nil }

func newTestPlatform(t *testing.T, register func(r *Router)) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	p := NewPlatform(Deps{Log: slog.New(slog.DiscardHandler)}, mux)
	p.SetCore(fakeCore{}, fakeCore{}, fakeCore{})
	if err := p.Add(demo{register}); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return mux
}

func ok(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, 200, map[string]string{"org": OrgFrom(r.Context()).Slug, "project": ProjectFrom(r.Context()).Slug})
	return nil
}

func TestRouter(t *testing.T) {
	h := newTestPlatform(t, func(r *Router) {
		r.Public("GET", "/ping", ok)
		r.User("POST", "/things", ok)
		r.UserOrToken("POST", "/mine", ok)
		r.Project("POST", "/items", "demo.items.view", ok)
		r.Org("GET", "/settings", "demo.settings.manage", ok)
		r.Project("GET", "/items", "demo.items.view", ok)
		r.OrgWide("GET", "/all", "demo.items.view", func(w http.ResponseWriter, r *http.Request) error {
			WriteJSON(w, 200, map[string]any{"org": OrgFrom(r.Context()).Slug, "projects": ProjectIDs(r.Context())})
			return nil
		})
		r.Ingest("POST", "/events", ok)
		r.Upload("POST", "/upload", BearerKey, ok)
		r.UploadAt("POST", "/api/0/demo-upload", BearerKey, ok)
		r.IngestAt("POST", "/demo.Service/Export", BearerKey, ok)
		r.PublicAt("GET", "/api/demo-push/{token}", ok)
		r.IngestWith("POST", "/custom", func(r *http.Request) string { return r.URL.Query().Get("key") }, ok)
	})
	cases := []struct {
		name, method, path, cookie, auth, xrw string
		want                                  int
		body                                  string
	}{
		{"public", "GET", "/api/v1/demo/ping", "", "", "", 200, ""},
		{"public at root", "GET", "/api/demo-push/abc", "", "", "", 200, ""},
		{"user without session", "POST", "/api/v1/demo/things", "", "", "pulseward", 401, "unauthenticated"},
		{"user without csrf header", "POST", "/api/v1/demo/things", "u1", "", "", 403, "csrf"},
		{"user ok", "POST", "/api/v1/demo/things", "u1", "", "pulseward", 200, ""},
		{"user route refuses api token", "POST", "/api/v1/demo/things", "", "Bearer t1", "", 403, "token_not_allowed"},
		{"user-or-token route with api token, no csrf header", "POST", "/api/v1/demo/mine", "", "Bearer t1", "", 200, ""},
		{"user-or-token route with session", "POST", "/api/v1/demo/mine", "u1", "", "pulseward", 200, ""},
		{"user-or-token route session needs csrf", "POST", "/api/v1/demo/mine", "u1", "", "", 403, "csrf"},
		{"project write with api token, no csrf header", "POST", "/api/v1/orgs/acme/projects/web/demo/items", "", "Bearer t1", "", 200, `"project":"web"`},
		{"invalid api token ignores session", "POST", "/api/v1/orgs/acme/projects/web/demo/items", "u1", "Bearer nope", "pulseward", 401, "unauthenticated"},
		{"project with permission", "GET", "/api/v1/orgs/acme/projects/web/demo/items", "u1", "", "", 200, `"project":"web"`},
		{"project without permission", "GET", "/api/v1/orgs/acme/projects/api/demo/items", "u1", "", "", 404, "not_found"},
		{"unknown project", "GET", "/api/v1/orgs/acme/projects/nope/demo/items", "u1", "", "", 404, "not_found"},
		{"unknown org", "GET", "/api/v1/orgs/nope/projects/web/demo/items", "u1", "", "", 404, "not_found"},
		{"org permission missing", "GET", "/api/v1/orgs/acme/demo/settings", "u1", "", "", 404, "not_found"},
		{"project route signed out", "GET", "/api/v1/orgs/acme/projects/web/demo/items", "", "", "", 401, ""},
		{"ingest without key", "POST", "/ingest/demo/events", "", "", "", 401, "invalid_key"},
		{"ingest with key", "POST", "/ingest/demo/events", "", "Bearer k1", "", 200, `"project":"web"`},
		{"ingest ignores session", "POST", "/ingest/demo/events", "u1", "", "pulseward", 401, ""},
		{"ingest while the key lookup fails", "POST", "/ingest/demo/events", "", "Bearer k-dbdown", "", 503, "unavailable"},
		{"ingest with wrong key", "POST", "/ingest/demo/events", "", "Bearer nope", "", 401, "invalid_key"},
		{"ingest with another module's key", "POST", "/ingest/demo/events", "", "Bearer k-other", "", 401, "invalid_key"},
		{"upload with upload key", "POST", "/ingest/demo/upload", "", "Bearer k-up", "", 200, `"project":"web"`},
		{"upload at root with upload key", "POST", "/api/0/demo-upload", "", "Bearer k-up", "", 200, `"project":"web"`},
		{"upload at root with ingest key", "POST", "/api/0/demo-upload", "", "Bearer k1", "", 401, "invalid_key"},
		{"ingest at root with ingest key", "POST", "/demo.Service/Export", "", "Bearer k1", "", 200, `"project":"web"`},
		{"ingest at root with upload key", "POST", "/demo.Service/Export", "", "Bearer k-up", "", 401, "invalid_key"},
		{"ingest at root with another module's key", "POST", "/demo.Service/Export", "", "Bearer k-other", "", 401, "invalid_key"},
		{"ingest at root without key", "POST", "/demo.Service/Export", "", "", "", 401, "invalid_key"},
		{"upload with ingest key", "POST", "/ingest/demo/upload", "", "Bearer k1", "", 401, "invalid_key"},
		{"ingest with upload key", "POST", "/ingest/demo/events", "", "Bearer k-up", "", 401, "invalid_key"},
		{"ingest preflight needs no key", "OPTIONS", "/ingest/demo/events", "", "", "", 204, ""},
		{"ingest custom key location", "POST", "/ingest/demo/custom?key=k1", "", "", "", 200, `"project":"web"`},
		{"org-wide: all visible projects", "GET", "/api/v1/orgs/acme/demo/all", "u1", "", "", 200, `"projects":["p-api","p-web"]`},
		{"org-wide: project filter", "GET", "/api/v1/orgs/acme/demo/all?project=web&project=web", "u1", "", "", 200, `"projects":["p-web"]`},
		{"org-wide: hidden project", "GET", "/api/v1/orgs/acme/demo/all?project=secret", "u1", "", "", 404, "not_found"},
		{"org-wide: signed out", "GET", "/api/v1/orgs/acme/demo/all", "", "", "", 401, ""},
		{"org-wide: 2fa", "GET", "/api/v1/orgs/strict/demo/all", "u1", "", "", 403, "two_factor_required"},
		{"org requiring 2fa", "GET", "/api/v1/orgs/strict/projects/web/demo/items", "u1", "", "", 403, "two_factor_required"},
		{"org restricting sign-in methods", "GET", "/api/v1/orgs/sso/demo/settings", "u1", "", "", 403, "sign_in_method_required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			if c.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "s", Value: c.cookie})
			}
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			if c.xrw != "" {
				req.Header.Set("X-Requested-With", c.xrw)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.body) {
				t.Errorf("got %d %s, want %d containing %q", rec.Code, rec.Body.String(), c.want, c.body)
			}
			if cors := rec.Header().Get("Access-Control-Allow-Origin"); (cors == "*") != (strings.HasPrefix(c.path, "/ingest/") && !strings.HasPrefix(c.path, "/ingest/demo/upload")) {
				t.Errorf("Access-Control-Allow-Origin = %q", cors)
			}
		})
	}
}

func TestRouterRejectsMistakes(t *testing.T) {
	for name, reg := range map[string]func(r *Router){
		"unregistered permission":      func(r *Router) { r.Project("GET", "/x", "demo.nope.view", ok) },
		"org permission on project":    func(r *Router) { r.Project("GET", "/x", "demo.settings.manage", ok) },
		"org permission on org-wide":   func(r *Router) { r.OrgWide("GET", "/x", "demo.settings.manage", ok) },
		"path without leading slash":   func(r *Router) { r.Public("GET", "x", ok) },
		"UploadAt under /api/v1":       func(r *Router) { r.UploadAt("POST", "/api/v1/x", BearerKey, ok) },
		"UploadAt under /ingest":       func(r *Router) { r.UploadAt("POST", "/ingest/x", BearerKey, ok) },
		"IngestAt under /api/v1":       func(r *Router) { r.IngestAt("POST", "/api/v1/x", BearerKey, ok) },
		"IngestAt under /ingest":       func(r *Router) { r.IngestAt("POST", "/ingest/x", BearerKey, ok) },
		"IngestAt relative":            func(r *Router) { r.IngestAt("POST", "x", BearerKey, ok) },
		"PublicAt under /api/v1":       func(r *Router) { r.PublicAt("GET", "/api/v1/x", ok) },
		"PublicAt under /ingest":       func(r *Router) { r.PublicAt("GET", "/ingest/x", ok) },
		"conflicting route (ServeMux)": func(r *Router) { r.Public("GET", "/a", ok); r.Public("GET", "/a", ok) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("expected a panic at registration")
				}
			}()
			newTestPlatform(t, reg)
		})
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()
	if err := r.Add("demo", demo{}.Permissions()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Permission{
		{Key: "other.items.view", Scope: ScopeProject}, // wrong module prefix
		{Key: "demo", Scope: ScopeProject},             // no area
		{Key: "demo.items.view", Scope: ScopeProject},  // duplicate
		{Key: "demo.x.view", Scope: "galaxy"},          // bad scope
		{Key: "demo.y.view", Scope: ScopeOrg, MinRole: "boss"},
		{Key: "demox.items.view", Scope: ScopeProject}, // prefix must end at a dot
	} {
		if err := r.Add("demo", []Permission{bad}); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	checks := []struct {
		role Role
		perm string
		want bool
	}{
		{RoleViewer, "demo.items.view", true},
		{RoleViewer, "demo.settings.manage", false},
		{RoleAdmin, "demo.settings.manage", true},
		{RoleOwner, "demo.anything", true},
		{RoleAdmin, "demo.unknown", false},
	}
	for _, c := range checks {
		if got := r.RoleHas(c.role, c.perm); got != c.want {
			t.Errorf("RoleHas(%s, %s) = %v, want %v", c.role, c.perm, got, c.want)
		}
	}
}

func TestClientIP(t *testing.T) {
	var got string
	h := func(trust int) http.Handler {
		p := &Platform{TrustProxy: trust}
		return p.meta(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = MetaFrom(r.Context()).IP }))
	}
	cases := []struct {
		trust int
		xff   []string
		want  string
	}{
		{0, []string{"6.6.6.6"}, "10.0.0.1"},                               // header ignored without a proxy
		{1, nil, "10.0.0.1"},                                               // proxy did not set it
		{1, []string{"6.6.6.6, 203.0.113.7"}, "203.0.113.7"},               // spoofed left entry ignored
		{1, []string{"6.6.6.6", "203.0.113.7"}, "203.0.113.7"},             // repeated headers: last one wins
		{2, []string{"6.6.6.6, 203.0.113.7, 172.68.1.1"}, "203.0.113.7"},   // CDN + proxy: second from the right
		{2, []string{"6.6.6.6, 203.0.113.7", "172.68.1.1"}, "203.0.113.7"}, // counted across repeated headers
		{2, []string{"203.0.113.7"}, "203.0.113.7"},                        // fewer entries than proxies: leftmost
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:5555"
		for _, v := range c.xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		h(c.trust).ServeHTTP(httptest.NewRecorder(), req)
		if got != c.want {
			t.Errorf("trust=%d xff=%v: ip %q, want %q", c.trust, c.xff, got, c.want)
		}
	}
}

// Go accepts any byte from 0x80 in a header, Postgres does not: the audit entry would be lost.
func TestMetaIsStorable(t *testing.T) {
	var got RequestMeta
	p := &Platform{TrustProxy: 1}
	req := httptest.NewRequest("GET", "/", nil)
	for _, h := range []string{"User-Agent", "X-Request-Id", "X-Forwarded-For"} {
		req.Header.Set(h, "x\xff")
	}
	p.meta(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = MetaFrom(r.Context()) })).ServeHTTP(httptest.NewRecorder(), req)
	if want := (RequestMeta{IP: "x?", UserAgent: "x?", RequestID: "x?"}); got != want {
		t.Errorf("meta = %+q", got)
	}
}

// Internal errors are logged once by the router (with module and route) and hidden from the client.
func TestRouterLogsInternalErrors(t *testing.T) {
	var buf strings.Builder
	mux := http.NewServeMux()
	p := NewPlatform(Deps{Log: slog.New(slog.NewTextHandler(&buf, nil))}, mux)
	p.SetCore(fakeCore{}, fakeCore{}, fakeCore{})
	if err := p.Add(demo{func(r *Router) {
		r.Public("GET", "/boom", func(http.ResponseWriter, *http.Request) error { return errors.New("db exploded") })
		r.Public("GET", "/bad", func(http.ResponseWriter, *http.Request) error { return Errorf(400, "bad", "Bad input.") })
		r.Public("GET", "/gone", func(http.ResponseWriter, *http.Request) error { return fmt.Errorf("query: %w", context.Canceled) })
	}}); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo/boom", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "exploded") {
		t.Errorf("internal error leaked or wrong status: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(buf.String(), "db exploded") || !strings.Contains(buf.String(), "module=demo") {
		t.Errorf("internal error not logged with module: %q", buf.String())
	}
	buf.Reset()
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/demo/bad", nil))
	if rec.Code != 400 || buf.Len() != 0 {
		t.Errorf("client error: status %d, log %q (want 400, nothing logged)", rec.Code, buf.String())
	}
	// A client that closed the request (a reload) is not a server error.
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/demo/gone", nil))
	if buf.Len() != 0 {
		t.Errorf("cancelled request logged: %q", buf.String())
	}
}

func TestScopeMatch(t *testing.T) {
	cases := []struct {
		pattern, perm string
		want          bool
	}{
		{"*", "uptime.monitors.manage", true},
		{"uptime.*", "uptime.monitors.manage", true},
		{"uptime.*", "errors.issues.manage", false},
		{"*.*.view", "uptime.monitors.view", true},
		{"*.*.view", "uptime.monitors.manage", false},
		{"uptime.*.view", "uptime.overview.view", true},
		{"uptime.monitors.view", "uptime.monitors.view", true},
		{"uptime.monitors", "uptime.monitors.view", false},
		{"uptime.monitors.view.x", "uptime.monitors.view", false},
		{"*.view", "uptime.monitors.view", false},
		{"", "uptime.monitors.view", false},
	}
	for _, c := range cases {
		if got := ScopeMatch(c.pattern, c.perm); got != c.want {
			t.Errorf("ScopeMatch(%q, %q) = %v", c.pattern, c.perm, got)
		}
	}
	tok := Principal{TokenID: "t", Scopes: []string{"uptime.*"}, TokenOrg: "o1"}
	if !tok.TokenAllows("uptime.monitors.view", "o1") || tok.TokenAllows("uptime.monitors.view", "o2") || tok.TokenAllows("errors.issues.manage", "o1") {
		t.Error("TokenAllows ignores scopes or org")
	}
	if !(Principal{}).TokenAllows("errors.issues.manage", "o2") {
		t.Error("sessions are not narrowed")
	}
}

func TestRouteCatalog(t *testing.T) {
	mux := http.NewServeMux()
	p := NewPlatform(Deps{Log: slog.New(slog.DiscardHandler)}, mux)
	p.SetCore(fakeCore{}, fakeCore{}, fakeCore{})
	_ = p.Add(demo{func(r *Router) {
		r.User("GET", "/account", ok)
		r.UserOrToken("GET", "/mine", ok)
		r.OrgWide("GET", "/all", "demo.items.view", ok)
		r.Ingest("POST", "/events", ok)
	}})
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	got := p.Routes()
	want := []APIRoute{
		{Method: "GET", Path: "/api/v1/demo/mine", Module: "demo", Scope: "user"},
		{Method: "GET", Path: "/api/v1/orgs/{org}/demo/all", Module: "demo", Permission: "demo.items.view", Scope: "orgwide"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Routes() = %+v", got)
	}
}

func TestShortID(t *testing.T) {
	ps := []Project{{ID: "1", Slug: "web"}, {ID: "2", Slug: "my-app"}}
	if got := ShortID("my-app", "SEC", 12); got != "MY-APP-SEC-12" {
		t.Fatalf("ShortID = %q", got)
	}
	for s, want := range map[string]string{"MY-APP-SEC-12": "2", "web-sec-1": "1", "WEB-SEC-0": "", "WEB-12": "", "WEB-INC-3": "",
		"API-SEC-3": "", "-SEC-3": "", "WEB-SEC-+3": "", "WEB-SEC-": "", "0193f2a1-7c4e-7000-8000-000000000001": ""} {
		p, _, ok := ResolveShortID(s, "SEC", ps)
		if ok != (want != "") || p.ID != want {
			t.Errorf("ResolveShortID(%q) = %q, %v; want %q", s, p.ID, ok, want)
		}
	}
}
