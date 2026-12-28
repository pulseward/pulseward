// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Ingestion (security ingest keys, Authorization: Bearer <key>):
//
//	POST /ingest/security/v1/events  {"events": [Event]}  -> 200 {accepted, duplicates, rejected: [{index, error}]}
//	GET  /ingest/security/v1/policy  (If-None-Match)      -> 200 Policy with ETag | 304
//
// A batch is answered after its events are committed; invalid events are reported per index and
// must not be resent. Event ids make resends idempotent (same id and timestamp = stored once).
// Detection runs after the commit in the background (detect.go, detector): a slow detection never
// makes the SDK time out and resend.

const (
	maxBody   = 1 << 20
	maxEvents = 500
	refresh   = 60 // seconds between policy polls of the SDK
)

var (
	errTooLarge  = kernel.Errorf(http.StatusRequestEntityTooLarge, "too_large", "Request body too large (at most 1 MB).")
	errTooMany   = kernel.Errorf(http.StatusRequestEntityTooLarge, "too_many_events", "At most %d events per request.", maxEvents)
	errRateLimit = kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Rate limit exceeded, retry later.")
)

func (m *Module) registerIngest(r *kernel.Router) {
	r.Ingest("POST", "/v1/events", m.ingestEvents)
	r.Ingest("GET", "/v1/policy", m.servePolicy)
}

type rejection struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

func (m *Module) ingestEvents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org, proj := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	if ok, wait := m.deps.Usage.Admit(org.ID, "security"); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait.Seconds()+0.999))))
		return kernel.QuotaExceeded("security event")
	}
	var body struct {
		Events []json.RawMessage `json:"events"`
	}
	read := kernel.BodyTimeout(w, r)
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body)
	read()
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return errTooLarge
		}
		return kernel.Errorf(http.StatusBadRequest, "bad_json", "Request body is not valid JSON: %v", err)
	}
	if len(body.Events) > maxEvents {
		return errTooMany
	}
	m.noteSDK(ctx, r, proj.ID)
	if ok, wait := m.limits.Allow(proj.ID, max(1, len(body.Events)), time.Now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait.Seconds()+0.999))))
		return errRateLimit
	}
	now := time.Now().UTC()
	cutoff := m.cutoff(now)
	rejected := []rejection{}
	events := make([]*event, 0, len(body.Events))
	for i, raw := range body.Events {
		var in eventIn
		if err := json.Unmarshal(raw, &in); err != nil {
			rejected = append(rejected, rejection{i, "not a valid event: " + cut(err.Error(), 200)})
			continue
		}
		e, err := in.validate(now, cutoff)
		if err != nil {
			rejected = append(rejected, rejection{i, err.Error()})
			continue
		}
		m.enrich(e)
		events = append(events, e)
	}
	stored, err := m.store(ctx, org.ID, proj.ID, events)
	if err != nil {
		return err
	}
	m.deps.Usage.Record(org.ID, proj.ID, "security", kernel.UnitEvents, int64(len(stored)))
	m.detect(org, proj, stored) // queued: detection never delays the acknowledgement
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"accepted": len(stored), "duplicates": len(events) - len(stored), "rejected": rejected})
	return nil
}

// enrich adds the IP hash and what clientinfo knows (geo, browser); a country sent with the event
// wins over GeoIP. The raw IP stays in e.IP and is stored unless the project or the instance turned that off.
func (m *Module) enrich(e *event) {
	info := clientinfo.Lookup(e.IP, e.UserAgent)
	info.IP = ""
	switch {
	case e.Country == "":
		e.Country = info.CountryCode
	case e.Country != info.CountryCode: // the sender's country wins; the GeoIP place then is not trusted
		info.Country, info.CountryCode, info.Region, info.City = "", e.Country, "", ""
	}
	if info.DeviceType != "bot" && automationUA.MatchString(e.UserAgent) {
		info.DeviceType = "bot" // the event list's bot badge and bot_traffic read it
	}
	b, _ := json.Marshal(info)
	_ = json.Unmarshal(b, &e.Client)
	if name, cat := agentOf(e.UserAgent); name != "" {
		e.Client["agent"], e.Client["agentCategory"] = name, cat
	}
	if e.IP.IsValid() {
		e.IPHash = m.ipHash(e.IP.String())
	}
}

