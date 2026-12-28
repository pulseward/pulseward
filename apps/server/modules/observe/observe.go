// SPDX-License-Identifier: AGPL-3.0-only

// Package observe is the Observe product module: the OpenTelemetry backend and UI. Apps keep the
// official OpenTelemetry SDKs (or Collector) and point their OTLP/HTTP exporter at
// /ingest/observe; logs, traces and metrics land in day-partitioned Postgres tables.
//
// Files: otlp.go receives exports, convert.go turns them into rows, store.go writes them,
// partitions.go creates and drops partitions (retention), api.go serves the dashboard.
package observe

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	defaultRetention   = 14
	defaultRate        = 20000 // items (log records, spans, data points) per second and project
	maxWriters         = 8     // concurrent database writes of export requests
	maxInflight        = 64    // export requests being received, decoded or written (memory bound: x maxBody)
	maxProjectInflight = 4     // of those, per project
	writerWait         = 5 * time.Second
)

// readTimeout bounds receiving one request body (a variable for tests).
var readTimeout = 10 * time.Second

type Module struct {
	recent     func()        // closes recentDone
	recentDone chan struct{} // yesterday and later are converted (compact.go)
	deps       kernel.Deps
	retention  *kernel.Setting // days
	// metricRetention is the days metrics are kept, as rollups once the raw points are gone.
	metricRetention *kernel.Setting
	rate            *kernel.Setting
	limits          *ratelimit.Limiter
	writers         chan struct{}
	mem             *semaphore.Weighted // bytes, see memBudget
	baseURL         string              // PULSEWARD_BASE_URL, for links in notifications
	redactCache

	mu         sync.Mutex
	inflight   map[string]int   // requests per project
	projectMem map[string]int64 // memory charge per project, see projectMemBudget
	total      int
}

// New reads PULSEWARD_OBSERVE_RETENTION_DAYS (default 14, minimum 1),
// PULSEWARD_OBSERVE_METRICS_RETENTION_DAYS (default 90, minimum 1) and
// PULSEWARD_OBSERVE_RATE_LIMIT (items per second and project, default 20000; bursts up to 10x).
func New(deps kernel.Deps) *Module {
	if deps.Usage == nil {
		deps.Usage = kernel.NopUsage{} // tests and unwired setups
	}
	rate := kernel.NewSetting("observe.rate_limit", "Observe: log records, spans and data points per second and project", "PULSEWARD_OBSERVE_RATE_LIMIT", defaultRate, 1, 10_000_000)
	recent := make(chan struct{})
	return &Module{
		recentDone:      recent,
		recent:          sync.OnceFunc(func() { close(recent) }),
		deps:            deps,
		rate:            rate,
		retention:       kernel.NewSetting("observe.retention_days", "Observe", "PULSEWARD_OBSERVE_RETENTION_DAYS", defaultRetention, 1, partition.MaxDays),
		metricRetention: kernel.NewSetting("observe.metrics.retention_days", "Observe: metric history", "PULSEWARD_OBSERVE_METRICS_RETENTION_DAYS", metricDays, 1, partition.MaxDays),
		limits:          ratelimit.NewFunc(func() float64 { return float64(rate.Get()) }),
		writers:         make(chan struct{}, maxWriters),
		inflight:        map[string]int{},
		projectMem:      map[string]int64{},
		mem:             semaphore.NewWeighted(memBudget),
		baseURL:         config.BaseURL(),
	}
}

// Settings implements kernel.Configurable.
func (m *Module) Settings() []*kernel.Setting {
	return []*kernel.Setting{m.retention, m.metricRetention, m.rate, storeIP}
}

func (*Module) Info() kernel.Info { return kernel.Info{ID: "observe", Label: "Observe"} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "observe.overview.view", Label: "View Observe", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "observe.alerts.manage", Label: "Manage Observe alert rules", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: []string{"observe.overview.view"}},
		{Key: "observe.views.manage", Label: "Save and delete saved Observe searches", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: []string{"observe.overview.view"}},
		// Moderation of saved views (deleting other users' views).
		{Key: "observe.settings.manage", Label: "Manage Observe settings", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin, Requires: []string{"observe.overview.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerIngest(r)
	m.registerOther(r)
	m.registerAPI(r)
	m.registerAlerts(r)
	m.registerRedaction(r)
	return nil
}

// Run keeps partitions created ahead and drops the ones past retention, evaluates alert rules.
func (m *Module) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		select { // rules would miss what is still being converted
		case <-m.recentDone:
			m.runAlerts(ctx)
		case <-ctx.Done():
		}
	})
	wg.Go(func() { m.runCompaction(ctx) })
	for _, x := range orgRows {
		wg.Go(func() {
			s := m.partitions()
			s.Tables = x.tables
			s.RunOrgRetention(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.deps.Usage, "observe", m.retention.Get, x.filter)
		})
	}
	wg.Go(func() {
		metricRollups.RunOrgRetention(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.deps.Usage, "observe", m.metricRetention.Get, projectSeries+"ANY($1::uuid[]))")
	})
	wg.Go(func() {
		// Only drops: rollDay creates the partitions it needs.
		_ = metricRollups.Run(ctx, m.deps.Pool, m.deps.Log, partitionEvery, func(now time.Time) (time.Time, time.Time) {
			first := day(now).AddDate(0, 0, -m.metricRetention.Get())
			return first, first.AddDate(0, 0, -1)
		})
	})
	return m.runPartitions(ctx)
}

// admit counts a request of project in flight. It answers a non-zero HTTP status instead when
// the project (429) or the server (503) is at its limit; done must be called when finished.
func (m *Module) admit(project string) (done func(), code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.inflight[project] >= maxProjectInflight:
		return nil, http.StatusTooManyRequests
	case m.total >= maxInflight:
		return nil, http.StatusServiceUnavailable
	}
	m.inflight[project]++
	m.total++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.inflight[project]--; m.inflight[project] == 0 {
			delete(m.inflight, project)
		}
		m.total--
	}, 0
}

// acquire takes a writer slot, waiting up to writerWait.
func (m *Module) acquire(ctx context.Context) (func(), bool) {
	t := time.NewTimer(writerWait)
	defer t.Stop()
	select {
	case m.writers <- struct{}{}:
		return func() { <-m.writers }, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

// window is the range of timestamps that can be stored now (see convert.go).
func (m *Module) window(now time.Time) window {
	now = now.UTC()
	return window{now: now, cutoff: day(now).AddDate(0, 0, -m.retention.Get())}
}

// day truncates t to its UTC day.
func day(t time.Time) time.Time {
	y, mo, d := t.UTC().Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
}
