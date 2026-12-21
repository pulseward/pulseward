// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/pulseward/pulseward/apps/server/internal/db"
)

// Platform holds the modules and wires their routes with the core's authentication,
// tenancy and permission checks. Modules never see the ServeMux directly.
type Platform struct {
	Deps  Deps
	Perms *Registry
	// TrustProxy is the number of reverse proxies in front that append to X-Forwarded-For (0 = none):
	// the client IP is the entry that many places from the right.
	TrustProxy int

	mux     *http.ServeMux
	modules []Module
	authn   Authenticator
	keys    KeyAuthenticator
	tenancy Tenancy

	preflight map[string]bool // ingest paths that already answer OPTIONS
	routes    []APIRoute
}

// APIRoute is a dashboard API route an API token can call (the catalog for API clients and MCP).
type APIRoute struct {
	Method string `json:"method"`
	// Path is the full pattern, e.g. /api/v1/orgs/{org}/uptime/monitors.
	Path   string `json:"path"`
	Module string `json:"module"`
	// Permission the route checks ("" for signed-in user routes such as GET /api/v1/orgs).
	Permission string `json:"permission,omitempty"`
	// Scope: "user" (no org), "org", "project" ({project} in the path) or "orgwide" (?project= filters).
	Scope string `json:"scope"`
}

// Routes returns every route an API token may call, in registration order.
func (p *Platform) Routes() []APIRoute { return p.routes }

func NewPlatform(deps Deps, mux *http.ServeMux) *Platform {
	return &Platform{Deps: deps, Perms: NewRegistry(), mux: mux, preflight: map[string]bool{}}
}

// SetCore wires the core implementations. Must be called before Register.
func (p *Platform) SetCore(authn Authenticator, keys KeyAuthenticator, tenancy Tenancy) {
	p.authn, p.keys, p.tenancy = authn, keys, tenancy
}

var idRe = regexp.MustCompile(`^[a-z]+$`)

// Add registers modules and their permissions. Order matters for migrations: a module's
// migrations may reference tables of modules added before it (core first).
func (p *Platform) Add(mods ...Module) error {
	for _, m := range mods {
		id := m.Info().ID
		if !idRe.MatchString(id) {
			return fmt.Errorf("module ID %q: lowercase letters only", id)
		}
		for _, x := range p.modules {
			if x.Info().ID == id {
				return fmt.Errorf("module %q added twice", id)
			}
		}
		if err := p.Perms.Add(id, m.Permissions()); err != nil {
			return err
		}
		p.modules = append(p.modules, m)
	}
	return nil
}

// Modules returns the added modules in order.
func (p *Platform) Modules() []Module { return p.modules }

// Migrate runs every module's migrations in the order the modules were added.
func (p *Platform) Migrate(ctx context.Context) error {
	for _, m := range p.modules {
		if fs := m.Migrations(); fs != nil {
			if err := db.Migrate(ctx, p.Deps.Pool, m.Info().ID, fs); err != nil {
				return err
			}
		}
	}
	return nil
}

// Register mounts every module's routes.
func (p *Platform) Register() error {
	if p.authn == nil || p.keys == nil || p.tenancy == nil {
		return errors.New("kernel: SetCore must be called before Register")
	}
	for _, m := range p.modules {
		if err := m.Register(&Router{p: p, info: m.Info()}); err != nil {
			return fmt.Errorf("register %s: %w", m.Info().ID, err)
		}
	}
	return nil
}

// Run runs every module implementing Runner until ctx is done or one fails.
func (p *Platform) Run(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	for _, m := range p.modules {
		if r, ok := m.(Runner); ok {
			g.Go(func() error { return r.Run(ctx) })
		}
	}
	return g.Wait()
}