// store inserts events in one transaction and returns the ones that were new.
func (m *Module) store(ctx context.Context, orgID, projectID string, events []*event) ([]*event, error) {
	if len(events) == 0 {
		return nil, nil
	}
	var stored []*event
	fn := func(tx pgx.Tx) error {
		stored = stored[:0]
		var storeIP, reputation bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT store_ip FROM security.policies WHERE project_id = $1), true),
			COALESCE((SELECT reputation FROM security.policies WHERE project_id = $1), false)`, projectID).Scan(&storeIP, &reputation); err != nil {
			return fmt.Errorf("load ip settings: %w", err)
		}
		storeIP = storeIP && m.storeIP.On()
		var b pgx.Batch
		for _, e := range events {
			var ip *string // NULL unless raw IPs are stored
			if storeIP && e.IP.IsValid() {
				s := e.IP.String()
				ip = &s
			}
			tags := []string{}
			if reputation {
				asn, _ := e.Client["asn"].(float64) // enrich round-trips clientinfo through JSON
				tags = m.rep.tags(e.IP, uint32(asn))
			}
			b.Queue(`INSERT INTO security.events (org_id, project_id, id, timestamp, type, outcome, severity, actor_id, email_hash,
				ip, ip_hash, country, client, method, route, status, service, environment, attributes, reputation)
				SELECT $1, $2::uuid, $3::uuid, $4::timestamptz, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20
				-- a clamped event is stored under its arrival time, so the key does not recognise its resend
				WHERE NOT ($21::bool AND EXISTS (SELECT 1 FROM security.events WHERE project_id = $2::uuid AND id = $3::uuid AND timestamp > $4::timestamptz - interval '1 hour'))
				ON CONFLICT DO NOTHING`, orgID, projectID, e.ID, e.Timestamp, e.Type, e.Outcome, e.Severity, e.ActorID, e.EmailHash,
				ip, e.IPHash, e.Country, e.Client, e.Method, e.Route, e.Status, e.Service, e.Environment, e.Attributes, tags, e.Clamped)
		}
		res := tx.SendBatch(ctx, &b)
		for _, e := range events {
			tag, err := res.Exec()
			if err != nil {
				_ = res.Close()
				return err
			}
			if tag.RowsAffected() == 1 {
				stored = append(stored, e)
			}
		}
		return res.Close()
	}
	err := pgx.BeginFunc(ctx, m.deps.Pool, fn)
	if partition.IsMissing(err) {
		if _, perr := m.ensurePartitions(ctx, time.Now()); perr != nil {
			return nil, perr
		}
		err = pgx.BeginFunc(ctx, m.deps.Pool, fn)
	}
	if err != nil {
		return nil, fmt.Errorf("store events: %w", err)
	}
	return stored, nil
}

// cutoff is the oldest storable timestamp: the first day still within retention.
func (m *Module) cutoff(now time.Time) time.Time {
	y, mo, d := now.UTC().Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -m.retention.Get())
}

// Policy as the SDK pulls it (packages/security-sdk/src/types.ts mirrors it).
type policyDoc struct {
	Version        int64 `json:"version"`
	RefreshSeconds int   `json:"refreshSeconds"`
	// Mode only for SDKs before 0.5.0, which read no per-rule action: "enforce" while some rule the
	// SDK runs is on block (`legacyMode`), so they keep blocking until updated. 0.5.0 ignores it.
	Mode string `json:"mode"`
	// Rules: every rule with its action (off, monitor, block); the SDK applies its local ones.
	Rules          map[string]ruleConfig `json:"rules"`
	Blocklist      []policyEntry         `json:"blocklist"`
	Allowlist      []policyEntry         `json:"allowlist"`
	StepUp         []policyEntry         `json:"stepUp"`
	Clear          []clearEntry          `json:"clear"`
	BlockCountries []string              `json:"blockCountries"`
	// TestToken: a request carrying it in X-Pulseward-Test is refused on guarded routes (selftest.go).
	TestToken string `json:"testToken"`
	// AllowCountries: when set, guarded requests with a known country outside it count (requests
	// without a country pass). Never set together with BlockCountries.
	AllowCountries []string `json:"allowCountries"`
	// CountriesAction: what the country lists do: monitor (report what they would refuse) or block.
	CountriesAction string `json:"countriesAction"`
	// BlockReputation and MonitorReputation: IP ranges per reputation category (reputation.go) the
	// project refuses, or only reports, on guarded routes; at most repPolicyCap ranges in all.
	BlockReputation   map[string][]string `json:"blockReputation"`
	MonitorReputation map[string][]string `json:"monitorReputation"`
	// BlockAgents and MonitorAgents: AI agent categories (agents.go) refused, or only reported, on guarded routes.
	BlockAgents   []string `json:"blockAgents"`
	MonitorAgents []string `json:"monitorAgents"`
}

// clearEntry asks the SDKs to lift their local rule blocks and counters of a subject, once per
// instance (by ID): from a clear action or a revoked block, for a day.
type clearEntry struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"` // ip | account
	Value string `json:"value"`
}

