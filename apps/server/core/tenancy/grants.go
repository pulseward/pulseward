// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type grantJSON struct {
	ID         string       `json:"id"`
	UserID     string       `json:"userId"`
	Permission string       `json:"permission"`
	Project    *projectJSON `json:"project"` // null = org-wide
	GrantedBy  *string      `json:"grantedBy"`
	CreatedAt  time.Time    `json:"createdAt"`
}

const (
	grantColumns = `SELECT g.id::text, g.user_id::text, g.permission, p.id::text, p.slug, p.name, g.granted_by::text, g.created_at `
	grantSelect  = grantColumns + `FROM tenancy.grants g LEFT JOIN tenancy.projects p ON p.id = g.project_id `
)

func scanGrant(row pgx.CollectableRow) (grantJSON, error) {
	var g grantJSON
	var pid, pslug, pname *string
	err := row.Scan(&g.ID, &g.UserID, &g.Permission, &pid, &pslug, &pname, &g.GrantedBy, &g.CreatedAt)
	if pid != nil {
		g.Project = &projectJSON{ID: *pid, Slug: *pslug, Name: *pname}
	}
	return g, err
}

// listGrants lists the org's grants, optionally of one member (?user=<id>).
func (m *Module) listGrants(w http.ResponseWriter, r *http.Request) error {
	var user *string
	if u := r.URL.Query().Get("user"); u != "" {
		if !isUUID(u) {
			return kernel.Invalid(map[string]string{"user": "must be a user ID"})
		}
		user = &u
	}
	rows, _ := m.deps.Pool.Query(r.Context(), grantSelect+`WHERE g.org_id = $1 AND ($2::uuid IS NULL OR g.user_id = $2::uuid)
		ORDER BY g.created_at`, kernel.OrgFrom(r.Context()).ID, user)
	list, err := pgx.CollectRows(rows, scanGrant)
	if err != nil {
		return fmt.Errorf("list grants: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"grants": list})
	return nil
}

// expand returns perm and everything it requires, transitively, perm first.
func (m *Module) expand(perm string) []string {
	out := []string{perm}
	for i := 0; i < len(out); i++ {
		p, _ := m.perms.Get(out[i])
		for _, req := range p.Requires {
			if !slices.Contains(out, req) {
				out = append(out, req)
			}
		}
	}
	return out
}

func (m *Module) addGrant(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		UserID     string
		Permission string
		Project    string // project slug; empty = org-wide
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	if _, ok := m.perms.Get(in.Permission); !ok {
		return kernel.Invalid(map[string]string{"permission": "is unknown"})
	}
	var proj *kernel.Project
	if in.Project != "" {
		p, err := m.Project(ctx, org, in.Project)
		if err != nil {
			return kernel.Invalid(map[string]string{"project": "does not exist"})
		}
		proj = &p
	}
	perms := m.expand(in.Permission)
	if proj != nil {
		for _, key := range perms {
			if p, _ := m.perms.Get(key); p.Scope != kernel.ScopeProject {
				return kernel.Invalid(map[string]string{"project": fmt.Sprintf("%s can only be granted organization-wide", key)})
			}
		}
	}
	var member bool
	if isUUID(in.UserID) {
		if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2)`,
			org.ID, in.UserID).Scan(&member); err != nil {
			return fmt.Errorf("grant: %w", err)
		}
	}
	if !member {
		return kernel.Invalid(map[string]string{"userId": "is not a member"})
	}
	// Escalation: a granter may only pass on what they hold themselves, in the same scope.
	granter := principal(r)
	// Self-grants would outlive a later demotion and keep the old role's power.
	if in.UserID == granter.UserID {
		return forbidden("You cannot grant permissions to yourself.")
	}
	for _, key := range perms {
		ok, err := m.Can(ctx, granter, key, org, proj)
		if err != nil {
			return err
		}
		if !ok {
			return forbidden("You can only grant permissions you hold yourself.")
		}
	}
	var projectID *string
	if proj != nil {
		projectID = &proj.ID
	}
	added := []grantJSON{}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		for _, key := range perms {
			rows, _ := tx.Query(ctx, `WITH g AS (
				INSERT INTO tenancy.grants (org_id, user_id, permission, project_id, granted_by)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING RETURNING *)
				`+grantColumns+`FROM g LEFT JOIN tenancy.projects p ON p.id = g.project_id`, org.ID, in.UserID, key, projectID, granter.UserID)
			list, err := pgx.CollectRows(rows, scanGrant)
			if err != nil {
				return err
			}
			added = append(added, list...)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	for _, g := range added {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.grant.added", OrgID: org.ID, ProjectID: deref(projectID),
			TargetType: "user", TargetID: g.UserID, Meta: map[string]any{"permission": g.Permission, "project": projectSlug(proj)}})
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"grants": added})
	return nil
}

func (m *Module) removeGrant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	id := r.PathValue("id")
	if !isUUID(id) {
		return errNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, grantSelect+`WHERE g.id = $1 AND g.org_id = $2`, id, org.ID)
	g, err := pgx.CollectExactlyOneRow(rows, scanGrant)
	if err != nil {
		return notFound(err)
	}
	var proj *kernel.Project
	if g.Project != nil {
		proj = &kernel.Project{ID: g.Project.ID, OrgID: org.ID, Slug: g.Project.Slug, Name: g.Project.Name}
	}
	ok, err := m.Can(ctx, principal(r), g.Permission, org, proj)
	if err != nil {
		return err
	}
	if !ok {
		return forbidden("You can only remove permissions you hold yourself.")
	}
	var projectID string
	if proj != nil {
		projectID = proj.ID
	}
	var dropped []droppedGrant // what the user passed on by it
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM tenancy.grants WHERE id = $1 AND org_id = $2`, id, org.ID); err != nil {
			return err
		}
		var err error
		dropped, err = m.dropOrphanGrants(ctx, tx, org.ID, []droppedGrant{{g.UserID, g.Permission, projectID}})
		return err
	})
	if err != nil {
		return fmt.Errorf("remove grant: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.grant.removed", OrgID: org.ID, ProjectID: projectID,
		TargetType: "user", TargetID: g.UserID, Meta: map[string]any{"permission": g.Permission, "project": projectSlug(proj)}})
	m.auditDroppedGrants(ctx, org.ID, dropped, "granter_lost_permission")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func projectSlug(p *kernel.Project) any {
	if p == nil {
		return nil
	}
	return p.Slug
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
