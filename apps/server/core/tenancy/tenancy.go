// SPDX-License-Identifier: AGPL-3.0-only

// Package tenancy is the core tenancy and access module: organizations, projects, environments,
// memberships with predefined roles, individual permission grants, invitations and project API keys.
// It implements kernel.Tenancy (including THE permission check, Can) and kernel.KeyAuthenticator.
package tenancy

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Module struct {
	deps    kernel.Deps
	perms   *kernel.Registry
	users   kernel.Directory
	modules []kernel.Module
	invites *ratelimit.Window // invitation emails per org and per user (spam relay)
}

// SetDirectory wires the user directory (auth); called once at startup. When it also implements
// emailVerifier (auth does), accepting invitations needs a verified address while email is on.
func (m *Module) SetDirectory(d kernel.Directory) { m.users = d }

// emailVerifier: whether a user proved access to their account's address (auth).
type emailVerifier interface {
	EmailVerified(ctx context.Context, userID string) (bool, error)
}

// SetModules hands over the added modules, for the module labels of the permission catalog and
// the reserved project slugs (product module IDs are dashboard URL segments: /:org/<module>).
func (m *Module) SetModules(mods []kernel.Module) { m.modules = mods }

// reservedProject reports whether slug may not name a project: it would collide with a dashboard
// route under /:org (settings, a product module).
func (m *Module) reservedProject(slug string) bool {
	if reservedProjectSlugs[slug] {
		return true
	}
	for _, mod := range m.modules {
		if i := mod.Info(); !i.Core && i.ID == slug {
			return true
		}
	}
	return false
}

// moduleListError sorts and dedupes a list of product module IDs in place and returns a
// validation message, or "" when every entry names a registered product module.
func (m *Module) moduleListError(list *[]string) string {
	slices.Sort(*list)
	*list = slices.Compact(*list)
	for _, id := range *list {
		if !slices.ContainsFunc(m.modules, func(mod kernel.Module) bool { i := mod.Info(); return !i.Core && i.ID == id }) {
			return fmt.Sprintf("%q is not a product", id)
		}
	}
	return ""
}

