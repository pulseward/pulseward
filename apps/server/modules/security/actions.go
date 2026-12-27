// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Response actions and policy settings, per project (/api/v1/orgs/{org}/projects/{project}/security/...).
// Every change is audited and bumps the policy version; the SDKs see it on their next poll.
//
//	POST /actions {type, kind, value, minutes?, reason?, findingId?} -> 201 {action}  audit security.action.created
//	POST /actions/{id}/revoke                                       -> {action}      audit security.action.revoked
//
// The same two routes at /api/v1/orgs/{org}/security/actions (Org routes) create and revoke
// org-wide actions: they apply to every project of the org, including later ones. They need
// security.actions.manage org-wide (role or org-wide grant); a project grant is not enough.
//
//	GET  /policy -> {settings, rules, catalog, document, orgAutoBlock, instanceStoreIp, reputationSources}
//	PUT  /policy {rules, autoBlockMinutes, userLink, blockCountries, storeIp?, allowCountries?, countriesAction?, reputation?, reputationBlock?,
//	              reputationMonitor?, blockAgents?, monitorAgents?, agentBlocks?} -> same   audit security.policy.updated
//
// Every rule in rules carries its action (off | monitor | block); rules left out keep their
// defaults (monitor). The list settings marked ? are unchanged when absent.
//
// Org route (security.settings.manage org-wide; a project grant is not enough):
//
//	PUT  /org-policy {autoBlockOrgWide} -> {autoBlockOrgWide}   audit security.org_policy.updated
//
// autoBlockOrgWide lets automatic blocks of findings spanning several projects apply org-wide
// (detect.go autoBlock); off (default), they block in the raising project only.
//
// Actions: block / allow (ip, cidr, account) and step_up (account) become the policy's lists while
// active (not revoked, not expired); lock_suggested (account) only records the recommendation for
// the app's team. Blocks are temporary by default and always revocable. clear (ip, account) lifts
// the SDKs' local rule blocks of the subject: it stays in the policy's clear list for a day (fixed,
// not revocable), like every revoked ip/account block, and each SDK instance applies it once.
func (m *Module) registerActions(r *kernel.Router) {
	r.Project("POST", "/actions", "security.actions.manage", m.createAction)
	r.Project("POST", "/actions/{id}/revoke", "security.actions.manage", m.revokeAction)
	r.Org("POST", "/actions", "security.actions.manage", m.createAction)
	r.Org("POST", "/actions/{id}/revoke", "security.actions.manage", m.revokeAction)
	r.Project("POST", "/findings/{id}/contain", "security.actions.contain", m.containFinding)
	r.Project("GET", "/policy", "security.overview.view", m.getPolicy)
	r.Project("PUT", "/policy", "security.settings.manage", m.putPolicy)
	r.Org("PUT", "/org-policy", "security.settings.manage", m.putOrgPolicy)
}

type actionJSON struct {
	ID        string         `json:"id"`
	ProjectID string         `json:"-"`
	Project   string         `json:"project"` // "" for org-wide actions
	OrgWide   bool           `json:"orgWide"`
	FindingID *string        `json:"findingId"`
	Type      string         `json:"type"`
	Kind      string         `json:"kind"`
	Value     string         `json:"value"`
	Reason    string         `json:"reason"`
	Automatic bool           `json:"automatic"`
	ByAgent   bool           `json:"byAgent"` // created with an API token through contain.go
	ExpiresAt *time.Time     `json:"expiresAt"`
	CreatedBy *kernel.Person `json:"createdBy"`
	CreatedAt time.Time      `json:"createdAt"`
	RevokedAt *time.Time     `json:"revokedAt"`
	RevokedBy *kernel.Person `json:"revokedBy"`
	Active    bool           `json:"active"`
	// Refused: requests the SDKs refused for this block since it was created (blocks only; SDK 0.6.0+).
	Refused *int64 `json:"refused,omitempty"`
	creator *string
	revoker *string
}

const actionCols = `id::text, COALESCE(project_id::text, ''), finding_id::text, type, kind, value, reason, automatic, expires_at, created_by::text,
	created_at, revoked_at, revoked_by::text, revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()), token_id IS NOT NULL`

