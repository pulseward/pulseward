// SPDX-License-Identifier: AGPL-3.0-only

// Package uptime is the Uptime product module: HTTP(S), TCP, ping, DNS, TLS, gRPC health,
// WebSocket, SMTP, Postgres, MySQL and Redis monitors, content change monitors, push (heartbeat)
// monitors, groups, tags, incidents, alerts through kernel.Notifier, maintenance windows (once,
// recurring, manual), public status pages (custom domains, incident history, email subscribers,
// Atom feed), badges, Prometheus metrics and an import of Pulseward exports and Uptime Kuma 1.x
// backups.
//
// Files: checks*.go run one check (every outbound connection through internal/safehttp),
// scheduler.go claims due monitors and records results (state machine, incidents, alerts),
// groups.go rolls group status up, heartbeat.go receives pushes, alerts.go holds the alert rule,
// housekeeping.go keeps partitions, maintenance occurrences and reminders,
// api.go/api_org.go/api_more.go/status.go serve the dashboard and the public status pages,
// domains.go custom page domains (kernel.HostClaimer), access.go who may see a page, subscribers.go email subscriptions,
// status mails and the Atom feed, badges.go the SVG badges and metrics, cron.go parses cron schedules.
package uptime

import (
	"context"
	"embed"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	envconfig "github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const defaultRetention = 30 // days of raw check results

type Module struct {
	deps        kernel.Deps
	tenancy     kernel.Tenancy   // permission checks beyond the route's (importing notification channels, assignees)
	dir         kernel.Directory // incident assignee names
	retention   *kernel.Setting
	orgRetainAt time.Time // last per-org retention run (housekeeping goroutine only)
	cleanedAt   time.Time // last hourly cleanup (housekeeping goroutine only)
	baseURL     string
	sealer      sealer
	checks      *checker
	slots       chan struct{}
	lastClaim   time.Time      // of the scheduler; only its goroutine uses these two
	resumedAt   time.Time      // when claiming (re)started after nobody did: see excuse
	tests       chan struct{}  // running /monitors/test checks: each may read httpMaxBody
	wg          sync.WaitGroup // running checks and subscriber mails
	lateWarn    atomic.Int64   // unix time of the last "checks run late" warning
	freed       chan struct{}  // signalled when a check's slot is free again
	backlog     atomic.Bool    // the last claim filled every free slot: more monitors may be due
	counts      countCache     // 24 h check counts (counts.go)

	ownHost string    // host of PULSEWARD_BASE_URL, never a page domain
	marker  string    // identifies this instance to "Check domain"
	hosts   hostCache // page domains (domains.go)
	subIP   *windowLimit
	subPage *windowLimit
	// unlockIP and unlocks bound password attempts on status pages (access.go).
	unlockIP  *windowLimit
	unlockAll *windowLimit
	unlocks   chan struct{}
	// pageMails caps post, post update and maintenance mail rounds per page (subscribers.go).
	pageMails *windowLimit
	// checkInCreates caps the heartbeat monitors Sentry check-ins create per project (checkin.go).
	checkInCreates *windowLimit
}

// New reads PULSEWARD_UPTIME_RETENTION_DAYS (raw check results, default 30, minimum 1),
// PULSEWARD_UPTIME_ALLOW_PRIVATE (true also checks private and loopback targets; off by default)
// and PULSEWARD_BASE_URL (links in alerts).
func New(deps kernel.Deps) *Module {
	if deps.Usage == nil {
		deps.Usage = kernel.NopUsage{} // tests and unwired setups
	}
	s := newSealer()
	base := envconfig.BaseURL()
	var own string
	if u, err := url.Parse(base); err == nil {
		own = strings.ToLower(u.Hostname())
	}
	return &Module{
		ownHost:        own,
		marker:         newMarker(s),
		subIP:          newWindowLimit(subscribesPerIP, time.Hour),
		checkInCreates: newWindowLimit(checkInCreatesPerHour, time.Hour),
		subPage:        newWindowLimit(subscribesPerPage, time.Hour),
		unlockIP:       newWindowLimit(unlocksPerIP, unlockWindow),
		unlockAll:      newWindowLimit(unlocksPerPage, unlockWindow),
		unlocks:        make(chan struct{}, unlockParallel),
		pageMails:      newWindowLimit(pageMailsPerHour, time.Hour),
		deps:           deps,
		retention:      kernel.NewSetting("uptime.retention_days", "Uptime", "PULSEWARD_UPTIME_RETENTION_DAYS", defaultRetention, 1, partition.MaxDays),
		baseURL:        base,
		sealer:         s,
		checks:         newChecker(os.Getenv("PULSEWARD_UPTIME_ALLOW_PRIVATE") == "true", s),
		slots:          make(chan struct{}, maxConcurrent),
		tests:          make(chan struct{}, maxTests),
		freed:          make(chan struct{}, 1),
	}
}

// SetCore wires the user directory (assignee names) and the permission check; called once at
// startup. Without it the Kuma import creates no notification channels and incidents cannot be assigned.
func (m *Module) SetCore(dir kernel.Directory, t kernel.Tenancy) { m.dir, m.tenancy = dir, t }

// Settings implements kernel.Configurable.
func (m *Module) Settings() []*kernel.Setting { return []*kernel.Setting{m.retention} }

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
		{Key: "uptime.incidents.manage", Label: "Assign, acknowledge and comment on incidents", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: view},
		{Key: "uptime.maintenance.manage", Label: "Manage maintenance windows", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: view},
		{Key: "uptime.statuspages.manage", Label: "Manage public status pages", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: view,
			Sensitive: "Published status pages are public unless restricted: anyone can see the monitors and posts chosen for them."},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerAPI(r)
	m.registerMoreAPI(r)
	m.registerAlertAPI(r)
	m.registerComments(r)
	m.registerStatusAPI(r)
	m.registerHeartbeat(r)
	m.registerOrgAPI(r)
	m.registerBadges(r)
	return nil
}

// Run runs the scheduler and housekeeping (partitions, cleanup, reminders) until ctx is done.
func (m *Module) Run(ctx context.Context) error {
	m.housekeep(ctx) // partitions exist before the first result is written
	var wg sync.WaitGroup
	wg.Go(func() { m.runScheduler(ctx) })
	wg.Go(func() { m.runHousekeeping(ctx) })
	wg.Wait()
	m.wg.Wait()
	return nil
}