// Router mounts one module's routes. Paths start with "/" or are empty.
//
//	Public   /api/v1[/<id>]<path>                                   no authentication
//	PublicOrUser (GET) same path as Public                          the signed-in user, if any
//	User     /api/v1[/<id>]<path>                                   signed-in user
//	Org      /api/v1/orgs/{org}[/<id>]<path>                        perm checked org-wide
//	Project  /api/v1/orgs/{org}/projects/{project}[/<id>]<path>     perm checked in the project
//	Ingest   /ingest/<id><path>                                     project API key
//	IngestAt <absolute path>                                        project API key (ingest)
//	PublicAt <absolute path>                                        no authentication
//
// [/<id>] is omitted for core modules. Unsafe methods on session routes require the header
// X-Requested-With: pulseward (CSRF: a cross-site form cannot set it, and CORS is never enabled),
// unless a personal API token authenticates the request (Authorization: Bearer, no cookies used).
// Org, Project and OrgWide routes accept API tokens (Tenancy.Can applies their scopes); User
// routes only when mounted with UserOrToken, so account and token management stay session-only.
type Router struct {
	p    *Platform
	info Info
}

func (r *Router) Deps() Deps { return r.p.Deps }

func (r *Router) base() string {
	if r.info.Core {
		return ""
	}
	return "/" + r.info.ID
}

// handle mounts h at prefix+path; path is the module-supplied part.
func (r *Router) handle(method, prefix, path string, h http.Handler) {
	if path != "" && !strings.HasPrefix(path, "/") {
		panic(fmt.Sprintf("%s: route path %q must start with /", r.info.ID, path))
	}
	r.p.mux.Handle(method+" "+prefix+path, r.p.meta(h))
}

func (r *Router) mustPerm(perm string) {
	if _, ok := r.p.Perms.Get(perm); !ok {
		panic(fmt.Sprintf("%s: route uses unregistered permission %q", r.info.ID, perm))
	}
}

func (r *Router) Public(method, path string, h HandlerFunc) {
	r.handle(method, "/api/v1"+r.base(), path, r.run(h))
}

// PublicOrUser is Public that also knows who is signed in: PrincipalFrom(ctx) holds the user when
// the request carries a valid session or API token, and nothing otherwise. The handler decides what
// either may see (Tenancy.Can). Reads only: it checks no CSRF header.
func (r *Router) PublicOrUser(path string, h HandlerFunc) {
	next := r.run(h)
	r.handle("GET", "/api/v1"+r.base(), path, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		pr, err := r.p.authn.Authenticate(req)
		switch {
		case err == nil:
			req = req.WithContext(WithPrincipal(req.Context(), pr))
		case !errors.Is(err, ErrUnauthenticated):
			if !clientGone(err) {
				r.p.Deps.Log.Error("authenticate", "err", err)
			}
			WriteError(w, err)
			return
		}
		next.ServeHTTP(w, req)
	}))
}

// User mounts a route for a signed-in dashboard session. API tokens get 403 (see UserOrToken).
func (r *Router) User(method, path string, h HandlerFunc) {
	r.handle(method, "/api/v1"+r.base(), path, r.p.session(sessionOnly(r.run(h))))
}

// UserOrToken is User that also accepts personal API tokens. Only for routes a token may use
// whatever its scopes (reading the user's own organizations); never for account or token management.
func (r *Router) UserOrToken(method, path string, h HandlerFunc) {
	r.catalog(method, "/api/v1"+r.base()+path, "", "user")
	r.handle(method, "/api/v1"+r.base(), path, r.p.session(r.run(h)))
}

func (r *Router) catalog(method, path, perm, scope string) {
	r.p.routes = append(r.p.routes, APIRoute{Method: method, Path: path, Module: r.info.ID, Permission: perm, Scope: scope})
}

var errTokenNotAllowed = Errorf(http.StatusForbidden, "token_not_allowed", "API tokens cannot use this route. Sign in to the dashboard.")

func sessionOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, _ := PrincipalFrom(r.Context()); p.TokenID != "" {
			WriteError(w, errTokenNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (r *Router) Org(method, path, perm string, h HandlerFunc) {
	r.mustPerm(perm)
	r.catalog(method, "/api/v1/orgs/{org}"+r.base()+path, perm, "org")
	r.handle(method, "/api/v1/orgs/{org}"+r.base(), path, r.p.session(r.p.org(perm, false, r.run(h))))
}

func (r *Router) Project(method, path, perm string, h HandlerFunc) {
	r.mustPerm(perm)
	if p, _ := r.p.Perms.Get(perm); p.Scope != ScopeProject {
		panic(fmt.Sprintf("%s: project route uses org-scoped permission %q", r.info.ID, perm))
	}
	r.catalog(method, "/api/v1/orgs/{org}/projects/{project}"+r.base()+path, perm, "project")
	r.handle(method, "/api/v1/orgs/{org}/projects/{project}"+r.base(), path, r.p.session(r.p.org(perm, true, r.run(h))))
}

// OrgWide mounts a product route across an organization's projects:
// /api/v1/orgs/{org}/<module>/... with a project-scoped permission. The handler gets the projects
// the user holds perm on (kernel.ProjectsFrom / ProjectIDs), narrowed by ?project=<slug>
// (repeatable). A user without perm on any project, or asking for a project they may not see,
// gets 404. Product views use this; Project routes remain for per-project settings.
func (r *Router) OrgWide(method, path, perm string, h HandlerFunc) {
	r.mustPerm(perm)
	if p, _ := r.p.Perms.Get(perm); p.Scope != ScopeProject {
		panic(fmt.Sprintf("%s: org-wide route uses org-scoped permission %q", r.info.ID, perm))
	}
	r.catalog(method, "/api/v1/orgs/{org}"+r.base()+path, perm, "orgwide")
	r.handle(method, "/api/v1/orgs/{org}"+r.base(), path, r.p.session(r.p.orgWide(perm, r.run(h))))
}

func (p *Platform) orgWide(perm string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		pr, _ := PrincipalFrom(ctx)
		org, err := p.tenancy.Org(ctx, r.PathValue("org"))
		if err != nil {
			p.tenantErr(w, err)
			return
		}
		all, err := p.tenancy.ProjectsWith(ctx, pr, perm, org)
		if err != nil {
			p.tenantErr(w, err)
			return
		}
		projects := all
		if want := r.URL.Query()["project"]; len(want) > 0 {
			projects = nil
			for _, slug := range want {
				i := slices.IndexFunc(all, func(x Project) bool { return x.Slug == slug })
				if i < 0 {
					WriteError(w, errNotFound)
					return
				}
				if !slices.ContainsFunc(projects, func(x Project) bool { return x.Slug == slug }) {
					projects = append(projects, all[i])
				}
			}
		}
		if len(projects) == 0 {
			WriteError(w, errNotFound)
			return
		}
		ctx = context.WithValue(ctx, keyOrg, org)
		ctx = context.WithValue(ctx, keyProjects, projects)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Ingest mounts a route authenticated by a project API key in "Authorization: Bearer <key>".
func (r *Router) Ingest(method, path string, h HandlerFunc) {
	r.IngestWith(method, path, BearerKey, h)
}

// IngestWith is Ingest with a custom key location, for protocols that carry the key elsewhere
// (the Sentry protocol uses X-Sentry-Auth or a query parameter). extract returns "" when absent.
//
// Ingest routes allow any origin (browser SDKs post cross-origin). That is safe because they never
// read cookies: the key is the only credential. Preflight requests are answered without a key.
func (r *Router) IngestWith(method, path string, extract func(*http.Request) string, h HandlerFunc) {
	prefix := "/ingest/" + r.info.ID
	r.handle(method, prefix, path, cors(r.p.key(r.info.ID, KeyIngest, extract, r.run(h))))
	if !r.p.preflight[prefix+path] {
		r.p.preflight[prefix+path] = true
		r.handle("OPTIONS", prefix, path, cors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Content-Encoding, X-Sentry-Auth, sentry-trace, baggage")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
		})))
	}
}