func scanAction(row pgx.CollectableRow) (actionJSON, error) {
	var a actionJSON
	err := row.Scan(&a.ID, &a.ProjectID, &a.FindingID, &a.Type, &a.Kind, &a.Value, &a.Reason, &a.Automatic, &a.ExpiresAt, &a.creator,
		&a.CreatedAt, &a.RevokedAt, &a.revoker, &a.Active, &a.ByAgent)
	return a, err
}

// actions lists actions of the visible projects and the org-wide ones matching where ($1 = project IDs).
func (m *Module) actions(ctx context.Context, where string, extra []any, limit int) ([]actionJSON, bool, error) {
	orgArg := "$" + strconv.Itoa(len(extra)+2)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+actionCols+` FROM security.actions WHERE (project_id = ANY($1) OR org_id = `+orgArg+`::uuid) AND `+where+
		` ORDER BY created_at DESC, id DESC LIMIT `+strconv.Itoa(limit+1), append(append([]any{kernel.ProjectIDs(ctx)}, extra...), kernel.OrgFrom(ctx).ID)...)
	list, err := pgx.CollectRows(rows, scanAction)
	if err != nil {
		return nil, false, fmt.Errorf("list actions: %w", err)
	}
	more := len(list) > limit
	if more {
		list = list[:limit]
	}
	if err := m.refused(ctx, list); err != nil {
		return nil, false, err
	}
	return list, more, m.decorateActions(ctx, list)
}