// reportReservedProjects logs existing projects whose slug is reserved (created before the
// reservation). They keep working at /:org/:project/settings, but /:org/<slug> opens the product.
// ponytail: a log line, no migration; rename them in the project settings.
func (m *Module) reportReservedProjects(ctx context.Context) {
	if m.deps.Pool == nil {
		return
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT o.slug, p.slug FROM tenancy.projects p JOIN tenancy.organizations o ON o.id = p.org_id`)
	var org, slug string
	_, err := pgx.ForEachRow(rows, []any{&org, &slug}, func() error {
		if m.reservedProject(slug) {
			m.deps.Log.Warn("project slug collides with a dashboard route, rename it", "org", org, "project", slug)
		}
		return nil
	})
	if err != nil {
		m.deps.Log.Error("tenancy: check reserved project slugs", "err", err)
	}
}

func New(deps kernel.Deps, perms *kernel.Registry) *Module {
	return &Module{deps: deps, perms: perms, invites: ratelimit.NewWindow()}
}

func (m *Module) Info() kernel.Info {
	return kernel.Info{ID: "tenancy", Label: "Organizations", Core: true}
}

func (m *Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}

func (m *Module) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "tenancy.org.view", Label: "View the organization and its projects", Scope: kernel.ScopeOrg, MinRole: kernel.RoleViewer},
		{Key: "tenancy.project.view", Label: "View the project and its environments", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "tenancy.org.manage", Label: "Edit organization settings", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Requires: []string{"tenancy.org.view"}},
		{Key: "tenancy.org.security", Label: "Change the security policy (2FA, sign-in methods, email domains)", Scope: kernel.ScopeOrg,
			Sensitive: "Can lock members out or weaken how they must sign in", Requires: []string{"tenancy.org.manage"}},
		{Key: "tenancy.org.delete", Label: "Delete the organization", Scope: kernel.ScopeOrg,
			Sensitive: "Deletes every project and all of its data", Requires: []string{"tenancy.org.view"}},
		{Key: "tenancy.members.view", Label: "View members", Scope: kernel.ScopeOrg, MinRole: kernel.RoleMember},
		{Key: "tenancy.members.manage", Label: "Invite and remove members, change roles and permissions", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Sensitive: "Can pass on every permission the holder has", Requires: []string{"tenancy.members.view"}},
		{Key: "tenancy.projects.manage", Label: "Create and rename projects", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Requires: []string{"tenancy.org.view"}},
		{Key: "tenancy.projects.delete", Label: "Delete projects", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin,
			Sensitive: "Deleting a project deletes all of its data", Requires: []string{"tenancy.org.view"}},
		{Key: "tenancy.environments.manage", Label: "Create, rename and delete environments", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Requires: []string{"tenancy.project.view"}},
		{Key: "tenancy.keys.manage", Label: "Create and revoke API keys", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin,
			Sensitive: "API keys can send data into the project", Requires: []string{"tenancy.project.view"}},
	}
}

func (m *Module) Register(r *kernel.Router) error {
	r.UserOrToken("GET", "/orgs", m.listOrgs)
	r.User("POST", "/orgs", m.createOrg)
	r.Public("GET", "/invitations/{token}", m.getInvitation)
	r.User("POST", "/invitations/{token}/accept", m.acceptInvitation)

	r.Org("GET", "", "tenancy.org.view", m.getOrg)
	r.Org("PATCH", "", "tenancy.org.manage", m.updateOrg)
	r.Org("DELETE", "", "tenancy.org.delete", m.deleteOrg)
	r.Org("GET", "/access", "tenancy.org.view", m.access)
	r.Org("GET", "/permissions", "tenancy.org.view", m.catalog)
	// A session route, not Org: the org's session policy must not keep a member from leaving.
	r.User("DELETE", "/orgs/{org}/membership", m.leave)

	r.Org("GET", "/projects", "tenancy.org.view", m.listProjects)
	r.Org("POST", "/projects", "tenancy.projects.manage", m.createProject)
	r.Org("PATCH", "/projects/{project}", "tenancy.projects.manage", m.updateProject)
	r.Org("DELETE", "/projects/{project}", "tenancy.projects.delete", m.deleteProject)

	r.Org("GET", "/members", "tenancy.members.view", m.listMembers)
	r.Org("PATCH", "/members/{user}", "tenancy.members.manage", m.changeRole)
	r.Org("DELETE", "/members/{user}", "tenancy.members.manage", m.removeMember)
	r.Org("GET", "/invitations", "tenancy.members.manage", m.listInvitations)
	r.Org("POST", "/invitations", "tenancy.members.manage", m.createInvitation)
	r.Org("DELETE", "/invitations/{id}", "tenancy.members.manage", m.revokeInvitation)
	r.Org("POST", "/invitations/{id}/resend", "tenancy.members.manage", m.resendInvitation)
	r.Org("GET", "/grants", "tenancy.members.view", m.listGrants)
	r.Org("POST", "/grants", "tenancy.members.manage", m.addGrant)
	r.Org("DELETE", "/grants/{id}", "tenancy.members.manage", m.removeGrant)

	r.OrgWide("GET", "/environments", "tenancy.project.view", m.orgEnvironments)
	r.Project("GET", "/environments", "tenancy.project.view", m.listEnvironments)
	r.Project("POST", "/environments", "tenancy.environments.manage", m.createEnvironment)
	r.Project("PATCH", "/environments/{env}", "tenancy.environments.manage", m.updateEnvironment)
	r.Project("DELETE", "/environments/{env}", "tenancy.environments.manage", m.deleteEnvironment)
	r.Project("GET", "/keys", "tenancy.keys.manage", m.listKeys)
	r.Project("POST", "/keys", "tenancy.keys.manage", m.createKey)
	r.Project("DELETE", "/keys/{key}", "tenancy.keys.manage", m.revokeKey)
	m.reportReservedProjects(context.Background())
	return nil
}

func (m *Module) Org(ctx context.Context, slug string) (kernel.Org, error) {
	var o kernel.Org
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, slug, name FROM tenancy.organizations WHERE slug = $1`, slug).
		Scan(&o.ID, &o.Slug, &o.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, kernel.ErrNotFound
	}
	return o, err
}

