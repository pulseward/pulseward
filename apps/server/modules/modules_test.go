package modules_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/a31labs/pulseward/apps/server/internal/db"
	"github.com/a31labs/pulseward/apps/server/kernel"
	"github.com/a31labs/pulseward/apps/server/modules/security"
	"github.com/a31labs/pulseward/apps/server/modules/uptime"
)

// Skeleton modules only. Built-out modules (errors, observe, uptime) test themselves against the real core.
var ids = []string{"security"}

// fakeCore: cookie "s=viewer" is a viewer of org "acme" (project "web"); "s=stranger" is signed in
// but no member. Permissions follow the registry's MinRole defaults, like the real tenancy.
type fakeCore struct{ perms *kernel.Registry }

func (fakeCore) Authenticate(r *http.Request) (kernel.Principal, error) {
	if c, err := r.Cookie("s"); err == nil {
		return kernel.Principal{Kind: kernel.PrincipalUser, UserID: c.Value}, nil
	}
	return kernel.Principal{}, kernel.ErrUnauthenticated
}

func (fakeCore) ResolveKey(context.Context, string, kernel.KeyKind, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}

func (fakeCore) Org(_ context.Context, slug string) (kernel.Org, error) {
	if slug == "acme" {
		return kernel.Org{ID: "o1", Slug: slug}, nil
	}
	return kernel.Org{}, kernel.ErrNotFound
}

func (fakeCore) Project(_ context.Context, org kernel.Org, slug string) (kernel.Project, error) {
	if slug == "web" {
		return kernel.Project{ID: "p1", OrgID: org.ID, Slug: slug}, nil
	}
	return kernel.Project{}, kernel.ErrNotFound
}

func (f fakeCore) Can(_ context.Context, p kernel.Principal, perm string, _ kernel.Org, _ *kernel.Project) (bool, error) {
	return p.UserID == "viewer" && f.perms.RoleHas(kernel.RoleViewer, perm), nil
}

func (fakeCore) InvitationEmail(context.Context, string) (string, error) {
	return "", kernel.ErrNotFound
}

func newPlatform(t *testing.T, deps kernel.Deps, mods ...kernel.Module) (*kernel.Platform, *http.ServeMux) {
	t.Helper()
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	core := fakeCore{p.Perms}
	p.SetCore(core, core, core)
	if err := p.Add(append([]kernel.Module{security.Module{}}, mods...)...); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil { // panics on route conflicts and unregistered permissions
		t.Fatal(err)
	}
	return p, mux
}

func TestOverviewRoutes(t *testing.T) {
	deps := kernel.Deps{Log: slog.New(slog.DiscardHandler)}
	_, mux := newPlatform(t, deps, uptime.New(deps)) // uptime only for route conflicts: its migrations need the core
	for _, id := range ids {
		base := "/api/v1/orgs/acme/projects/web/" + id + "/overview"
		cases := []struct {
			name, path, user string
			want             int
			body             string
		}{
			{"viewer", base + "?env=prod", "viewer", 200, `{"environment":"prod","module":"` + id + `","project":"web"}`},
			{"viewer, all environments", base, "viewer", 200, `"environment":null`},
			{"non-member", base, "stranger", 404, "not_found"},
			{"unknown project", strings.Replace(base, "/web/", "/nope/", 1), "viewer", 404, "not_found"},
			{"signed out", base, "", 401, "unauthenticated"},
		}
		for _, c := range cases {
			t.Run(id+"/"+c.name, func(t *testing.T) {
				req := httptest.NewRequest("GET", c.path, nil)
				if c.user != "" {
					req.AddCookie(&http.Cookie{Name: "s", Value: c.user})
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.body) {
					t.Errorf("got %d %s, want %d containing %s", rec.Code, rec.Body.String(), c.want, c.body)
				}
			})
		}
	}
}

func TestMigrations(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	p, _ := newPlatform(t, kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler)})
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		var ok bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)", id).Scan(&ok); err != nil || !ok {
			t.Errorf("schema %s missing (err %v)", id, err)
		}
	}
}

func (fakeCore) ProjectsWith(context.Context, kernel.Principal, string, kernel.Org) ([]kernel.Project, error) {
	return nil, nil
}