// refused counts per block action the requests the SDKs of the visible projects refused for it since
// it was created: access.blocked reports with its ID in attributes.action (refusalReport).
// ponytail: one grouped query over the index events_refused_idx; old blocks reach back to the retention cutoff.
func (m *Module) refused(ctx context.Context, list []actionJSON) error {
	var ids []string
	var since time.Time
	for _, a := range list {
		if a.Type == "block" {
			ids = append(ids, a.ID)
			if since.IsZero() || a.CreatedAt.Before(since) {
				since = a.CreatedAt
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT attributes->>'action', sum(`+reportCount+`)::bigint FROM security.events
		WHERE type = 'access.blocked' AND attributes->>'action' = ANY($1) AND timestamp >= $2 AND project_id = ANY($3) GROUP BY 1`,
		ids, since, kernel.ProjectIDs(ctx))
	n := map[string]int64{}
	var id string
	var c int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &c}, func() error { n[id] = c; return nil }); err != nil {
		return fmt.Errorf("refused requests: %w", err)
	}
	for i := range list {
		if list[i].Type == "block" {
			v := n[list[i].ID]
			list[i].Refused = &v
		}
	}
	return nil
}

// decorateActions resolves project slugs and the people (names only, never emails).
func (m *Module) decorateActions(ctx context.Context, list []actionJSON) error {
	slug := kernel.ProjectSlugs(ctx)
	if p := kernel.ProjectFrom(ctx); p.ID != "" {
		slug[p.ID] = p.Slug
	}
	var ids []string
	for i := range list {
		list[i].Project, list[i].OrgWide = slug[list[i].ProjectID], list[i].ProjectID == ""
		for _, id := range []*string{list[i].creator, list[i].revoker} {
			if id != nil && !slices.Contains(ids, *id) {
				ids = append(ids, *id)
			}
		}
	}
	if len(ids) == 0 || m.dir == nil {
		return nil
	}
	users, err := m.dir.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("action users: %w", err)
	}
	org := kernel.OrgFrom(ctx)
	see := map[string]bool{} // user and project: may (still) see it
	who := func(id *string, project string) (*kernel.Person, error) {
		if id == nil {
			return nil, nil
		}
		u, ok := users[*id]
		if ok && m.tenancy != nil {
			key := *id + project
			if _, done := see[key]; !done {
				var proj *kernel.Project
				if project != "" {
					proj = &kernel.Project{ID: project, OrgID: org.ID}
				}
				if see[key], err = m.tenancy.UserCan(ctx, *id, "security.overview.view", org, proj); err != nil {
					return nil, fmt.Errorf("action user access: %w", err)
				}
			}
			ok = see[key]
		}
		if !ok {
			return &kernel.Person{ID: *id, Former: true}, nil
		}
		return &kernel.Person{ID: *id, Name: u.Name, AvatarURL: u.AvatarURL}, nil
	}
	for i := range list {
		if list[i].CreatedBy, err = who(list[i].creator, list[i].ProjectID); err != nil {
			return err
		}
		if list[i].RevokedBy, err = who(list[i].revoker, list[i].ProjectID); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) listActions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	var a args
	a.add(nil) // $1 = project IDs
	where := "true"
	if q.Get("active") == "true" {
		where += ` AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) AND type <> 'lock_suggested'`
	}
	if s := q.Get("finding"); s != "" {
		if !uuidRe.MatchString(s) {
			return kernel.Invalid(map[string]string{"finding": "is invalid"})
		}
		where += ` AND finding_id = ` + a.add(s)
	}
	if s := q.Get("type"); s != "" {
		where += ` AND type = ` + a.add(s)
	}
	// q: an IP matches its own entries and the ranges containing it; anything else an account (an
	// email is hashed like stored values) or text in the value or reason.
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		if len(s) > 200 {
			return kernel.Invalid(map[string]string{"q": "must be at most 200 characters"})
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			p := a.add(ip.Unmap().WithZone("").String())
			// CASE: the cast must never see another kind's value (AND does not fix the order).
			where += ` AND CASE kind WHEN 'ip' THEN value = ` + p + ` WHEN 'cidr' THEN ` + p + `::inet <<= value::cidr ELSE false END`
		} else {
			where += ` AND (value = ` + a.add(accountKey(s)) + ` OR value ILIKE ` + a.add(db.Contains(s)) + ` OR reason ILIKE ` + a.add(db.Contains(s)) + `)`
		}
	}
	if c := q.Get("cursor"); c != "" {
		t, id, err := decodeCursor(c)
		if err != nil {
			return err
		}
		where += ` AND (created_at, id) < (` + a.add(t) + `, ` + a.add(id) + `::uuid)`
	}
	list, more, err := m.actions(ctx, where, a[1:], pageSize)
	if err != nil {
		return err
	}
	var next *string
	if more {
		c := encodeCursor(list[len(list)-1].CreatedAt, list[len(list)-1].ID)
		next = &c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"actions": list, "nextCursor": next})
	return nil
}

var actionKinds = map[string][]string{
	"block":          {"ip", "cidr", "account"},
	"allow":          {"ip", "cidr", "account"},
	"step_up":        {"account"},
	"lock_suggested": {"account"},
	"clear":          {"ip", "account"},
}

const clearMinutes = 1440 // how long a clear stays in the policy: long enough for every SDK instance to poll

// normalizeValue validates an action value of kind and returns its canonical form. An email for
// an account is hashed like the SDK does, so the raw email is never stored.
func normalizeValue(kind, v string) (string, string) {
	v = strings.TrimSpace(v)
	switch kind {
	case "ip":
		a, err := netip.ParseAddr(v)
		if err != nil {
			return "", "must be an IP address"
		}
		return a.Unmap().WithZone("").String(), ""
	case "cidr":
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return "", "must be a CIDR range like 203.0.113.0/24"
		}
		if p.Addr().Is4In6() { // ::ffff:203.0.113.0/120 is 203.0.113.0/24: requests are matched as IPv4
			if p.Bits() < 96 {
				return "", "is too wide (at least /8 for IPv4, /16 for IPv6)"
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		if (p.Addr().Is4() && p.Bits() < 8) || (p.Addr().Is6() && p.Bits() < 16) {
			return "", "is too wide (at least /8 for IPv4, /16 for IPv6)"
		}
		return p.Masked().String(), ""
	case "account":
		if v == "" || len(v) > 200 {
			return "", "must be a user ID, email or email hash"
		}
		if strings.Contains(v, "@") {
			sum := sha256.Sum256([]byte(strings.ToLower(v)))
			return hex.EncodeToString(sum[:]), ""
		}
		return v, ""
	}
	return "", "is invalid"
}

// createAction serves the project route and the org route (no project in the context: org-wide).
func (m *Module) createAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org, p := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	var in struct {
		Type      string  `json:"type"`
		Kind      string  `json:"kind"`
		Value     string  `json:"value"`
		Minutes   *int    `json:"minutes"` // null = until revoked
		Reason    string  `json:"reason"`
		FindingID *string `json:"findingId"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	kinds, ok := actionKinds[in.Type]
	if !ok {
		bad["type"] = "must be block, allow, step_up, lock_suggested or clear"
	} else if !slices.Contains(kinds, in.Kind) {
		bad["kind"] = "must be one of " + strings.Join(kinds, ", ") + " for this action"
	}
	value, msg := normalizeValue(in.Kind, in.Value)
	if msg != "" && bad["kind"] == "" {
		bad["value"] = msg
	}
	if in.Minutes != nil && (*in.Minutes < 1 || *in.Minutes > 525600) {
		bad["minutes"] = "must be between 1 and 525600 (one year)"
	}
	switch in.Type {
	case "lock_suggested":
		in.Minutes = nil
	case "clear":
		in.Minutes = new(clearMinutes)
	}
	in.Reason = cut(strings.TrimSpace(in.Reason), 500)
	if in.FindingID != nil {
		var found bool
		if uuidRe.MatchString(*in.FindingID) {
			if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security.findings WHERE id = $1 AND org_id = $2
				AND ($3 = '' OR project_id = NULLIF($3, '')::uuid OR NULLIF($3, '')::uuid = ANY(projects)))`, *in.FindingID, org.ID, p.ID).Scan(&found); err != nil {
				return fmt.Errorf("action finding: %w", err)
			}
		}
		if !found {
			bad["findingId"] = "is not a finding of this project or organization"
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	var id string
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		projectID, orgID := nullIf(p.ID), nullIf(org.ID)
		if projectID != nil {
			orgID = nil
		}
		if err := tx.QueryRow(ctx, `INSERT INTO security.actions (project_id, org_id, finding_id, type, kind, value, reason, expires_at, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, CASE WHEN $8::int IS NULL THEN NULL ELSE now() + make_interval(mins => $8) END, $9)
			RETURNING id::text`, projectID, orgID, in.FindingID, in.Type, in.Kind, value, in.Reason, in.Minutes, pr.UserID).Scan(&id); err != nil {
			return fmt.Errorf("insert action: %w", err)
		}
		return bumpScope(ctx, tx, org.ID, p.ID)
	})
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.action.created", OrgID: org.ID, ProjectID: p.ID, TargetType: "action",
		TargetID: id, Meta: map[string]any{"type": in.Type, "kind": in.Kind, "value": value, "minutes": in.Minutes, "finding": in.FindingID, "orgWide": p.ID == ""}})
	a, err := m.action(ctx, id)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"action": a})
	return nil
}

// action loads one action of the route's project, or an org-wide one of the org on the org route.
func (m *Module) action(ctx context.Context, id string) (actionJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+actionCols+` FROM security.actions WHERE id = $1 AND `+scopeSQL,
		id, kernel.ProjectFrom(ctx).ID, kernel.OrgFrom(ctx).ID)
	a, err := pgx.CollectExactlyOneRow(rows, scanAction)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, kernel.Errorf(http.StatusNotFound, "not_found", "Action not found.")
	}
	if err != nil {
		return a, fmt.Errorf("load action: %w", err)
	}
	list := []actionJSON{a}
	return list[0], m.decorateActions(ctx, list)
}

// scopeSQL selects the actions of the route ($2 project ID, "" on the org route; $3 org ID).
const scopeSQL = `CASE WHEN $2 = '' THEN org_id = $3::uuid ELSE project_id = NULLIF($2, '')::uuid END`

func nullIf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// revokeAction serves the project route and the org route (org-wide actions).
func (m *Module) revokeAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org, p := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Action not found.")
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	var a actionJSON
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE security.actions SET revoked_at = now(), revoked_by = $4 WHERE id = $1 AND `+scopeSQL+`
			AND revoked_at IS NULL AND type <> 'clear'`, id, p.ID, org.ID, pr.UserID)
		if err != nil {
			return fmt.Errorf("revoke action: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return kernel.Errorf(http.StatusNotFound, "not_found", "Action not found or already revoked.")
		}
		return bumpScope(ctx, tx, org.ID, p.ID)
	})
	if err != nil {
		return err
	}
	if a, err = m.action(ctx, id); err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.action.revoked", OrgID: org.ID, ProjectID: p.ID, TargetType: "action",
		TargetID: id, Meta: map[string]any{"type": a.Type, "kind": a.Kind, "value": a.Value, "orgWide": a.OrgWide}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"action": a})
	return nil
}