func (m *Module) Project(ctx context.Context, org kernel.Org, slug string) (kernel.Project, error) {
	p := kernel.Project{OrgID: org.ID}
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, slug, name FROM tenancy.projects WHERE org_id = $1 AND slug = $2`, org.ID, slug).
		Scan(&p.ID, &p.Slug, &p.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, kernel.ErrNotFound
	}
	return p, err
}

// Can is THE permission check. One query per call, nothing cached across requests.
func (m *Module) Can(ctx context.Context, p kernel.Principal, perm string, org kernel.Org, project *kernel.Project) (bool, error) {
	return m.can(ctx, m.deps.Pool, p, perm, org, project, true)
}

// UserCan is Can for a user who is not making the request (assignees, comment authors, recipients of
// notifications): roles and grants only, without the org's session policies, which apply when the
// user opens what they were sent.
func (m *Module) UserCan(ctx context.Context, userID, perm string, org kernel.Org, project *kernel.Project) (bool, error) {
	return m.can(ctx, m.deps.Pool, kernel.Principal{Kind: kernel.PrincipalUser, UserID: userID}, perm, org, project, false)
}

// checkPolicy enforces the org's session requirements (2FA, allowed sign-in methods).
func checkPolicy(p kernel.Principal, requireTwoFactor bool, allowedSignIn []string) error {
	if requireTwoFactor && !p.TwoFactor {
		return kernel.ErrTwoFactorRequired
	}
	if len(allowedSignIn) > 0 && !slices.Contains(allowedSignIn, signInMethod(p.Method)) {
		return kernel.ErrSignInMethod
	}
	return nil
}

// signInMethod maps a session's method ("password", "passkey", "oauth:google") to the org setting's IDs.
func signInMethod(method string) string { return strings.TrimPrefix(method, "oauth:") }

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// can is Can; policy=false skips the org's session requirements, for checks on behalf of someone
// who is not making the request (an inviter at acceptance). q is the pool, or the caller's
// transaction: inside one, a second connection could deadlock the pool.
func (m *Module) can(ctx context.Context, q querier, p kernel.Principal, perm string, org kernel.Org, project *kernel.Project, policy bool) (bool, error) {
	// Keys are ingestion-only; instance admins get no implicit org access. An API token narrows
	// its user's permissions to its scopes and org (never widens them).
	if p.Kind != kernel.PrincipalUser || !isUUID(p.UserID) || !isUUID(org.ID) || !p.TokenAllows(perm, org.ID) {
		return false, nil
	}
	if _, ok := m.perms.Get(perm); !ok {
		return false, nil
	}
	var projectID *string
	if project != nil {
		if project.OrgID != org.ID {
			return false, nil
		}
		projectID = &project.ID
	}
	var (
		requireTwoFactor, granted bool
		role                      kernel.Role
		allowedSignIn             []string
	)
	// A project grant only matches when a project is given ($4 NULL never equals project_id).
	err := q.QueryRow(ctx, `
		SELECT o.require_two_factor, o.allowed_sign_in, ms.role, EXISTS (
			SELECT 1 FROM tenancy.grants g
			WHERE g.org_id = o.id AND g.user_id = ms.user_id AND g.permission = $3
			  AND (g.project_id IS NULL OR g.project_id = $4::uuid))
		FROM tenancy.organizations o
		JOIN tenancy.memberships ms ON ms.org_id = o.id AND ms.user_id = $2
		WHERE o.id = $1`, org.ID, p.UserID, perm, projectID).Scan(&requireTwoFactor, &allowedSignIn, &role, &granted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("permission check: %w", err)
	}
	if policy {
		if err := checkPolicy(p, requireTwoFactor, allowedSignIn); err != nil {
			return false, err
		}
	}
	return m.perms.RoleHas(role, perm) || granted, nil
}

// ProjectsWith implements kernel.Tenancy: the org's projects where p holds the project-scoped
// perm by role, by an org-wide grant, or by a grant for that project.
func (m *Module) ProjectsWith(ctx context.Context, p kernel.Principal, perm string, org kernel.Org) ([]kernel.Project, error) {
	if p.Kind != kernel.PrincipalUser || !isUUID(p.UserID) || !isUUID(org.ID) || !p.TokenAllows(perm, org.ID) {
		return nil, nil
	}
	if _, ok := m.perms.Get(perm); !ok {
		return nil, nil
	}
	var (
		requireTwoFactor bool
		role             kernel.Role
		allowedSignIn    []string
	)
	err := m.deps.Pool.QueryRow(ctx, `SELECT o.require_two_factor, o.allowed_sign_in, ms.role FROM tenancy.organizations o
		JOIN tenancy.memberships ms ON ms.org_id = o.id AND ms.user_id = $2 WHERE o.id = $1`, org.ID, p.UserID).Scan(&requireTwoFactor, &allowedSignIn, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("projects with permission: %w", err)
	}
	if err := checkPolicy(p, requireTwoFactor, allowedSignIn); err != nil {
		return nil, err
	}
	byRole := m.perms.RoleHas(role, perm)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT p.id::text, p.org_id::text, p.slug, p.name FROM tenancy.projects p
		WHERE p.org_id = $1 AND ($2 OR EXISTS (
			SELECT 1 FROM tenancy.grants g WHERE g.org_id = p.org_id AND g.user_id = $3 AND g.permission = $4
			  AND (g.project_id IS NULL OR g.project_id = p.id)))
		ORDER BY p.name, p.slug`, org.ID, byRole, p.UserID, perm)
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (kernel.Project, error) {
		var x kernel.Project
		err := r.Scan(&x.ID, &x.OrgID, &x.Slug, &x.Name)
		return x, err
	})
	if err != nil {
		return nil, fmt.Errorf("projects with permission: %w", err)
	}
	return out, nil
}