// Upload mounts a route under /ingest/<module> that only accepts the module's secret upload keys
// (KeyUpload), e.g. source map uploads from sentry-cli. No CORS: uploads come from servers and CI.
func (r *Router) Upload(method, path string, extract func(*http.Request) string, h HandlerFunc) {
	r.handle(method, "/ingest/"+r.info.ID, path, r.p.key(r.info.ID, KeyUpload, extract, r.run(h)))
}

// UploadAt is Upload at an absolute path outside /ingest/<module>, for third-party tools that only
// accept a server root (sentry-cli calls <root>/api/0/...). The path must not fall under the
// dashboard API (/api/v1) or another module's ingestion; ServeMux panics on overlapping routes.
func (r *Router) UploadAt(method, path string, extract func(*http.Request) string, h HandlerFunc) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "/api/v1/") || strings.HasPrefix(path, "/ingest/") {
		panic(fmt.Sprintf("%s: UploadAt path %q must be absolute and outside /api/v1 and /ingest", r.info.ID, path))
	}
	r.handle(method, "", path, r.p.key(r.info.ID, KeyUpload, extract, r.run(h)))
}

// IngestAt is IngestWith at an absolute path outside /api/v1 and /ingest, for protocols whose
// clients cannot add a path prefix (OTLP/gRPC calls /opentelemetry.proto.collector.*/Export).
// It takes the module's ingest keys; no CORS (such clients are not browsers). ServeMux panics on
// overlapping routes.
func (r *Router) IngestAt(method, path string, extract func(*http.Request) string, h HandlerFunc) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "/api/v1/") || strings.HasPrefix(path, "/ingest/") {
		panic(fmt.Sprintf("%s: IngestAt path %q must be absolute and outside /api/v1 and /ingest", r.info.ID, path))
	}
	r.handle(method, "", path, r.p.key(r.info.ID, KeyIngest, extract, r.run(h)))
}

// PublicAt is Public at an absolute path outside /api/v1 and /ingest, for third-party clients with
// a fixed URL layout (Uptime Kuma push URLs: /api/push/{token}). No authentication, no CORS; the
// handler authorizes the request itself (e.g. a capability token in the path). ServeMux panics on
// overlapping routes.
func (r *Router) PublicAt(method, path string, h HandlerFunc) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "/api/v1/") || strings.HasPrefix(path, "/ingest/") {
		panic(fmt.Sprintf("%s: PublicAt path %q must be absolute and outside /api/v1 and /ingest", r.info.ID, path))
	}
	r.handle(method, "", path, r.run(h))
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

// BearerKey extracts the key from "Authorization: Bearer <key>".
func BearerKey(r *http.Request) string {
	k, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(k)
}

// run adapts a HandlerFunc: client errors (*APIError) are written as they are; anything else is
// logged once here, with the module and route, and answered with a generic 500.
func (r *Router) run(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		err := h(w, req)
		if err == nil {
			return
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) && !clientGone(err) {
			r.p.Deps.Log.Error("handler failed", "module", r.info.ID, "route", req.Pattern, "err", err)
		}
		WriteError(w, err)
	})
}

var (
	errUnauth   = Errorf(http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
	errCSRF     = Errorf(http.StatusForbidden, "csrf", "Missing X-Requested-With header.")
	errNotFound = Errorf(http.StatusNotFound, "not_found", "Not found, or you have no access.")
)

func (p *Platform) meta(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		if p.TrustProxy > 0 {
			// Each proxy appends the address it got the request from, so the n-th entry from the right is
			// what the outermost proxy saw; everything left of it is client-supplied. With fewer entries
			// the request skipped a proxy: the leftmost one is the best guess.
			// ponytail: a hop count, not a trusted-proxy CIDR list; the origin must only be reachable through the proxies.
			parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
			if v := strings.TrimSpace(parts[max(len(parts)-p.TrustProxy, 0)]); v != "" {
				ip = v
			}
		}
		// Client-controlled text that gets stored: Postgres refuses invalid UTF-8, which would lose the
		// audit entry it belongs to.
		m := RequestMeta{IP: strings.ToValidUTF8(ip, "?"), UserAgent: strings.ToValidUTF8(r.UserAgent(), "?"), RequestID: strings.ToValidUTF8(r.Header.Get("X-Request-Id"), "?")}
		next.ServeHTTP(w, r.WithContext(WithMeta(r.Context(), m)))
	})
}

