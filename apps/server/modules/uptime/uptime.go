// Package uptime is the Uptime product module (Uptime Kuma parity): HTTP(S), TCP, ping, DNS, TLS,
// gRPC health, WebSocket, SMTP, Postgres, MySQL and Redis monitors, push (heartbeat) monitors,
// groups, tags, incidents, alerts through kernel.Notifier, maintenance windows (once, recurring,
// manual), public status pages, badges and Prometheus metrics.
//
// Files: checks*.go run one check (every outbound connection through internal/safehttp),
// scheduler.go claims due monitors and records results (state machine, incidents, alerts),
// groups.go rolls group status up, heartbeat.go receives pushes, alerts.go holds the alert rule,
// housekeeping.go keeps partitions, percentiles, maintenance occurrences and reminders,
// api.go/api_org.go/api_more.go/status.go serve the dashboard and the public status pages,
// badges.go the SVG badges and metrics, cron.go parses cron schedules.
package uptime

import (
	"context"
	"embed"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const defaultRetention = 30 // days of raw check results

type Module struct {
	deps      kernel.Deps
	retention int
	baseURL   string
	sealer    sealer
	checks    *checker
	slots     chan struct{}
	wg        sync.WaitGroup // running checks
}

// New reads PULSEWARD_UPTIME_RETENTION_DAYS (raw check results, default 30, minimum 1),
// PULSEWARD_UPTIME_ALLOW_PRIVATE (true also checks private and loopback targets; off by default)
// and PULSEWARD_BASE_URL (links in alerts).
func New(deps kernel.Deps) *Module {
	s := newSealer()
	return &Module{
		deps:      deps,
		retention: envInt("PULSEWARD_UPTIME_RETENTION_DAYS", defaultRetention),
		baseURL:   strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/"),
		sealer:    s,
		checks:    newChecker(os.Getenv("PULSEWARD_UPTIME_ALLOW_PRIVATE") == "true", s),
		slots:     make(chan struct{}, maxConcurrent),
	}
}

func envInt(key string, def int) int {
	n, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return def
	}
	return max(1, n)
}

func (*Module) Info() kernel.Info { return kernel.Info{ID: "uptime", Label: "Uptime"} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	view := []string{"uptime.overview.view", "uptime.monitors.view"}
	return []kernel.Permission{
		{Key: "uptime.overview.view", Label: "View Uptime", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "uptime.settings.manage", Label: "Manage Uptime alert channels", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: view},
		{Key: "uptime.defaults.manage", Label: "Manage the organization's default Uptime alert channels", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin},
		{Key: "uptime.monitors.view", Label: "View monitors, incidents and status pages", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer, Requires: []string{"uptime.overview.view"}},
		{Key: "uptime.monitors.manage", Label: "Create, edit, pause and delete monitors", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: view,
			Sensitive: "Monitors send requests from this server to the addresses they name."},
		{Key: "uptime.maintenance.manage", Label: "Manage maintenance windows", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: view},
		{Key: "uptime.statuspages.manage", Label: "Manage public status pages", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: view,
			Sensitive: "Status pages are public: anyone can see the monitors and posts chosen for them."},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerAPI(r)
	m.registerMoreAPI(r)
	m.registerAlertAPI(r)
	m.registerStatusAPI(r)
	m.registerHeartbeat(r)
	m.registerOrgAPI(r)
	m.registerBadges(r)
	return nil
}

// Run runs the scheduler and housekeeping (partitions, percentiles, reminders) until ctx is done.
func (m *Module) Run(ctx context.Context) error {
	m.housekeep(ctx) // partitions exist before the first result is written
	var wg sync.WaitGroup
	wg.Go(func() { m.runScheduler(ctx) })
	wg.Go(func() { m.runHousekeeping(ctx) })
	wg.Wait()
	m.wg.Wait()
	return nil
}