func (m *Module) InvitationEmail(ctx context.Context, token string) (string, error) {
	var email string
	err := m.deps.Pool.QueryRow(ctx, `SELECT email FROM tenancy.invitations
		WHERE token_hash = $1 AND accepted_at IS NULL AND expires_at > now()`, hash(token)).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kernel.ErrNotFound
	}
	return email, err
}

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// ProjectByID returns a project and its organization by project ID, for background work that only
// stored IDs (wired into modules from cmd/pulseward, not part of kernel.Tenancy). kernel.ErrNotFound if missing.
func (m *Module) ProjectByID(ctx context.Context, id string) (kernel.Org, kernel.Project, error) {
	var o kernel.Org
	var p kernel.Project
	if !isUUID(id) {
		return o, p, kernel.ErrNotFound
	}
	err := m.deps.Pool.QueryRow(ctx, `SELECT o.id::text, o.slug, o.name, p.id::text, p.slug, p.name FROM tenancy.projects p
		JOIN tenancy.organizations o ON o.id = p.org_id WHERE p.id = $1`, id).Scan(&o.ID, &o.Slug, &o.Name, &p.ID, &p.Slug, &p.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, p, kernel.ErrNotFound
	}
	p.OrgID = o.ID
	return o, p, err
}

// OrgByID returns an organization and all of its projects by org ID, like ProjectByID.
func (m *Module) OrgByID(ctx context.Context, id string) (kernel.Org, []kernel.Project, error) {
	var o kernel.Org
	if !isUUID(id) {
		return o, nil, kernel.ErrNotFound
	}
	err := m.deps.Pool.QueryRow(ctx, `SELECT id::text, slug, name FROM tenancy.organizations WHERE id = $1`, id).Scan(&o.ID, &o.Slug, &o.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, nil, kernel.ErrNotFound
	}
	if err != nil {
		return o, nil, err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, org_id::text, slug, name FROM tenancy.projects WHERE org_id = $1 ORDER BY name, slug`, id)
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (kernel.Project, error) {
		var x kernel.Project
		return x, r.Scan(&x.ID, &x.OrgID, &x.Slug, &x.Name)
	})
	return o, ps, err
}

// Orgs lists every organization of the instance by name, for instance administration (core/usage;
// wired from cmd/pulseward, not part of kernel.Tenancy).
func (m *Module) Orgs(ctx context.Context) ([]kernel.Org, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, slug, name FROM tenancy.organizations ORDER BY name, slug`)
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (kernel.Org, error) {
		var o kernel.Org
		return o, r.Scan(&o.ID, &o.Slug, &o.Name)
	})
}
