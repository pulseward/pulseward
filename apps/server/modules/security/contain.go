// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Containment: the only block an agent's API token needs. The agent reads text attackers wrote, so
// it names no target: the server blocks the finding's own subject, for a limited time, within limits
// the request cannot change.
//
//	POST /api/v1/orgs/{org}/projects/{project}/security/findings/{id}/contain {minutes, reason}
//	     -> 201 {action}   security.actions.contain, API tokens only, audit security.finding.contained
//
// Everything else (allowing, revoking, other targets, org-wide) stays with security.actions.manage.
const (
	containMaxMinutes = 1440
	containPerHour    = 10 // per project, over all tokens
)

func refuseContain(why string) error {
	return kernel.Errorf(http.StatusConflict, "not_containable", "%s Nothing was blocked: recommend what to do in your assessment, a person decides.", why)
}

func (m *Module) containFinding(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org, p := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	pr, _ := kernel.PrincipalFrom(ctx)
	if pr.TokenID == "" {
		return kernel.Errorf(http.StatusForbidden, "token_required", "This route is for API tokens of agents. Block from the finding instead.")
	}
	id := r.PathValue("id")
	var in struct {
		Minutes int    `json:"minutes"`
		Reason  string `json:"reason"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	if in.Minutes < 1 || in.Minutes > containMaxMinutes {
		bad["minutes"] = fmt.Sprintf("must be between 1 and %d", containMaxMinutes)
	}
	if in.Reason = strings.TrimSpace(in.Reason); in.Reason == "" || len(in.Reason) > 500 {
		bad["reason"] = "is required (at most 500 characters)"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	// The raising project only: a user ID names someone else in another app.
	where, arg := `id = $2`, any(id)
	if sp, n, ok := kernel.ResolveShortID(id, shortTag, []kernel.Project{p}); ok && sp.ID == p.ID {
		where, arg = `number = $2`, n
	} else if !uuidRe.MatchString(id) {
		return errFindingNotFound
	}
	var auto *autoBlock
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var rule, severity, status, title, ip string
		var recent bool
		c := &check{ev: &event{}}
		// The finding first, then the policy: the order evaluate locks them in.
		err := tx.QueryRow(ctx, `SELECT id::text, rule, severity, status, title, subject_kind, subject, ip, last_seen > now() - interval '24 hours'
			FROM security.findings WHERE project_id = $1 AND `+where+` FOR UPDATE`, p.ID, arg).
			Scan(&id, &rule, &severity, &status, &title, &c.kind, &c.subject, &ip, &recent)
		if errors.Is(err, pgx.ErrNoRows) {
			return errFindingNotFound
		}
		if err != nil {
			return fmt.Errorf("contain: load finding: %w", err)
		}
		// Locking the policy row also makes the count below exact with parallel requests.
		var on bool
		if err := tx.QueryRow(ctx, `SELECT agent_blocks FROM security.policies WHERE project_id = $1 FOR UPDATE`, p.ID).Scan(&on); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("contain: load policy: %w", err)
		}
		c.rule = platformRuleByName(rule)
		switch {
		case !on:
			return refuseContain("Agents may not block in this project (Security > Policy).")
		case status != "open" && status != "acknowledged":
			return refuseContain("The finding is closed.")
		case severityRank(severity) < severityRank("high"):
			return refuseContain("Only findings of severity high or critical can be contained.")
		case !recent:
			return refuseContain("The finding was last seen more than 24 hours ago.")
		case c.rule == nil || c.rule.neverBlocks():
			return refuseContain("Strangers can cause this rule's events for others, so it never blocks.")
		case c.kind == "ip" && ip == "":
			return refuseContain("The finding has no stored IP.")
		}
		if err := m.containable(ctx, tx, org.ID, p.ID, id, c, ip); err != nil {
			return err
		}
		if auto, err = m.autoBlock(ctx, tx, true, org, p, id, in.Minutes, title, c, ip, false); err != nil {
			return err
		}
		if auto == nil {
			return refuseContain("The subject is already blocked, or a person lifted its block.")
		}
		// Not automatic: the finding stays open for a person.
		if _, err := tx.Exec(ctx, `UPDATE security.actions SET automatic = false, reason = $2, created_by = $3, token_id = $4 WHERE id = $1`,
			auto.id, in.Reason, pr.UserID, pr.TokenID); err != nil {
			return fmt.Errorf("contain: mark action: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.finding.contained", OrgID: org.ID, ProjectID: p.ID, TargetType: "finding",
		TargetID: id, Meta: map[string]any{"action": auto.id, "kind": auto.kind, "minutes": in.Minutes, "token": pr.TokenID}})
	a, err := m.action(ctx, auto.id)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"action": a})
	return nil
}

// containable checks the limits that need more than the finding, and marks an SDK brute force on an
// account in c, so its block lets the account's known IPs through (check.victim).
func (m *Module) containable(ctx context.Context, tx pgx.Tx, orgID, projectID, findingID string, c *check, ip string) error {
	kind, value := blockTarget(c, ip)
	var network *string // the IP target; NULL for an account, whose value Postgres must not cast while planning
	if kind != "account" {
		network = &value
	}
	var blocks int
	var allowed, signedIn, victim bool
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM security.actions WHERE project_id = $1 AND token_id IS NOT NULL AND created_at > now() - interval '1 hour'),
		EXISTS (SELECT 1 FROM security.actions WHERE (project_id = $1 OR org_id = $2) AND type = 'allow' AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > now())
			AND CASE WHEN kind = 'account' THEN $4::inet IS NULL AND value = $5 ELSE value::inet && $4::inet END), -- NULL: no match
		$4::inet IS NOT NULL AND EXISTS (SELECT 1 FROM security.events WHERE org_id = $2 AND project_id = $1 AND ip_hash = $6
			AND type = 'auth.login.succeeded' AND timestamp > now() - interval '30 days'),
		EXISTS (SELECT 1 FROM security.finding_events WHERE finding_id = $3 AND event->>'type' = 'detection.brute_force_account')`,
		projectID, orgID, findingID, network, value, c.subject).Scan(&blocks, &allowed, &signedIn, &victim); err != nil {
		return fmt.Errorf("contain: limits: %w", err)
	}
	switch {
	case blocks >= containPerHour:
		return refuseContain(fmt.Sprintf("Agents already blocked %d times in this project within an hour.", containPerHour))
	case allowed:
		return refuseContain("The subject is on the allowlist.")
	case signedIn:
		return refuseContain("Someone signed in from this IP in the last 30 days, so it may be a shared network.")
	}
	if victim {
		c.ev.Type = "detection.brute_force_account"
	}
	return nil
}
