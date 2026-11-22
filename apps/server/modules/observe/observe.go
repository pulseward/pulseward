// Package observe is the Observe product module: the OpenTelemetry backend and UI (logs, traces, metrics, dashboards).
//
// Skeleton: it owns its schema, declares its permissions and serves one overview route that
// proves the round trip (router, tenant resolution, permission check, dashboard). Phase 2 builds
// it out. Copy this layout for every new module.
package observe

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct{}

func (Module) Info() kernel.Info { return kernel.Info{ID: "observe", Label: "Observe"} }

func (Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "observe.overview.view", Label: "View Observe", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "observe.settings.manage", Label: "Manage Observe settings", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: []string{"observe.overview.view"}},
	}
}

func (Module) Register(r *kernel.Router) error {
	r.Project("GET", "/overview", "observe.overview.view", overview)
	return nil
}

// overview answers GET /api/v1/orgs/{org}/projects/{project}/observe/overview. The router has already
// authenticated the user, resolved the project and checked the permission.
func overview(w http.ResponseWriter, r *http.Request) error {
	var env *string // null = all environments
	if e := r.URL.Query().Get("env"); e != "" {
		env = &e
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"module":      "observe",
		"project":     kernel.ProjectFrom(r.Context()).Slug,
		"environment": env,
	})
	return nil
}
