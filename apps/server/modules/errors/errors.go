// Package errors is the Errors product module: error tracking over the Sentry protocol. Apps keep
// the official Sentry SDKs and only point the DSN at Pulseward.
//
// Files: model.go is the shared contract (normalized event, issue). ingest*.go and retention.go
// receive and store events (owner: ingestion). api*.go serves the dashboard (owner: read API).
// alert*.go are the webhook alerts (rules, outbox, delivery worker, API).
package errors

import (
	"context"
	"embed"
	"io/fs"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	deps   kernel.Deps
	alerts alertConfig
}

func New(deps kernel.Deps) *Module { return &Module{deps: deps, alerts: loadAlertConfig()} }

func (*Module) Info() kernel.Info { return kernel.Info{ID: "errors", Label: "Errors"} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "errors.overview.view", Label: "View issues and events", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "errors.issues.manage", Label: "Resolve, ignore and reopen issues", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: []string{"errors.overview.view"}},
		{Key: "errors.settings.manage", Label: "Manage Errors settings and delete issues", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Sensitive: "Deleting an issue deletes its events", Requires: []string{"errors.overview.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerIngest(r)
	m.registerAPI(r)
	m.registerAlertAPI(r)
	m.registerUpload(r)
	m.registerSourcemapAPI(r)
	return nil
}

// Run deletes events and source maps past the retention period and sends alerts.
func (m *Module) Run(ctx context.Context) error {
	go m.runAlerts(ctx)
	go m.runSourcemapRetention(ctx)
	return m.runRetention(ctx)
}
