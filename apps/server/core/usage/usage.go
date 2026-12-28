// SPDX-License-Identifier: AGPL-3.0-only

// Package usage is the core usage module: it meters what the product modules ingest per
// organization, project, module, unit and calendar month (UTC), enforces the monthly quotas an
// instance admin sets per organization, and holds per-org retention (kernel.Usage).
//
// Metering never touches the database on the ingest path: Record adds to an in-memory map that Run
// flushes every flushEvery (and on shutdown) with one upsert. Admit compares the org's running
// total (the database total at the last refresh plus what this instance recorded since) with its
// quota. Each instance sees the others' usage only after their flush and its own refresh, so an
// org can overshoot its quota by at most about two flush intervals of traffic per instance plus
// one request in flight each.
package usage

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	flushEvery = 10 * time.Second
	// maxPending distinct counters trigger an early flush; counts are never dropped.
	maxPending = 10000
	// maxRetryAfter caps the Retry-After of a refused request. The Sentry SDKs stop sending for that
	// long and OTLP exporters drop the batch when it exceeds their retry budget, so a raised quota
	// takes effect within this time, while refused requests stay cheap.
	maxRetryAfter = 15 * time.Minute
)

// Modules with a quota, in display order: errors and security count events, observe the bytes of
// logs, traces and metrics together, uptime the number of monitors.
var quotaModules = []string{"errors", "observe", "security", "uptime"}

// sourceMaps is Errors' source map storage per project in bytes (unset: Errors' default of 1 GiB),
// read through Limit at upload time; not monthly, so it has no usage and no retention.
const sourceMaps = "errors.sourcemaps"

// limitKeys are the usage.limits rows an instance admin sets.
var limitKeys = append(append([]string{}, quotaModules...), sourceMaps)

// orgs is what usage needs of core/tenancy (wired in cmd/pulseward).
type orgs interface {
	OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error)
	Orgs(ctx context.Context) ([]kernel.Org, error)
}

type key struct {
	org, project, module, unit string
	month                      time.Time
}

type limit struct {
	Quota         *int64 `json:"quota"`
	RetentionDays *int   `json:"retentionDays"`
}

type Module struct {
	deps    kernel.Deps
	orgs    orgs
	modules []kernel.Module
	kick    chan struct{}

	mu      sync.Mutex
	pending map[key]int64
	limits  map[string]map[string]limit // org -> module
	totals  map[string]map[string]int64 // org -> module -> this month, orgs with a quota only
	month   time.Time                   // month of totals

	purging sync.Map // "<project>/<module>/<kind>" of running purges, removed when they end: one at a time each
}

func New(deps kernel.Deps) *Module {
	return &Module{deps: deps, kick: make(chan struct{}, 1), pending: map[key]int64{},
		limits: map[string]map[string]limit{}, totals: map[string]map[string]int64{}}
}

// SetTenancy wires core/tenancy; called once at startup.
func (m *Module) SetTenancy(o orgs) { m.orgs = o }

// SetModules hands over the registered modules, for their gauges (kernel.Gauger) and stored data (kernel.Storer).
func (m *Module) SetModules(mods []kernel.Module) { m.modules = mods }

func (*Module) Info() kernel.Info { return kernel.Info{ID: "usage", Label: "Usage", Core: true} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "usage.org.view", Label: "See the organization's usage, quotas and retention", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin},
		{Key: "usage.data.delete", Label: "Delete a project's stored data on the usage page", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	r.Org("GET", "/usage", "usage.org.view", m.orgUsage)
	r.Org("GET", "/usage/projects/{project}", "usage.org.view", m.projectData)
	r.Org("DELETE", "/usage/projects/{project}/{module}/{kind}", "usage.data.delete", m.purgeData)
	r.User("GET", "/usage/admin/orgs", m.adminOrgs)
	r.User("GET", "/usage/admin/storage", m.adminStorage)
	r.User("PUT", "/usage/admin/orgs/{id}/limits", m.adminSaveLimits)
	return nil
}

// Load reads the limits and this month's totals. Called once before the server listens: until then
// Admit knows no quota and lets everything in.
func (m *Module) Load(ctx context.Context) error { return m.refresh(ctx) }

// Run flushes and refreshes every flushEvery until ctx is done, then flushes once more. Once an hour
// it records the size of the database.
func (m *Module) Run(ctx context.Context) error {
	m.tick(ctx)
	m.measure(ctx)
	measured := time.Now()
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.Flush(sctx); err != nil {
				m.deps.Log.Error("usage flush", "err", err)
			}
			return nil
		case <-t.C:
		case <-m.kick:
		}
		m.tick(ctx)
		if time.Since(measured) >= measureEvery {
			m.measure(ctx)
			measured = time.Now()
		}
	}
}

func (m *Module) tick(ctx context.Context) {
	// Refresh even when the flush failed: limits saved meanwhile and other instances' totals still apply.
	if err := m.Flush(ctx); err != nil && ctx.Err() == nil {
		m.deps.Log.Error("usage flush", "err", err)
	}
	if err := m.refresh(ctx); err != nil && ctx.Err() == nil {
		m.deps.Log.Error("usage refresh", "err", err)
	}
}

func monthOf(t time.Time) time.Time {
	y, mo, _ := t.UTC().Date()
	return time.Date(y, mo, 1, 0, 0, 0, 0, time.UTC)
}

// Admit implements kernel.Usage.
func (m *Module) Admit(orgID, module string) (bool, time.Duration) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.limits[orgID][module]
	if !ok || l.Quota == nil {
		return true, 0
	}
	var used int64
	if m.month.Equal(monthOf(now)) {
		used = m.totals[orgID][module]
	}
	if used < *l.Quota {
		return true, 0
	}
	return false, min(monthOf(now).AddDate(0, 1, 0).Sub(now), maxRetryAfter)
}

