// Package security is the Security product module: application security detection and response.
//
// Skeleton: it owns its schema, declares its permissions and serves one overview route that
// proves the round trip (router, tenant resolution, permission check, dashboard). Phase 3 builds
// it out. Copy this layout for every new module.
package security

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct{}

func (Module) Info() kernel.Info { return kernel.Info{ID: "security", Label: "Security"} }

func (Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "security.overview.view", Label: "View Security", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "security.settings.manage", Label: "Manage Security settings", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: []string{"security.overview.view"}},
	}
}

func (Module) Register(r *kernel.Router) error {
	r.Project("GET", "/overview", "security.overview.view", overview)
	return nil
}

// overview answers GET /api/v1/orgs/{org}/projects/{project}/security/overview. The router has already
// authenticated the user, resolved the project and checked the permission.
func overview(w http.ResponseWriter, r *http.Request) error {
	var env *string // null = all environments
	if e := r.URL.Query().Get("env"); e != "" {
		env = &e
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"module":      "security",
		"project":     kernel.ProjectFrom(r.Context()).Slug,
		"environment": env,
	})
	return nil
}
