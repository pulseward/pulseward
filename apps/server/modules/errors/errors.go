// SPDX-License-Identifier: AGPL-3.0-only

// Package errors is the Errors product module: error tracking over the Sentry protocol. Apps keep
// the official Sentry SDKs and only point the DSN at Pulseward.
//
// Files: model.go is the shared contract (normalized event, issue). ingest*.go and retention.go
// receive and store events (owner: ingestion). api*.go serves the dashboard (owner: read API).
// alert*.go are the alert rules (triggers, filters, evaluation, API); delivery is core/notify's.
package errors

import (
	"context"
	"embed"
	"io/fs"
	"sync"

	"golang.org/x/sync/semaphore"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	retention *kernel.Setting // days
	deps      kernel.Deps
	baseURL   string           // PULSEWARD_BASE_URL, for links in alerts
	dir       kernel.Directory // user names for assignees and comment authors
	tenancy   kernel.Tenancy   // who may be assigned
	projects  projectLookup    // background alerts: tenants by ID
	// heartbeats takes Sentry Crons check-ins (Uptime, checkin.go); nil drops them.
	heartbeats kernel.Heartbeats

	// Memory budget of the ingest requests in flight (admission.go).
	mem        *semaphore.Weighted
	memMu      sync.Mutex
	projectMem map[string]*projectBudget
}

// projectLookup is implemented by core/tenancy (wired in cmd/pulseward): background work that only
// stored IDs (periodic alert triggers, the legacy alert migration) resolves orgs and projects.
type projectLookup interface {
	ProjectByID(ctx context.Context, id string) (kernel.Org, kernel.Project, error)
	OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error)
}

// SetCore wires the user directory (auth) and tenancy; called once at startup, like audit's SetDirectory.
func (m *Module) SetCore(dir kernel.Directory, ten kernel.Tenancy) { m.dir, m.tenancy = dir, ten }

// SetProjects wires the tenant lookup by ID (tenancy); without it periodic alerts do not run.
func (m *Module) SetProjects(p projectLookup) { m.projects = p }

func New(deps kernel.Deps) *Module {
	if deps.Usage == nil {
		deps.Usage = kernel.NopUsage{} // tests and unwired setups
	}
	return &Module{deps: deps,
		retention: kernel.NewSetting("errors.retention_days", "Errors", "PULSEWARD_ERRORS_RETENTION_DAYS", defaultRetention, 1, 3650),
		baseURL:   config.BaseURL(), mem: semaphore.NewWeighted(memBudget), projectMem: map[string]*projectBudget{}}
}

func (*Module) Info() kernel.Info { return kernel.Info{ID: "errors", Label: "Errors"} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "errors.overview.view", Label: "View issues and events", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "errors.issues.manage", Label: "Resolve, ignore, reopen, assign and merge issues", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: []string{"errors.overview.view"}},
		{Key: "errors.views.manage", Label: "Save, rename and delete shared issue searches", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: []string{"errors.overview.view"}},
		{Key: "errors.settings.manage", Label: "Manage Errors settings and delete issues", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Sensitive: "Deleting an issue deletes its events", Requires: []string{"errors.overview.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerIngest(r)
	m.registerAPI(r)
	m.registerIssueActions(r)
	m.registerComments(r)
	m.registerMerge(r)
	m.registerFeedback(r)
	m.registerSecurity(r)
	m.registerAlertAPI(r)
	m.registerUpload(r)
	m.registerSourcemapAPI(r)
	m.registerFilters(r)
	m.registerRedaction(r)
	m.registerAutoResolve(r)
	m.registerGrouping(r)
	m.registerRepos(r)
	m.registerCrons(r)
	m.registerLinks(r)
	m.registerSearches(r)
	return nil
}

// Run deletes events and source maps past the retention period, evaluates periodic alerts,
// unignores issues whose ignore time is up, resolves inactive ones and writes the inbound filter, release and session counts.
func (m *Module) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait() // the last flushes finish before the process ends
	for _, run := range []func(context.Context){m.runAlerts, m.runUnignore, m.runAutoResolve, m.runSourcemapRetention, m.runFilterStats, m.runReleaseCounts, m.runSessions} {
		wg.Go(func() { run(ctx) })
	}
	return m.runRetention(ctx)
}