func unsafe(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func (p *Platform) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A bearer token is the request's only credential (Authenticate then ignores cookies), and a
		// cross-site page cannot set Authorization without CORS, which is never enabled: no CSRF.
		if unsafe(r.Method) && BearerKey(r) == "" && r.Header.Get("X-Requested-With") != "pulseward" {
			WriteError(w, errCSRF)
			return
		}
		pr, err := p.authn.Authenticate(r)
		if errors.Is(err, ErrUnauthenticated) {
			WriteError(w, errUnauth)
			return
		}
		if err != nil {
			if !clientGone(err) {
				p.Deps.Log.Error("authenticate", "err", err)
			}
			WriteError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), pr)))
	})
}

// org resolves {org} (and {project}) and runs THE permission check. Missing tenants and
// missing permissions both answer 404, so non-members cannot probe which slugs exist.
func (p *Platform) org(perm string, project bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		pr, _ := PrincipalFrom(ctx)
		org, err := p.tenancy.Org(ctx, r.PathValue("org"))
		if err != nil {
			p.tenantErr(w, err)
			return
		}
		ctx = context.WithValue(ctx, keyOrg, org)
		var proj *Project
		if project {
			pj, err := p.tenancy.Project(ctx, org, r.PathValue("project"))
			if err != nil {
				p.tenantErr(w, err)
				return
			}
			proj = &pj
			ctx = context.WithValue(ctx, keyProject, pj)
		}
		ok, err := p.tenancy.Can(ctx, pr, perm, org, proj)
		if err != nil {
			p.tenantErr(w, err)
			return
		}
		if !ok {
			WriteError(w, errNotFound)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *Platform) tenantErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		WriteError(w, errNotFound)
		return
	}
	if errors.Is(err, ErrTwoFactorRequired) {
		WriteError(w, Errorf(http.StatusForbidden, "two_factor_required", "This organization requires two-factor authentication. Enable it, or sign in again with your code if you already have."))
		return
	}
	if errors.Is(err, ErrSignInMethod) {
		WriteError(w, Errorf(http.StatusForbidden, "sign_in_method_required",
			"This organization does not allow the way you signed in. Sign out and sign in with a method it allows (ask an admin which)."))
		return
	}
	if !clientGone(err) {
		p.Deps.Log.Error("tenancy", "err", err)
	}
	WriteError(w, err)
}

// clientGone reports an error caused by the client closing the request (a reload, a closed tab):
// nothing went wrong on the server, so it is not logged.
func clientGone(err error) bool {
	return errors.Is(err, context.Canceled)
}

func (p *Platform) key(module string, kind KeyKind, extract func(*http.Request) string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := extract(r)
		if raw == "" {
			WriteError(w, Errorf(http.StatusUnauthorized, "invalid_key", "Missing or invalid API key."))
			return
		}
		pr, org, proj, err := p.keys.ResolveKey(r.Context(), module, kind, raw)
		if errors.Is(err, ErrUnauthenticated) {
			WriteError(w, Errorf(http.StatusUnauthorized, "invalid_key", "Missing or invalid API key."))
			return
		}
		if err != nil {
			if !clientGone(err) {
				p.Deps.Log.Error("authenticate key", "err", err)
			}
			// Not 500: exporters drop their data on that, and retry a 503.
			w.Header().Set("Retry-After", "2")
			WriteError(w, Errorf(http.StatusServiceUnavailable, "unavailable", "The server cannot check the API key right now, retry later."))
			return
		}
		ctx := WithPrincipal(r.Context(), pr)
		ctx = context.WithValue(ctx, keyOrg, org)
		ctx = context.WithValue(ctx, keyProject, proj)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