// Record implements kernel.Usage.
func (m *Module) Record(orgID, projectID, module, unit string, n int64) {
	if n <= 0 || orgID == "" || projectID == "" {
		return
	}
	month := monthOf(time.Now())
	m.mu.Lock()
	m.pending[key{orgID, projectID, module, unit, month}] += n
	if t, ok := m.totals[orgID]; ok && month.Equal(m.month) {
		t[module] += n
	}
	full := len(m.pending) >= maxPending
	m.mu.Unlock()
	if full {
		select {
		case m.kick <- struct{}{}:
		default:
		}
	}
}

// Flush writes the pending counters with one upsert; on failure they stay pending.
func (m *Module) Flush(ctx context.Context) error {
	m.mu.Lock()
	batch := m.pending
	m.pending = map[key]int64{}
	m.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	keys := make([]key, 0, len(batch))
	for k := range batch {
		keys = append(keys, k)
	}
	// One order everywhere, so concurrent flushes of several instances never deadlock.
	slices.SortFunc(keys, func(a, b key) int {
		return strings.Compare(a.org+a.month.String()+a.module+a.unit+a.project, b.org+b.month.String()+b.module+b.unit+b.project)
	})
	var orgIDs, projects, modules, units []string
	var months []time.Time
	var values []int64
	for _, k := range keys {
		orgIDs, projects, modules, units = append(orgIDs, k.org), append(projects, k.project), append(modules, k.module), append(units, k.unit)
		months, values = append(months, k.month), append(values, batch[k])
	}
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO usage.counters AS c (org_id, month, module, unit, project_id, value)
		SELECT * FROM unnest($1::uuid[], $2::date[], $3::text[], $4::text[], $5::uuid[], $6::bigint[])
		ON CONFLICT (org_id, month, module, unit, project_id) DO UPDATE SET value = c.value + EXCLUDED.value`,
		orgIDs, months, modules, units, projects, values)
	if err != nil {
		m.mu.Lock()
		for k, v := range batch {
			m.pending[k] += v
		}
		m.mu.Unlock()
		return fmt.Errorf("flush usage: %w", err)
	}
	return nil
}

// refresh reloads the limits and the running totals of orgs with a quota.
func (m *Module) refresh(ctx context.Context) error {
	limits, err := m.loadLimits(ctx, "")
	if err != nil {
		return err
	}
	var quotaOrgs []string
	for org, ls := range limits {
		for _, l := range ls {
			if l.Quota != nil {
				quotaOrgs = append(quotaOrgs, org)
				break
			}
		}
	}
	month := monthOf(time.Now())
	totals := map[string]map[string]int64{}
	for _, org := range quotaOrgs {
		totals[org] = map[string]int64{}
	}
	if len(quotaOrgs) > 0 {
		rows, _ := m.deps.Pool.Query(ctx, `SELECT org_id::text, module, sum(value)::bigint FROM usage.counters
			WHERE month = $1 AND org_id = ANY($2::uuid[]) AND module <> 'uptime' GROUP BY 1, 2`, month, quotaOrgs)
		var org, module string
		var v int64
		if _, err := pgx.ForEachRow(rows, []any{&org, &module, &v}, func() error {
			totals[org][module] = v
			return nil
		}); err != nil {
			return fmt.Errorf("usage totals: %w", err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.pending { // recorded after the flush: not in the database yet
		if t, ok := totals[k.org]; ok && k.month.Equal(month) {
			t[k.module] += v
		}
	}
	m.limits, m.totals, m.month = limits, totals, month
	return nil
}

// loadLimits reads every org's limits, or one org's.
func (m *Module) loadLimits(ctx context.Context, orgID string) (map[string]map[string]limit, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT org_id::text, module, quota, retention_days FROM usage.limits
		WHERE $1 = '' OR org_id::text = $1`, orgID)
	out := map[string]map[string]limit{}
	var org, module string
	var l limit
	_, err := pgx.ForEachRow(rows, []any{&org, &module, &l.Quota, &l.RetentionDays}, func() error {
		if out[org] == nil {
			out[org] = map[string]limit{}
		}
		out[org][module] = l
		l = limit{}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load usage limits: %w", err)
	}
	return out, nil
}

// Limit implements kernel.Usage; read from the database, so a new limit applies at once.
func (m *Module) Limit(ctx context.Context, orgID, module string) (int64, bool, error) {
	var q *int64
	err := m.deps.Pool.QueryRow(ctx, `SELECT quota FROM usage.limits WHERE org_id::text = $1 AND module = $2`, orgID, module).Scan(&q)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && q == nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("usage limit: %w", err)
	}
	return *q, true, nil
}

// Retention implements kernel.Usage.
func (m *Module) Retention(ctx context.Context, module string, globalDays int) ([]kernel.Retention, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT org_id::text, retention_days FROM usage.limits
		WHERE module = $1 AND retention_days < $2 ORDER BY retention_days`, module, globalDays)
	type orgDays struct {
		Org  string
		Days int
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orgDays])
	if err != nil {
		return nil, fmt.Errorf("usage retention: %w", err)
	}
	var out []kernel.Retention
	for _, od := range list {
		_, projects, err := m.orgs.OrgByID(ctx, od.Org)
		if errors.Is(err, kernel.ErrNotFound) || len(projects) == 0 {
			continue // deleted meanwhile, or nothing to delete
		}
		if err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Days != od.Days {
			out = append(out, kernel.Retention{Days: od.Days})
		}
		for _, p := range projects {
			out[len(out)-1].ProjectIDs = append(out[len(out)-1].ProjectIDs, p.ID)
		}
	}
	return out, nil
}
