// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Integration coverage: which event classes of the SDK catalog (INTEGRATION_PROMPT.md) each project
// has sent recently, so a user (or their coding assistant) can see what the integration still misses.
//
//	GET /coverage?project -> {since, projects: [{project, checks: [{key, label, hint, optional, type, lastSeen, count}],
//	                          sdk: {versions: [{version, lastSeen}], running, latest, outdated, missing, current, clearsAt} | null}]}
//
// Every visible project is listed (in kernel.ProjectsFrom order); the environment filter is ignored,
// because test events from development count too.

const coverageWindow = 7 * 24 * time.Hour

type coverageCheck struct {
	Key, Label, Hint string
	Optional         bool
	types            []string // exact types; one ending in "." matches by prefix ("" = any event)
	reason           string   // also requires attributes.reason (the events list cannot filter on it)
}

var coverageChecks = []coverageCheck{
	{Key: "events", Label: "Events arrive", Hint: "The SDK has an endpoint and a Security ingest key.", types: []string{""}},
	// policy and guarded come from the policy fetches (selftest.go), not from events.
	{Key: "policy", Label: "Policy picked up", Hint: "The app fetches its policy (GET /v1/policy, every minute), so blocks and settings from Pulseward reach it."},
	{Key: "guarded", Label: "Requests guarded", Hint: "The SDK's guard (or check) runs before the app's routes and says so on each policy fetch. Without it the app blocks nothing."},
	{Key: "block_test", Label: "Blocking works", Hint: "Send one request with the test header below to a guarded route: the app answers 403 and reports it.", types: []string{"access.blocked"}, reason: "test"},
	{Key: "login_failed", Label: "Failed sign-in", Hint: "auth.login.failed: brute force and credential stuffing detection.", types: []string{"auth.login.failed"}},
	{Key: "login_succeeded", Label: "Successful sign-in", Hint: "auth.login.succeeded: new countries, account takeover.", types: []string{"auth.login.succeeded"}},
	{Key: "signup", Label: "Sign-up", Hint: "auth.signup: sign-up abuse.", types: []string{"auth.signup"}},
	{Key: "password_reset", Label: "Password reset", Hint: "auth.password_reset.*: reset abuse, account takeover.", types: []string{"auth.password_reset."}},
	{Key: "access_denied", Label: "Permission denied", Hint: "access.denied: authorization probing (IDOR).", types: []string{"access.denied"}},
	{Key: "admin_action", Label: "Admin actions", Hint: "admin.action: role changes, deletes, exports.", Optional: true, types: []string{"admin.action"}},
	{Key: "rate_limited", Label: "Rate limits", Hint: "rate.limited: the app's own limiters.", Optional: true, types: []string{"rate.limited"}},
	{Key: "two_factor", Label: "Two-factor", Hint: "auth.2fa.*: wrong codes, lockouts.", Optional: true, types: []string{"auth.2fa."}},
	{Key: "account_changes", Label: "Account changes", Hint: "auth.password.changed, auth.email.changed, auth.passkey.added: account takeover.", Optional: true,
		types: []string{"auth.password.changed", "auth.email.changed", "auth.passkey.added"}},
	{Key: "not_found", Label: "Unknown routes", Hint: "access.not_found from the not-found handler: probing and scanner detection.", types: []string{"access.not_found"}},
	{Key: "unknown_user", Label: "Unknown accounts", Hint: "reason \"unknown_user\" on auth events for emails without an account: account enumeration. The link lists all auth events.", Optional: true,
		types: []string{"auth."}, reason: "unknown_user"},
	{Key: "token_reused", Label: "Token reuse", Hint: "auth.token.reused when a rotated refresh or session token comes back: stolen sessions.", Optional: true,
		types: []string{"auth.token.reused"}},
}

// ruleNeeds: the coverage checks whose events each detection rule counts, shown next to the rule on
// the Policy page so a rule that never fires points at the event the app does not report yet. Rules
// without an entry count what the SDK sees in the app (hammering, harvest's recordAccess) or events
// without a coverage check (data.export, webhook.signature_invalid).
var ruleNeeds = map[string][]string{
	"brute_force_ip":          {"login_failed"},
	"brute_force_account":     {"login_failed"},
	"credential_stuffing":     {"login_failed"},
	"distributed_attack":      {"login_failed"},
	"multi_app":               {"login_failed"},
	"authz_probe":             {"access_denied"},
	"probing":                 {"access_denied", "not_found"},
	"adaptive_probing":        {"access_denied", "not_found"},
	"scanner":                 {"not_found"},
	"enumeration":             {"unknown_user"},
	"signup_flood":            {"signup"},
	"reset_flood":             {"password_reset"},
	"impossible_travel":       {"login_succeeded"},
	"new_country":             {"login_succeeded"},
	"account_takeover":        {"login_succeeded", "account_changes"},
	"compromise_after_attack": {"login_failed", "login_succeeded"},
	"api_hammering":           {"rate_limited"},
	"token_reuse":             {"token_reused"},
	"bot_traffic":             {"events"},
	"sdk_detection":           {"events"},
	"admin_burst":             {"admin_action"},
	"sensitive_admin_action":  {"admin_action"},
}