func (m *Module) writePolicy(w http.ResponseWriter, ctx context.Context) error {
	p := kernel.ProjectFrom(ctx)
	s, err := m.settings(ctx, m.deps.Pool, p.ID)
	if err != nil {
		return err
	}
	doc, err := m.policy(ctx, p.OrgID, p.ID)
	if err != nil {
		return err
	}
	var orgAuto bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT auto_block_org_wide FROM security.org_policies WHERE org_id = $1), false)`, p.OrgID).Scan(&orgAuto); err != nil {
		return fmt.Errorf("load org policy: %w", err)
	}
	sources, err := m.repSources(ctx)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"settings": s, "rules": s.effectiveRules(), "catalog": allRules(), "document": doc, "orgAutoBlock": orgAuto,
		"instanceStoreIp": m.storeIP.On(), "reputationSources": sources})
	return nil
}

func (m *Module) putOrgPolicy(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	var in struct {
		AutoBlockOrgWide bool `json:"autoBlockOrgWide"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO security.org_policies (org_id, auto_block_org_wide) VALUES ($1, $2)
		ON CONFLICT (org_id) DO UPDATE SET auto_block_org_wide = $2, updated_at = now()`, org.ID, in.AutoBlockOrgWide); err != nil {
		return fmt.Errorf("save org policy: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.org_policy.updated", OrgID: org.ID, TargetType: "org_policy", TargetID: org.ID,
		Meta: map[string]any{"autoBlockOrgWide": in.AutoBlockOrgWide}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"autoBlockOrgWide": in.AutoBlockOrgWide})
	return nil
}

func (m *Module) getPolicy(w http.ResponseWriter, r *http.Request) error {
	return m.writePolicy(w, r.Context())
}

func (m *Module) putPolicy(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var in struct {
		Rules            map[string]ruleConfig `json:"rules"`
		AutoBlockMinutes int                   `json:"autoBlockMinutes"`
		UserLink         string                `json:"userLink"`
		BlockCountries   []string              `json:"blockCountries"`
		StoreIP          *bool                 `json:"storeIp"` // absent: unchanged
		// Absent: unchanged (clients older than these settings send none of them).
		AllowCountries    *[]string `json:"allowCountries"`
		CountriesAction   *string   `json:"countriesAction"`
		Reputation        *bool     `json:"reputation"`
		ReputationBlock   *[]string `json:"reputationBlock"`
		ReputationMonitor *[]string `json:"reputationMonitor"`
		BlockAgents       *[]string `json:"blockAgents"`
		MonitorAgents     *[]string `json:"monitorAgents"`
		AgentBlocks       *bool     `json:"agentBlocks"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	cur, err := m.settings(ctx, m.deps.Pool, p.ID)
	if err != nil {
		return err
	}
	if in.AllowCountries == nil {
		in.AllowCountries = &cur.AllowCountries
	}
	if in.Reputation == nil {
		in.Reputation = &cur.Reputation
	}
	if in.ReputationBlock == nil {
		in.ReputationBlock = &cur.ReputationBlock
	}
	if in.CountriesAction == nil {
		in.CountriesAction = &cur.CountriesAction
	}
	if in.ReputationMonitor == nil {
		in.ReputationMonitor = &cur.ReputationMonitor
	}
	if in.BlockAgents == nil {
		in.BlockAgents = &cur.BlockAgents
	}
	if in.MonitorAgents == nil {
		in.MonitorAgents = &cur.MonitorAgents
	}
	if in.AgentBlocks == nil {
		in.AgentBlocks = &cur.AgentBlocks
	}
	bad := map[string]string{}
	if *in.CountriesAction != "monitor" && *in.CountriesAction != "block" {
		bad["countriesAction"] = "must be monitor or block"
	}
	in.UserLink = strings.TrimSpace(in.UserLink)
	if msg := checkUserLink(in.UserLink); msg != "" {
		bad["userLink"] = msg
	}
	countries, cerr := countryList(in.BlockCountries)
	if cerr != nil {
		bad["blockCountries"] = cerr.Error()
	}
	in.BlockCountries = countries
	allow, aerr := countryList(*in.AllowCountries)
	switch {
	case aerr != nil:
		bad["allowCountries"] = aerr.Error()
	case len(allow) > 0 && len(countries) > 0:
		bad["allowCountries"] = "cannot be combined with blocked countries: use either an allowlist or a blocklist of countries"
	}
	in.AllowCountries = &allow
	// A category both blocked and monitored blocks.
	repBlock, msg := categoryList(*in.ReputationBlock, repBlockable, nil)
	if msg != "" {
		bad["reputationBlock"] = msg + " (datacenter is a tag, not a block)"
	}
	repMonitor, msg := categoryList(*in.ReputationMonitor, repBlockable, repBlock)
	if msg != "" {
		bad["reputationMonitor"] = msg + " (datacenter is a tag, not a block)"
	}
	in.ReputationBlock, in.ReputationMonitor = &repBlock, &repMonitor
	agents, msg := categoryList(*in.BlockAgents, agentCategories, nil)
	if msg != "" {
		bad["blockAgents"] = msg
	}
	monitorAgents, msg := categoryList(*in.MonitorAgents, agentCategories, agents)
	if msg != "" {
		bad["monitorAgents"] = msg
	}
	in.BlockAgents, in.MonitorAgents = &agents, &monitorAgents
	if in.AutoBlockMinutes < 1 || in.AutoBlockMinutes > 10080 {
		bad["autoBlockMinutes"] = "must be between 1 and 10080 (one week)"
	}
	known := map[string]ruleInfo{}
	for _, r := range allRules() {
		known[r.Name] = r
	}
	for name, c := range in.Rules {
		f := "rules." + name + "."
		if _, ok := known[name]; !ok {
			bad["rules."+name] = "is not a known rule"
			continue
		}
		if !slices.Contains(ruleActions, c.Action) {
			bad[f+"action"] = "must be off, monitor or block"
		} else if c.Action == "block" && known[name].ReportOnly {
			bad[f+"action"] = "must be off or monitor: a third-party page can cause this rule's events, so it never blocks"
		}
		if c.Limit < 1 || c.Limit > 1_000_000 {
			bad[f+"limit"] = "must be between 1 and 1000000"
		}
		if c.WindowSeconds < 1 || c.WindowSeconds > 90*86400 {
			bad[f+"windowSeconds"] = "must be between 1 second and 90 days"
		}
		if c.BlockSeconds < 0 || c.BlockSeconds > 30*86400 {
			bad[f+"blockSeconds"] = "must be between 0 and 30 days"
		}
		if c.Severity != "" && !slices.Contains(ruleSeverities, c.Severity) {
			bad[f+"severity"] = "must be low, medium, high or critical (empty: the rule's default)"
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if in.Rules == nil {
		in.Rules = map[string]ruleConfig{}
	}
	for name, c := range in.Rules { // store only what differs from the defaults
		if p := platformRuleByName(name); p != nil && c.Severity == p.Severity {
			c.Severity = ""
		}
		c.Enabled, c.AutoBlock = c.Action != "off", nil
		in.Rules[name] = c
		if known[name].Default.same(c) {
			delete(in.Rules, name)
		}
	}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var storeIP bool
		// Every action is stored with the rules now: mode and auto block go back to their neutral
		// values, so the defaults left out of rules read as monitor (legacyAction).
		if err := tx.QueryRow(ctx, `INSERT INTO security.policies (project_id, mode, rules, auto_block, auto_block_minutes, user_link, block_countries, store_ip,
			allow_countries, countries_action, reputation, reputation_block, reputation_monitor, block_agents, monitor_agents, agent_blocks)
			VALUES ($1, 'monitor', $2, false, $3, $4, $5, COALESCE($6, true), $7, $8, $9, $10, $11, $12, $13, $14) ON CONFLICT (project_id) DO UPDATE SET
			mode = 'monitor', rules = $2, auto_block = false, auto_block_minutes = $3, user_link = $4, block_countries = $5,
			store_ip = COALESCE($6, security.policies.store_ip), allow_countries = $7, countries_action = $8, reputation = $9, reputation_block = $10,
			reputation_monitor = $11, block_agents = $12, monitor_agents = $13, agent_blocks = $14,
			version = security.policies.version + 1, updated_at = now() RETURNING store_ip`,
			p.ID, in.Rules, in.AutoBlockMinutes, in.UserLink, in.BlockCountries, in.StoreIP, *in.AllowCountries, *in.CountriesAction,
			*in.Reputation, *in.ReputationBlock, *in.ReputationMonitor, *in.BlockAgents, *in.MonitorAgents, *in.AgentBlocks).Scan(&storeIP); err != nil {
			return fmt.Errorf("save policy: %w", err)
		}
		if storeIP {
			return nil
		}
		// Hash only: the raw IPs already stored go too (findings and blocks keep theirs: blocking needs them).
		// ponytail: one UPDATE in the request; batch it if projects with millions of stored IPs make saving slow.
		if _, err := tx.Exec(ctx, `UPDATE security.events SET ip = NULL WHERE project_id = $1 AND ip IS NOT NULL`, p.ID); err != nil {
			return fmt.Errorf("clear stored ips: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.policy.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "policy",
		TargetID: p.ID, Meta: map[string]any{"autoBlockMinutes": in.AutoBlockMinutes, "userLink": in.UserLink, "countriesAction": *in.CountriesAction,
			"blockCountries": in.BlockCountries, "storeIp": in.StoreIP, "overrides": slices.Sorted(maps.Keys(in.Rules)),
			"allowCountries": *in.AllowCountries, "reputation": *in.Reputation, "reputationBlock": *in.ReputationBlock,
			"reputationMonitor": *in.ReputationMonitor, "blockAgents": *in.BlockAgents, "monitorAgents": *in.MonitorAgents, "agentBlocks": *in.AgentBlocks,
			"actions": ruleActionsOf(in.Rules)}})
	if *in.Reputation && !cur.Reputation {
		m.rep.wake() // first download soon after it is first turned on
	}
	return m.writePolicy(w, ctx)
}

// categoryList dedupes and sorts categories, all from allowed and none in except (dropped); msg
// names the allowed values when one is unknown.
func categoryList(in, allowed, except []string) (out []string, msg string) {
	out = []string{}
	for _, c := range in {
		if !slices.Contains(allowed, c) {
			return out, "must list only " + strings.Join(allowed, ", ")
		}
		if !slices.Contains(out, c) && !slices.Contains(except, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out, ""
}

// ruleActionsOf maps the stored rule overrides to their actions, for the audit log.
func ruleActionsOf(rules map[string]ruleConfig) map[string]string {
	out := map[string]string{}
	for name, c := range rules {
		out[name] = c.Action
	}
	return out
}

// countryList normalizes a country list (blocked or allowed): upper case, unique, sorted ISO 3166-1 alpha-2 codes or T1 (Tor).
func countryList(in []string) ([]string, error) {
	out := []string{}
	for _, c := range in {
		c = strings.ToUpper(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if c == "XX" || !countryRe.MatchString(c) {
			return nil, fmt.Errorf("%q is not an ISO 3166-1 alpha-2 code or T1 (Tor)", c)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if len(out) > 250 {
		return nil, fmt.Errorf("at most 250 countries")
	}
	slices.Sort(out)
	return out, nil
}

// checkUserLink validates a user link template: empty, or an http(s) URL containing {userId}.
func checkUserLink(l string) string {
	if l == "" {
		return ""
	}
	if len(l) > 500 || !strings.Contains(l, "{userId}") {
		return "must contain {userId} (at most 500 characters)"
	}
	u, err := url.Parse(strings.ReplaceAll(l, "{userId}", "x"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "must be an http or https URL"
	}
	return ""
}

// userURL fills a user link template.
func userURL(tmpl, userID string) string {
	return strings.ReplaceAll(tmpl, "{userId}", url.PathEscape(userID))
}
