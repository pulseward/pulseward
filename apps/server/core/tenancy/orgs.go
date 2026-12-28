// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type orgJSON struct {
	ID               string      `json:"id"`
	Slug             string      `json:"slug"`
	Name             string      `json:"name"`
	Role             kernel.Role `json:"role"`
	RequireTwoFactor bool        `json:"requireTwoFactor"`
	// AllowedSignIn: sign-in methods members' sessions must use ("password", "passkey", provider IDs); empty = any.
	AllowedSignIn []string `json:"allowedSignIn"`
	// AllowedEmailDomains: domains invitations may go to; empty = any.
	AllowedEmailDomains []string `json:"allowedEmailDomains"`
	// DisabledModules: product module IDs hidden in the dashboard for the whole org (not blocked).
	DisabledModules []string `json:"disabledModules"`
}

const orgColumns = `o.id::text, o.slug, o.name, ms.role, o.require_two_factor, o.allowed_sign_in, o.allowed_email_domains, o.disabled_modules`

type projectJSON struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	// DisabledModules: product module IDs hidden while this project is selected (omitted in grants).
	DisabledModules []string `json:"disabledModules,omitempty"`
}

type environmentJSON struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

var (
	methodRe = regexp.MustCompile(`^[a-z0-9]{1,40}$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// normList lowercases, trims, sorts and dedupes *list in place and returns a validation message, or "".
func normList(list *[]string, re *regexp.Regexp, maxLen int) string {
	out := make([]string, 0, len(*list))
	for _, s := range *list {
		s = strings.ToLower(strings.TrimSpace(s))
		if !re.MatchString(s) {
			return fmt.Sprintf("%q is not valid", s)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxLen {
		return fmt.Sprintf("must have at most %d entries", maxLen)
	}
	*list = out
	return ""
}

// emailDomainAllowed: allowed is empty or holds the email's domain.
func emailDomainAllowed(allowed []string, email string) bool {
	_, domain, _ := strings.Cut(strings.ToLower(email), "@")
	return len(allowed) == 0 || slices.Contains(allowed, domain)
}

// defaultEnvironments are created with every project.
var defaultEnvironments = []struct{ slug, name string }{
	{"production", "Production"}, {"staging", "Staging"}, {"development", "Development"},
}

func (m *Module) listOrgs(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `
		SELECT `+orgColumns+`
		FROM tenancy.memberships ms JOIN tenancy.organizations o ON o.id = ms.org_id
		WHERE ms.user_id = $1 AND ($2 = '' OR o.id::text = $2) ORDER BY lower(o.name), o.slug`, principal(r).UserID, principal(r).TokenOrg)
	orgs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orgJSON])
	if err != nil {
		return fmt.Errorf("list orgs: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"orgs": orgs})
	return nil
}

func (m *Module) loadOrg(ctx context.Context, orgID, userID string) (orgJSON, error) {
	var o orgJSON
	err := m.deps.Pool.QueryRow(ctx, `
		SELECT `+orgColumns+`
		FROM tenancy.organizations o JOIN tenancy.memberships ms ON ms.org_id = o.id AND ms.user_id = $2
		WHERE o.id = $1`, orgID, userID).Scan(&o.ID, &o.Slug, &o.Name, &o.Role, &o.RequireTwoFactor, &o.AllowedSignIn, &o.AllowedEmailDomains, &o.DisabledModules)
	return o, notFound(err)
}

func (m *Module) createOrg(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name, Slug string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	fields := map[string]string{}
	if e := nameError(in.Name); e != "" {
		fields["name"] = e
	}
	if e := slugError(in.Slug, func(s string) bool { return reservedOrgSlugs[s] }); e != "" {
		fields["slug"] = e
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	ctx := r.Context()
	uid := principal(r).UserID
	o := orgJSON{Slug: in.Slug, Name: in.Name, Role: kernel.RoleOwner, AllowedSignIn: []string{}, AllowedEmailDomains: []string{}, DisabledModules: []string{}}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO tenancy.organizations (slug, name) VALUES ($1, $2) RETURNING id::text`,
			in.Slug, in.Name).Scan(&o.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, 'owner')`, o.ID, uid)
		return err
	})
	if isUnique(err) {
		return kernel.Invalid(map[string]string{"slug": "is already taken"})
	}
	if err != nil {
		return fmt.Errorf("create org: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.org.created", OrgID: o.ID, TargetType: "org", TargetID: o.ID,
		Meta: map[string]any{"slug": o.Slug, "name": o.Name}})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"org": o})
	return nil
}

func (m *Module) getOrg(w http.ResponseWriter, r *http.Request) error {
	o, err := m.loadOrg(r.Context(), kernel.OrgFrom(r.Context()).ID, principal(r).UserID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, o)
	return nil
}

func (m *Module) updateOrg(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name                *string
		RequireTwoFactor    *bool
		AllowedSignIn       *[]string
		AllowedEmailDomains *[]string
		DisabledModules     *[]string
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	trim(in.Name)
	fields := map[string]string{}
	if in.Name != nil {
		if e := nameError(*in.Name); e != "" {
			fields["name"] = e
		}
	}
	// Requiring 2FA without having it would lock the caller out of the org they just changed.
	if in.RequireTwoFactor != nil && *in.RequireTwoFactor && !principal(r).TwoFactor {
		fields["requireTwoFactor"] = "Enable two-factor authentication on your account first."
	}
	if in.AllowedSignIn != nil {
		if e := normList(in.AllowedSignIn, methodRe, 20); e != "" {
			fields["allowedSignIn"] = e
		} else if len(*in.AllowedSignIn) > 0 && !slices.Contains(*in.AllowedSignIn, signInMethod(principal(r).Method)) {
			// Same reason as for 2FA: the caller would lock themselves out.
			fields["allowedSignIn"] = "Your current sign-in method must stay allowed. Sign in with one of the selected methods first."
		}
	}
	if in.AllowedEmailDomains != nil {
		if e := normList(in.AllowedEmailDomains, domainRe, 50); e != "" {
			fields["allowedEmailDomains"] = e
		}
	}
	if in.DisabledModules != nil {
		if e := m.moduleListError(in.DisabledModules); e != "" {
			fields["disabledModules"] = e
		}
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	// The security policy is owners' by default: an admin must not weaken it, or lock owners out.
	if in.RequireTwoFactor != nil || in.AllowedSignIn != nil || in.AllowedEmailDomains != nil {
		ok, err := m.Can(ctx, principal(r), "tenancy.org.security", org, nil)
		if err != nil {
			return err
		}
		if !ok {
			return forbidden("Only owners can change the security policy.")
		}
	}
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE tenancy.organizations
		SET name = coalesce($2, name), require_two_factor = coalesce($3, require_two_factor),
			allowed_sign_in = coalesce($4, allowed_sign_in), allowed_email_domains = coalesce($5, allowed_email_domains),
			disabled_modules = coalesce($6, disabled_modules), updated_at = now()
		WHERE id = $1`, org.ID, in.Name, in.RequireTwoFactor, in.AllowedSignIn, in.AllowedEmailDomains, in.DisabledModules); err != nil {
		return fmt.Errorf("update org: %w", err)
	}
	meta := map[string]any{}
	if in.Name != nil {
		meta["name"] = *in.Name
	}
	if in.RequireTwoFactor != nil {
		meta["requireTwoFactor"] = *in.RequireTwoFactor
	}
	if in.AllowedSignIn != nil {
		meta["allowedSignIn"] = *in.AllowedSignIn
	}
	if in.AllowedEmailDomains != nil {
		meta["allowedEmailDomains"] = *in.AllowedEmailDomains
	}
	if in.DisabledModules != nil {
		meta["disabledModules"] = *in.DisabledModules
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.org.updated", OrgID: org.ID, TargetType: "org", TargetID: org.ID, Meta: meta})
	return m.getOrg(w, r)
}