type policyEntry struct {
	// ID: the block action's ID (blocklist only), which the SDK reports with the requests it refused.
	ID        string     `json:"id,omitempty"`
	Kind      string     `json:"kind"`
	Value     string     `json:"value"`
	ExpiresAt *time.Time `json:"expiresAt"`
	Reason    string     `json:"reason,omitempty"`
	// ExceptKnownIps: an automatic account block others can trigger; it does not apply to IPs the
	// account signed in from before (the SDK remembers them; other apps check their sessions).
	ExceptKnownIps bool `json:"exceptKnownIps,omitempty"`
	// Since (stepUp entries, "require new sign-in"): when it was asked for; sessions created
	// before it are signed out.
	Since *time.Time `json:"since,omitempty"`
}

type policySettings struct {
	// Mode and AutoBlock: the global switches of policies saved before rule actions (legacyAction).
	Mode             string                `json:"-"`
	Rules            map[string]ruleConfig `json:"rules"` // stored overrides
	AutoBlock        bool                  `json:"-"`
	AutoBlockMinutes int                   `json:"autoBlockMinutes"`
	UserLink         string                `json:"userLink"` // "" or a URL with {userId}
	BlockCountries   []string              `json:"blockCountries"`
	AllowCountries   []string              `json:"allowCountries"`
	CountriesAction  string                `json:"countriesAction"` // monitor | block
	StoreIP          bool                  `json:"storeIp"`         // raw IPs in events (else only their hash)
	Reputation       bool                  `json:"reputation"`      // tag events from listed IPs (reputation.go)
	ReputationBlock  []string              `json:"reputationBlock"` // categories (repBlockable) served as blocks while Reputation is on
	// ReputationMonitor: categories (repBlockable) the SDKs only report while Reputation is on.
	ReputationMonitor []string   `json:"reputationMonitor"`
	BlockAgents       []string   `json:"blockAgents"`   // AI agent categories (agentCategories) the SDKs refuse
	MonitorAgents     []string   `json:"monitorAgents"` // AI agent categories the SDKs only report
	AgentBlocks       bool       `json:"agentBlocks"`   // agents' API tokens may block a finding's subject (contain.go)
	Version           int64      `json:"version"`
	UpdatedAt         *time.Time `json:"updatedAt"`
}

// blocks reports whether some setting refuses requests: a rule or a list with action block.
func (s policySettings) blocks() bool {
	for _, c := range s.effectiveRules() {
		if c.Action == "block" {
			return true
		}
	}
	countries := len(s.BlockCountries)+len(s.AllowCountries) > 0 && s.CountriesAction == "block"
	return countries || len(s.BlockAgents) > 0 || (s.Reputation && len(s.ReputationBlock) > 0)
}

