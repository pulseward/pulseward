// SPDX-License-Identifier: AGPL-3.0-only

// Package security is the Security product module: application security detection and response.
// Apps report security events with the security SDK (@pulseward/security), which also
// detects and blocks locally; the platform stores the events, correlates them across the apps of
// an organization (findings), alerts, and serves the policy the SDKs pull.
//
// Files: model.go is the event and policy contract, ingest.go receives events and serves the
// policy, detect.go holds the platform rules and raises findings, api.go serves the dashboard,
// actions.go the response actions and policy settings, alert.go the alert rules (notification channels),
// partitions.go creates and drops the day partitions (retention), reputation.go keeps the IP
// reputation lists.
package security

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"io/fs"
	"net/netip"
	"os"
	"sync"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	defaultRetention = 30   // days of raw events; findings and actions are kept
	defaultRate      = 1000 // events per second and project, bursts up to 10x
)

type Module struct {
	deps      kernel.Deps
	retention *kernel.Setting
	rate      *kernel.Setting
	storeIP   *kernel.Setting
	ipKey     []byte // HMAC key for ip_hash
	testKey   []byte // HMAC key for the block self-test token (selftest.go)
	limits    *ratelimit.Limiter
	dir       kernel.Directory // assignee names
	tenancy   kernel.Tenancy   // who may be assigned
	det       *detector        // background detection queue
	rep       *reputation      // IP reputation lists (reputation.go)
	sdk       sdkSeen          // SDK version write throttle (sdk.go)
}

// New reads PULSEWARD_SECURITY_RETENTION_DAYS (default 30), PULSEWARD_SECURITY_RATE_LIMIT (events
// per second and project, default 1000) and PULSEWARD_SECURITY_STORE_IP (default true; false never stores raw IPs, whatever a project sets).
func New(deps kernel.Deps) *Module {
	if deps.Usage == nil {
		deps.Usage = kernel.NopUsage{} // tests and unwired setups
	}
	rate := kernel.NewSetting("security.rate_limit", "Security: events per second and project", "PULSEWARD_SECURITY_RATE_LIMIT", defaultRate, 1, 1_000_000)
	m := &Module{
		deps:      deps,
		rate:      rate,
		retention: kernel.NewSetting("security.retention_days", "Security", "PULSEWARD_SECURITY_RETENTION_DAYS", defaultRetention, 1, partition.MaxDays),
		storeIP:   kernel.NewSwitch("security.store_ip", "Security", "PULSEWARD_SECURITY_STORE_IP"),
		limits:    ratelimit.NewFunc(func() float64 { return float64(rate.Get()) }),
	}
	// ponytail: read here because kernel.Deps carries no secret; auth validates the variable at startup.
	master, _ := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	h := hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/security/ip-hash"))
	m.ipKey = h.Sum(nil)
	h = hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/security/test-token"))
	m.testKey = h.Sum(nil)
	m.det = newDetector(deps.Log, maxPendingChecks)
	m.rep = newReputation()
	return m
}

// SetCore wires the user directory (auth) and tenancy for assignees; called once at startup.
func (m *Module) SetCore(dir kernel.Directory, ten kernel.Tenancy) { m.dir, m.tenancy = dir, ten }

// Settings implements kernel.Configurable.
func (m *Module) Settings() []*kernel.Setting {
	return []*kernel.Setting{m.retention, m.rate, m.storeIP}
}

func (*Module) Info() kernel.Info { return kernel.Info{ID: "security", Label: "Security"} }

func (*Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (*Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "security.overview.view", Label: "View Security", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "security.settings.manage", Label: "Manage Security policies", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Sensitive: "Decides which detection rules and lists block requests", Requires: []string{"security.overview.view"}},
		{Key: "security.findings.manage", Label: "Triage, assign and comment on security findings", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember,
			Requires: []string{"security.overview.view"}},
		{Key: "security.alerts.manage", Label: "Manage security alert rules", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Requires: []string{"security.overview.view"}},
		{Key: "security.actions.manage", Label: "Block and allow IPs and accounts", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Sensitive: "Blocks reach real users of the apps", Requires: []string{"security.overview.view"}},
		{Key: "security.findings.comment", Label: "Add an assessment to security findings, without triaging them", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember,
			Requires: []string{"security.overview.view"}},
		{Key: "security.actions.contain", Label: "Let an agent's API token block a finding's IP or account for up to 24 hours", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Sensitive: "Blocks reach real users of the apps, in projects that switched it on", Requires: []string{"security.overview.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	m.registerIngest(r)
	m.registerAPI(r)
	m.registerActions(r)
	m.registerAlertAPI(r)
	m.registerComments(r)
	return nil
}

// Run keeps the event partitions and evaluates the detection queue; it returns once both stopped.
func (m *Module) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { m.runDetect(ctx) })
	wg.Go(func() { m.runReputation(ctx) })
	wg.Go(func() {
		partitions.RunOrgRetention(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.deps.Usage, "security", m.retention.Get, "project_id = ANY($1::uuid[])")
	})
	return m.runPartitions(ctx)
}

// ipHash is the keyed hash an IP is stored and looked up by (32 hex). IPv6 is hashed by its /64
// (one host usually controls a whole /64; the SDK keys it the same way), so rotating addresses
// inside it never evades an IP rule. Events hashed before this by their full IPv6 address keep
// their old hash; rule windows are minutes to hours, so only IP profiles of older IPv6 events
// split into two hashes.
func (m *Module) ipHash(ip string) string {
	if ip == "" {
		return ""
	}
	h := hmac.New(sha256.New, m.ipKey)
	h.Write([]byte(ipGroup(ip)))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// ipGroup is the grouping key of an IP: IPv4 (also IPv4-mapped IPv6) canonical, IPv6 its /64 prefix.
// A value that is no address is returned as given.
func ipGroup(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}