func (c coverageCheck) matches(typ, reason string) bool {
	if c.reason != "" && c.reason != reason {
		return false
	}
	for _, t := range c.types {
		if t == typ || strings.HasSuffix(t, ".") && strings.HasPrefix(typ, t) || t == "" {
			return true
		}
	}
	return false
}

type coverageItem struct {
	Key      string     `json:"key"`
	Label    string     `json:"label"`
	Hint     string     `json:"hint"`
	Optional bool       `json:"optional"`
	Type     string     `json:"type"` // the events list's type filter for these events ("" = all)
	LastSeen *time.Time `json:"lastSeen"`
	Count    int        `json:"count"`
}

type projectCoverage struct {
	Project string         `json:"project"`
	Checks  []coverageItem `json:"checks"`
	SDK     *sdkStatus     `json:"sdk"` // null: no SDK version seen in 30 days (or an HTTP integration without the SDK)
	// TestToken: the value of X-Pulseward-Test for the "Blocking works" check (selftest.go).
	TestToken string `json:"testToken"`
}

func (m *Module) coverage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	since := time.Now().UTC().Add(-coverageWindow)
	byID := map[string]*projectCoverage{}
	out := struct {
		Since    time.Time          `json:"since"`
		Projects []*projectCoverage `json:"projects"`
	}{Since: since, Projects: []*projectCoverage{}}
	ids := kernel.ProjectIDs(ctx)
	for _, p := range kernel.ProjectsFrom(ctx) {
		if !slices.Contains(ids, p.ID) {
			continue
		}
		pc := &projectCoverage{Project: p.Slug, TestToken: m.testToken(p.ID)}
		for _, c := range coverageChecks {
			f := strings.Join(c.types, ",") // the events list takes several exact types, or one prefix
			if strings.HasSuffix(f, ".") {
				f += "*"
			}
			pc.Checks = append(pc.Checks, coverageItem{Key: c.Key, Label: c.Label, Hint: c.Hint, Optional: c.Optional, Type: f})
		}
		byID[p.ID] = pc
		out.Projects = append(out.Projects, pc)
	}
	var reasons []string
	for _, c := range coverageChecks {
		if c.reason != "" {
			reasons = append(reasons, c.reason)
		}
	}
	// ponytail: one GROUP BY over 7 days of events; bounded by the distinct types per project
	// times the checks' reasons (other reasons collapse into "").
	rows, _ := m.deps.Pool.Query(ctx, `SELECT project_id::text, type,
		CASE WHEN attributes->>'reason' = ANY($3) THEN attributes->>'reason' ELSE '' END, max(timestamp), count(*)
		FROM security.events WHERE project_id = ANY($1) AND timestamp >= $2 GROUP BY 1, 2, 3`, ids, since, reasons)
	var pid, typ, reason string
	var last time.Time
	var n int
	_, err := pgx.ForEachRow(rows, []any{&pid, &typ, &reason, &last, &n}, func() error {
		pc := byID[pid]
		if pc == nil {
			return nil
		}
		for i, c := range coverageChecks {
			if !c.matches(typ, reason) {
				continue
			}
			it := &pc.Checks[i]
			it.Count += n
			if it.LastSeen == nil || last.After(*it.LastSeen) {
				l := last
				it.LastSeen = &l
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("coverage: %w", err)
	}
	sdks, err := m.sdkStatuses(ctx, ids)
	if err != nil {
		return fmt.Errorf("coverage sdk: %w", err)
	}
	fetches, err := m.policyFetches(ctx, ids)
	if err != nil {
		return fmt.Errorf("coverage policy fetches: %w", err)
	}
	for id, pc := range byID {
		pc.SDK = sdks[id]
		f := fetches[id]
		for i := range pc.Checks {
			it := &pc.Checks[i]
			if at := map[string]*time.Time{"policy": f.fetched, "guarded": f.guarded}[it.Key]; at != nil && at.After(since) {
				it.LastSeen = at
			}
		}
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}