// settings returns a project's stored policy settings, or the defaults.
func (m *Module) settings(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, projectID string) (policySettings, error) {
	s := policySettings{Mode: "monitor", Rules: map[string]ruleConfig{}, AutoBlockMinutes: 60, BlockCountries: []string{},
		AllowCountries: []string{}, CountriesAction: "monitor", StoreIP: true, ReputationBlock: []string{}, ReputationMonitor: slices.Sorted(slices.Values(repBlockable)),
		BlockAgents: []string{}, MonitorAgents: slices.Clone(agentCategories)}
	err := q.QueryRow(ctx, `SELECT mode, rules, auto_block, auto_block_minutes, user_link, block_countries, allow_countries, countries_action, store_ip,
		reputation, reputation_block, reputation_monitor, block_agents, monitor_agents, agent_blocks, version, updated_at FROM security.policies WHERE project_id = $1`,
		projectID).Scan(&s.Mode, &s.Rules, &s.AutoBlock, &s.AutoBlockMinutes, &s.UserLink, &s.BlockCountries, &s.AllowCountries, &s.CountriesAction,
		&s.StoreIP, &s.Reputation, &s.ReputationBlock, &s.ReputationMonitor, &s.BlockAgents, &s.MonitorAgents, &s.AgentBlocks, &s.Version, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("load policy: %w", err)
	}
	return s, nil
}