// deleteOrg needs {"confirm": "<org slug>"}: deleting everything should never be one stray click
// or a replayed request away.
func (m *Module) deleteOrg(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	var in struct{ Confirm string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Confirm != org.Slug {
		return kernel.Invalid(map[string]string{"confirm": "must be the organization's slug"})
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM tenancy.organizations WHERE id = $1`, org.ID); err != nil {
		return fmt.Errorf("delete org: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.org.deleted", OrgID: org.ID, TargetType: "org", TargetID: org.ID,
		Meta: map[string]any{"slug": org.Slug, "name": org.Name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// --- projects ---

func (m *Module) listProjects(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, slug, name, disabled_modules FROM tenancy.projects
		WHERE org_id = $1 ORDER BY lower(name), slug`, kernel.OrgFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[projectJSON])
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"projects": list})
	return nil
}

type nameSlug struct {
	Name, Slug *string
	// DisabledModules is only read by the project update.
	DisabledModules *[]string
}

// validate checks the fields present; create requires both.
func (in *nameSlug) validate(create bool, reserved func(string) bool) error {
	trim(in.Name)
	if create {
		if in.Name == nil {
			in.Name = new(string)
		}
		if in.Slug == nil {
			in.Slug = new(string)
		}
	}
	fields := map[string]string{}
	if in.Name != nil {
		if e := nameError(*in.Name); e != "" {
			fields["name"] = e
		}
	}
	if in.Slug != nil {
		if e := slugError(*in.Slug, reserved); e != "" {
			fields["slug"] = e
		}
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	return nil
}

func (in nameSlug) meta() map[string]any {
	meta := map[string]any{}
	if in.Name != nil {
		meta["name"] = *in.Name
	}
	if in.Slug != nil {
		meta["slug"] = *in.Slug
	}
	if in.DisabledModules != nil {
		meta["disabledModules"] = *in.DisabledModules
	}
	return meta
}

func (m *Module) createProject(w http.ResponseWriter, r *http.Request) error {
	var in nameSlug
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := in.validate(true, m.reservedProject); err != nil {
		return err
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	p := projectJSON{Slug: *in.Slug, Name: *in.Name}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO tenancy.projects (org_id, slug, name) VALUES ($1, $2, $3) RETURNING id::text`,
			org.ID, p.Slug, p.Name).Scan(&p.ID); err != nil {
			return err
		}
		for i, e := range defaultEnvironments {
			if _, err := tx.Exec(ctx, `INSERT INTO tenancy.environments (project_id, slug, name, position) VALUES ($1, $2, $3, $4)`,
				p.ID, e.slug, e.name, i); err != nil {
				return err
			}
		}
		return nil
	})
	if isUnique(err) {
		return kernel.Invalid(map[string]string{"slug": "is already taken"})
	}
	if err != nil {
		return fmt.Errorf("create project: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.project.created", OrgID: org.ID, ProjectID: p.ID,
		TargetType: "project", TargetID: p.ID, Meta: in.meta()})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"project": p})
	return nil
}

func (m *Module) updateProject(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	proj, err := m.Project(ctx, org, r.PathValue("project"))
	if err != nil {
		return notFound(err)
	}
	var in nameSlug
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := in.validate(false, m.reservedProject); err != nil {
		return err
	}
	if in.DisabledModules != nil {
		if e := m.moduleListError(in.DisabledModules); e != "" {
			return kernel.Invalid(map[string]string{"disabledModules": e})
		}
	}
	p := projectJSON{ID: proj.ID}
	err = m.deps.Pool.QueryRow(ctx, `UPDATE tenancy.projects SET name = coalesce($3, name), slug = coalesce($4, slug),
			disabled_modules = coalesce($5, disabled_modules), updated_at = now()
		WHERE id = $1 AND org_id = $2 RETURNING slug, name, disabled_modules`, proj.ID, org.ID, in.Name, in.Slug, in.DisabledModules).
		Scan(&p.Slug, &p.Name, &p.DisabledModules)
	if isUnique(err) {
		return kernel.Invalid(map[string]string{"slug": "is already taken"})
	}
	if err != nil {
		return fmt.Errorf("update project: %w", notFound(err))
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.project.updated", OrgID: org.ID, ProjectID: p.ID,
		TargetType: "project", TargetID: p.ID, Meta: in.meta()})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"project": p})
	return nil
}

func (m *Module) deleteProject(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	proj, err := m.Project(ctx, org, r.PathValue("project"))
	if err != nil {
		return notFound(err)
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM tenancy.projects WHERE id = $1 AND org_id = $2`, proj.ID, org.ID); err != nil {
		return fmt.Errorf("delete project: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.project.deleted", OrgID: org.ID, ProjectID: proj.ID,
		TargetType: "project", TargetID: proj.ID, Meta: map[string]any{"slug": proj.Slug, "name": proj.Name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// --- environments (project routes: ProjectFrom is set and belongs to OrgFrom) ---

// orgEnvironments (OrgWide) lists the environments of the projects in scope, merged by slug (the
// name and ID of the first by position): the environment filter of org-wide product views.
func (m *Module) orgEnvironments(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT (array_agg(id::text ORDER BY position, created_at))[1], slug,
			(array_agg(name ORDER BY position, created_at))[1]
		FROM tenancy.environments WHERE project_id = ANY($1) GROUP BY slug ORDER BY min(position), slug`, kernel.ProjectIDs(r.Context()))
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[environmentJSON])
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"environments": list})
	return nil
}

func (m *Module) listEnvironments(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, slug, name FROM tenancy.environments
		WHERE project_id = $1 ORDER BY position, created_at`, kernel.ProjectFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[environmentJSON])
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"environments": list})
	return nil
}

func (m *Module) createEnvironment(w http.ResponseWriter, r *http.Request) error {
	var in nameSlug
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := in.validate(true, nil); err != nil {
		return err
	}
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	e := environmentJSON{Slug: *in.Slug, Name: *in.Name}
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO tenancy.environments (project_id, slug, name, position)
		SELECT $1, $2, $3, coalesce(max(position) + 1, 0) FROM tenancy.environments WHERE project_id = $1
		RETURNING id::text`, proj.ID, e.Slug, e.Name).Scan(&e.ID)
	if isUnique(err) {
		return kernel.Invalid(map[string]string{"slug": "is already taken"})
	}
	if err != nil {
		return fmt.Errorf("create environment: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.environment.created", OrgID: proj.OrgID, ProjectID: proj.ID,
		TargetType: "environment", TargetID: e.ID, Meta: in.meta()})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"environment": e})
	return nil
}

func (m *Module) updateEnvironment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	id := r.PathValue("env")
	if !isUUID(id) {
		return errNotFound
	}
	var in nameSlug
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := in.validate(false, nil); err != nil {
		return err
	}
	e := environmentJSON{ID: id}
	err := m.deps.Pool.QueryRow(ctx, `UPDATE tenancy.environments SET name = coalesce($3, name), slug = coalesce($4, slug)
		WHERE id = $1 AND project_id = $2 RETURNING slug, name`, id, proj.ID, in.Name, in.Slug).Scan(&e.Slug, &e.Name)
	if isUnique(err) {
		return kernel.Invalid(map[string]string{"slug": "is already taken"})
	}
	if err != nil {
		return notFound(err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.environment.updated", OrgID: proj.OrgID, ProjectID: proj.ID,
		TargetType: "environment", TargetID: id, Meta: in.meta()})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"environment": e})
	return nil
}

func (m *Module) deleteEnvironment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	id := r.PathValue("env")
	if !isUUID(id) {
		return errNotFound
	}
	var slug string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM tenancy.environments WHERE id = $1 AND project_id = $2 RETURNING slug`,
		id, proj.ID).Scan(&slug)
	if err != nil {
		return notFound(err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.environment.deleted", OrgID: proj.OrgID, ProjectID: proj.ID,
		TargetType: "environment", TargetID: id, Meta: map[string]any{"slug": slug}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