// accountAliases adds, for every block and new-sign-in account entry, the account's other
// identifiers seen with it in the last 30 days (user ID <-> email hash): a block by user ID then
// also refuses the sign-in, which only knows the email, and a block by email also reaches the
// signed-in session, which only knows the user ID. Pairs come only from this project's successful
// sign-ins and sign-ups (other apps of the org have their own user IDs; other events may name one
// user's ID next to someone else's email). The allowlist is never expanded: an inferred alias must
// not exempt anyone.
func (m *Module) accountAliases(ctx context.Context, orgID, projectID string, doc *policyDoc) error {
	var values []string
	for _, l := range [][]policyEntry{doc.Blocklist, doc.StepUp} {
		for _, e := range l {
			if e.Kind == "account" {
				values = append(values, e.Value)
			}
		}
	}
	if len(values) == 0 {
		return nil
	}
	// ponytail: capped at 1000 pairs; an account with more identifiers than that keeps the rest unaliased.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT DISTINCT actor_id, email_hash FROM security.events
		WHERE org_id = $1 AND project_id = $2 AND type IN ('auth.login.succeeded', 'auth.signup') AND outcome IN ('', 'succeeded')
		AND actor_id <> '' AND email_hash <> '' AND (actor_id = ANY($3) OR email_hash = ANY($3))
		AND timestamp > now() - interval '30 days' LIMIT 1000`, orgID, projectID, values)
	alias := map[string][]string{}
	var id, hash string
	if _, err := pgx.ForEachRow(rows, []any{&id, &hash}, func() error {
		alias[id] = append(alias[id], hash)
		alias[hash] = append(alias[hash], id)
		return nil
	}); err != nil {
		return fmt.Errorf("load account aliases: %w", err)
	}
	expand := func(list []policyEntry) []policyEntry {
		seen := map[string]bool{}
		for _, e := range list {
			if e.Kind == "account" {
				seen[e.Value] = true
			}
		}
		out := list
		for _, e := range list {
			if e.Kind != "account" {
				continue
			}
			for _, a := range alias[e.Value] {
				if !seen[a] {
					seen[a] = true
					c := e
					c.Value = a
					out = append(out, c)
				}
			}
		}
		return out
	}
	doc.Blocklist, doc.StepUp = expand(doc.Blocklist), expand(doc.StepUp)
	return nil
}

// policy builds the document the SDKs pull: settings plus the active actions of the project and
// the org-wide ones as lists. Its version is the project's plus the org's (both only grow).
func (m *Module) policy(ctx context.Context, orgID, projectID string) (policyDoc, error) {
	s, err := m.settings(ctx, m.deps.Pool, projectID)
	if err != nil {
		return policyDoc{}, err
	}
	var orgVersion int64
	if err := m.deps.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM security.org_policies WHERE org_id = $1), 0)`, orgID).Scan(&orgVersion); err != nil {
		return policyDoc{}, fmt.Errorf("load org policy: %w", err)
	}
	rules := s.effectiveRules()
	doc := policyDoc{Version: s.Version + orgVersion, RefreshSeconds: refresh, Mode: legacyMode(rules), TestToken: m.testToken(projectID), Rules: rules,
		Blocklist: []policyEntry{}, Allowlist: []policyEntry{}, StepUp: []policyEntry{}, Clear: []clearEntry{}, BlockCountries: s.BlockCountries,
		AllowCountries: s.AllowCountries, CountriesAction: s.CountriesAction, BlockReputation: map[string][]string{}, MonitorReputation: map[string][]string{},
		BlockAgents: s.BlockAgents, MonitorAgents: s.MonitorAgents}
	if s.Reputation {
		doc.BlockReputation, doc.MonitorReputation = m.rep.blocked(s.ReputationBlock, s.ReputationMonitor)
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, type, kind, value, expires_at, reason, except_known_ips, created_at FROM security.actions
		WHERE (project_id = $1 OR org_id = $2) AND type IN ('block', 'allow', 'step_up') AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
		ORDER BY created_at, id`, projectID, orgID)
	var typ string
	var e policyEntry
	var created time.Time
	_, err = pgx.ForEachRow(rows, []any{&e.ID, &typ, &e.Kind, &e.Value, &e.ExpiresAt, &e.Reason, &e.ExceptKnownIps, &created}, func() error {
		switch typ {
		case "block":
			doc.Blocklist = append(doc.Blocklist, e)
		case "allow":
			doc.Allowlist = append(doc.Allowlist, policyEntry{Kind: e.Kind, Value: e.Value, ExpiresAt: e.ExpiresAt})
		case "step_up":
			since := created // per row: created is reused by every row
			doc.StepUp = append(doc.StepUp, policyEntry{Kind: e.Kind, Value: e.Value, ExpiresAt: e.ExpiresAt, Since: &since})
		}
		return nil
	})
	if err != nil {
		return policyDoc{}, fmt.Errorf("load policy entries: %w", err)
	}
	if err := m.accountAliases(ctx, orgID, projectID, &doc); err != nil {
		return policyDoc{}, err
	}
	rows, _ = m.deps.Pool.Query(ctx, `SELECT id::text, CASE kind WHEN 'cidr' THEN 'ip' ELSE kind END, CASE kind WHEN 'cidr' THEN host(value::cidr) ELSE value END
		FROM security.actions WHERE (project_id = $1 OR org_id = $2)
		AND (kind IN ('ip', 'account') OR (kind = 'cidr' AND family(value::cidr) = 6 AND masklen(value::cidr) = 64)) -- an IPv6 /64 block clears as its IP group
		AND ((type = 'clear' AND expires_at > now()) OR (type = 'block' AND revoked_at > now() - interval '1 day')) ORDER BY created_at, id`, projectID, orgID)
	if doc.Clear, err = pgx.CollectRows(rows, pgx.RowToStructByPos[clearEntry]); err != nil {
		return policyDoc{}, fmt.Errorf("load policy clears: %w", err)
	}
	return doc, nil
}

// servePolicy answers the SDK's poll. The ETag is a hash of the body, so it changes with every
// setting or list change (including an entry expiring) and a 304 costs one query.
func (m *Module) servePolicy(w http.ResponseWriter, r *http.Request) error {
	p := kernel.ProjectFrom(r.Context())
	m.noteSDK(r.Context(), r, p.ID)
	m.noteFetch(r.Context(), r, p.ID)
	doc, err := m.policy(r.Context(), p.OrgID, p.ID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(doc)
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache") // revalidate every time; the ETag makes that cheap
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
	return nil
}

// legacyMode is the policy's mode for SDKs before 0.5.0: "enforce" when a rule the SDK runs is on
// block. Such an SDK then blocks with all its enabled rules (its old enforce mode), as before 0.18.
func legacyMode(rules map[string]ruleConfig) string {
	for _, r := range sdkRules {
		if rules[r.Name].Action == "block" {
			return "enforce"
		}
	}
	return "monitor"
}
