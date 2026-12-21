// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/core/mail"
	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// --- access and catalog ---

// access returns the caller's effective permission keys org-wide, or in ?project=<slug>. Without
// ?project it adds projects: {<slug>: project-scoped keys held there}.
func (m *Module) access(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	var projectID *string
	slug := r.URL.Query().Get("project")
	if slug != "" {
		p, err := m.Project(ctx, org, slug)
		if err != nil {
			return notFound(err)
		}
		projectID = &p.ID
	}
	uid := principal(r).UserID
	var role kernel.Role
	if err := m.deps.Pool.QueryRow(ctx, `SELECT role FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2`,
		org.ID, uid).Scan(&role); err != nil {
		return notFound(err)
	}
	// Every grant of the user in the org; project grants ("" = org-wide) apply to their project only.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT g.permission, COALESCE(p.slug, '') FROM tenancy.grants g
		LEFT JOIN tenancy.projects p ON p.id = g.project_id WHERE g.org_id = $1 AND g.user_id = $2`, org.ID, uid)
	type grant struct{ Perm, Project string }
	grants, err := pgx.CollectRows(rows, pgx.RowToStructByPos[grant])
	if err != nil {
		return fmt.Errorf("access: %w", err)
	}
	// held: by role, an org-wide grant, or a grant for project ("" = no project).
	// An API token sees only what its scopes cover.
	pr := principal(r)
	held := func(p kernel.Permission, project string) bool {
		if !pr.TokenAllows(p.Key, org.ID) {
			return false
		}
		return m.perms.RoleHas(role, p.Key) || slices.ContainsFunc(grants, func(g grant) bool {
			return g.Perm == p.Key && (g.Project == "" || g.Project == project)
		})
	}
	perms := []string{}
	for _, p := range m.perms.All() {
		if held(p, slug) {
			perms = append(perms, p.Key)
		}
	}
	out := map[string]any{"role": role, "permissions": perms}
	if projectID == nil {
		// Org-wide product views: the project-scoped permissions per project, for the project filter
		// and for can() across projects.
		rows, _ := m.deps.Pool.Query(ctx, `SELECT slug FROM tenancy.projects WHERE org_id = $1`, org.ID)
		slugs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("access: %w", err)
		}
		projects := map[string][]string{}
		for _, s := range slugs {
			projects[s] = []string{}
			for _, p := range m.perms.All() {
				if p.Scope == kernel.ScopeProject && held(p, s) {
					projects[s] = append(projects[s], p.Key)
				}
			}
		}
		out["projects"] = projects
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

type permissionJSON struct {
	Key       string       `json:"key"`
	Label     string       `json:"label"`
	Scope     kernel.Scope `json:"scope"`
	MinRole   kernel.Role  `json:"minRole"` // "" = owner only
	Sensitive string       `json:"sensitive,omitempty"`
	Requires  []string     `json:"requires"`
}

type groupJSON struct {
	Module      string           `json:"module"`
	Label       string           `json:"label"`
	Permissions []permissionJSON `json:"permissions"`
}

// catalog lists every registered permission grouped by module, in registration order.
func (m *Module) catalog(w http.ResponseWriter, _ *http.Request) error {
	labels := map[string]string{}
	for _, mod := range m.modules {
		labels[mod.Info().ID] = mod.Info().Label
	}
	groups := []*groupJSON{}
	byModule := map[string]*groupJSON{}
	for _, p := range m.perms.All() {
		id, _, _ := strings.Cut(p.Key, ".")
		g := byModule[id]
		if g == nil {
			g = &groupJSON{Module: id, Label: labels[id]}
			if g.Label == "" {
				g.Label = id
			}
			byModule[id] = g
			groups = append(groups, g)
		}
		g.Permissions = append(g.Permissions, permissionJSON{p.Key, p.Label, p.Scope, p.MinRole, p.Sensitive, append([]string{}, p.Requires...)})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"roles": kernel.Roles, "groups": groups})
	return nil
}

// --- members ---

type memberJSON struct {
	UserID    string      `json:"userId"`
	Name      string      `json:"name"`
	Email     string      `json:"email"`
	AvatarURL string      `json:"avatarUrl,omitempty"`
	TwoFactor bool        `json:"twoFactorEnabled"`
	Role      kernel.Role `json:"role"`
	JoinedAt  time.Time   `json:"joinedAt"`
}

func (m *Module) listMembers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, _ := m.deps.Pool.Query(ctx, `SELECT user_id::text, role, created_at FROM tenancy.memberships
		WHERE org_id = $1 ORDER BY created_at`, kernel.OrgFrom(ctx).ID)
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (memberJSON, error) {
		var x memberJSON
		return x, row.Scan(&x.UserID, &x.Role, &x.JoinedAt)
	})
	if err != nil {
		return fmt.Errorf("list members: %w", err)
	}
	ids := make([]string, len(members))
	for i, x := range members {
		ids[i] = x.UserID
	}
	users, err := m.users.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("list members: directory: %w", err)
	}
	for i := range members {
		u := users[members[i].UserID]
		members[i].Name, members[i].Email, members[i].AvatarURL, members[i].TwoFactor = u.Name, u.Email, u.AvatarURL, u.TwoFactor
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"members": members})
	return nil
}

var errLastOwner = kernel.Errorf(http.StatusUnprocessableEntity, "last_owner", "The organization needs at least one owner.")

// memberTx runs fn in a transaction holding the org row lock, so concurrent role changes cannot
// remove the last owner. It passes the actor's and the target's roles (target "" = not a member).
func (m *Module) memberTx(ctx context.Context, orgID, actorID, targetID string,
	fn func(tx pgx.Tx, actor, target kernel.Role, owners int) error) error {
	return pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM tenancy.organizations WHERE id = $1 FOR UPDATE`, orgID); err != nil {
			return err
		}
		var actor, target kernel.Role
		var owners int
		err := tx.QueryRow(ctx, `SELECT
			coalesce((SELECT role FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2), ''),
			coalesce((SELECT role FROM tenancy.memberships WHERE org_id = $1 AND user_id = $3::uuid), ''),
			(SELECT count(*) FROM tenancy.memberships WHERE org_id = $1 AND role = 'owner')`,
			orgID, actorID, targetID).Scan(&actor, &target, &owners)
		if err != nil {
			return err
		}
		if target == "" {
			return errNotFound
		}
		return fn(tx, actor, target, owners)
	})
}

// checkRoleChange enforces the escalation rules: nobody acts on a member above their own role or
// hands out a role above it, so only owners assign or remove the owner role.
func checkRoleChange(actor, target, newRole kernel.Role) error {
	if target.Rank() > actor.Rank() || newRole.Rank() > actor.Rank() {
		if target == kernel.RoleOwner || newRole == kernel.RoleOwner {
			return forbidden("Only owners can assign or remove the owner role.")
		}
		return forbidden("You cannot manage members above your own role.")
	}
	return nil
}

func (m *Module) changeRole(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Role kernel.Role }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !validRole(in.Role) {
		return kernel.Invalid(map[string]string{"role": "must be viewer, member, admin or owner"})
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	target := r.PathValue("user")
	if !isUUID(target) {
		return errNotFound
	}
	var old kernel.Role
	var dropped []string
	var droppedGrants []droppedGrant
	err := m.memberTx(ctx, org.ID, principal(r).UserID, target, func(tx pgx.Tx, actor, cur kernel.Role, owners int) error {
		old = cur
		if err := checkRoleChange(actor, cur, in.Role); err != nil {
			return err
		}
		if !m.tokenCovers(principal(r), org.ID, cur, in.Role) {
			return errTokenRole
		}
		if cur == kernel.RoleOwner && in.Role != kernel.RoleOwner && owners <= 1 {
			return errLastOwner
		}
		if _, err := tx.Exec(ctx, `UPDATE tenancy.memberships SET role = $3 WHERE org_id = $1 AND user_id = $2`, org.ID, target, in.Role); err != nil {
			return err
		}
		var err error
		if dropped, err = dropInvitations(ctx, tx, org.ID, target, in.Role); err != nil {
			return err
		}
		if in.Role.Rank() < cur.Rank() {
			droppedGrants, err = m.dropIssuedGrants(ctx, tx, org.ID, target, in.Role)
		}
		return err
	})
	if err != nil {
		return err
	}
	m.auditDropped(ctx, org.ID, dropped, "inviter_demoted")
	m.auditDroppedGrants(ctx, org.ID, droppedGrants, "granter_demoted")
	if old != in.Role {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.member.role_changed", OrgID: org.ID, TargetType: "user", TargetID: target,
			Meta: map[string]any{"old": old, "new": in.Role}})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"userId": target, "role": in.Role})
	return nil
}

func (m *Module) removeMember(w http.ResponseWriter, r *http.Request) error {
	target := r.PathValue("user")
	if !isUUID(target) {
		return errNotFound
	}
	return m.remove(w, r, kernel.OrgFrom(r.Context()), target, true)
}

// leave removes the caller from the org (a session-only User route: no permission, no org
// session policy; non-members get 404 from memberTx).
func (m *Module) leave(w http.ResponseWriter, r *http.Request) error {
	org, err := m.Org(r.Context(), r.PathValue("org"))
	if err != nil {
		return notFound(err)
	}
	return m.remove(w, r, org, principal(r).UserID, false)
}

func (m *Module) remove(w http.ResponseWriter, r *http.Request, org kernel.Org, target string, checkRank bool) error {
	ctx := r.Context()
	var gone removedMember
	err := m.memberTx(ctx, org.ID, principal(r).UserID, target, func(tx pgx.Tx, actor, cur kernel.Role, owners int) error {
		if checkRank {
			if err := checkRoleChange(actor, cur, cur); err != nil {
				return err
			}
			if !m.tokenCovers(principal(r), org.ID, cur) {
				return errTokenRole
			}
		}
		if cur == kernel.RoleOwner && owners <= 1 {
			return errLastOwner
		}
		var err error
		gone, err = m.dropMember(ctx, tx, org.ID, target, cur)
		return err
	})
	if err != nil {
		return err
	}
	m.auditRemoved(ctx, target, gone)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// removedMember is what went with a membership, for auditing after commit.
type removedMember struct {
	orgID       string
	role        kernel.Role
	invitations []string
	grants      []droppedGrant
}

// dropMember deletes the membership with the invitations and grants the member issued. The caller
// holds the org's row lock and has checked that an owner remains.
func (m *Module) dropMember(ctx context.Context, tx pgx.Tx, orgID, target string, role kernel.Role) (removedMember, error) {
	gone := removedMember{orgID: orgID, role: role}
	var err error
	if gone.invitations, err = dropInvitations(ctx, tx, orgID, target, ""); err != nil {
		return gone, err
	}
	if gone.grants, err = m.dropIssuedGrants(ctx, tx, orgID, target, ""); err != nil {
		return gone, err
	}
	// Grants go with the membership (FK ON DELETE CASCADE).
	_, err = tx.Exec(ctx, `DELETE FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2`, orgID, target)
	return gone, err
}

func (m *Module) auditRemoved(ctx context.Context, target string, gone removedMember) {
	m.auditDropped(ctx, gone.orgID, gone.invitations, "inviter_removed")
	m.auditDroppedGrants(ctx, gone.orgID, gone.grants, "granter_removed")
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.member.removed", OrgID: gone.orgID, TargetType: "user", TargetID: target,
		Meta: map[string]any{"role": gone.role}})
}

// RemoveUser takes a user whose account is being deleted out of every organization, in core/auth's
// transaction, as leaving each of them would. It fails with 409 last_owner, naming the
// organizations, where nobody else is an owner. The accepted invitations sent to email go too.
// Call the returned function after the commit: it writes the audit entries.
func (m *Module) RemoveUser(ctx context.Context, tx pgx.Tx, userID, email string) (func(), error) {
	rows, _ := tx.Query(ctx, `SELECT o.id::text, o.name FROM tenancy.organizations o
		WHERE EXISTS (SELECT 1 FROM tenancy.memberships ms WHERE ms.org_id = o.id AND ms.user_id = $1) ORDER BY o.id FOR UPDATE`, userID)
	type orgRow struct{ ID, Name string }
	orgs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orgRow])
	if err != nil {
		return nil, fmt.Errorf("remove user: %w", err)
	}
	var sole []string
	var gone []removedMember
	for _, o := range orgs {
		// Read under the lock: a concurrent role change is finished or waits.
		var role kernel.Role
		var others int
		err := tx.QueryRow(ctx, `SELECT coalesce((SELECT role FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2), ''),
			(SELECT count(*) FROM tenancy.memberships WHERE org_id = $1 AND user_id <> $2 AND role = 'owner')`, o.ID, userID).Scan(&role, &others)
		if err != nil {
			return nil, fmt.Errorf("remove user: %w", err)
		}
		if role == "" {
			continue
		}
		if role == kernel.RoleOwner && others == 0 {
			sole = append(sole, o.Name)
			continue
		}
		g, err := m.dropMember(ctx, tx, o.ID, userID, role)
		if err != nil {
			return nil, fmt.Errorf("remove user: %w", err)
		}
		gone = append(gone, g)
	}
	if len(sole) > 0 {
		return nil, kernel.Errorf(http.StatusConflict, "last_owner",
			"You are the only owner of %s. Make another member an owner or delete the organization first.", strings.Join(sole, ", "))
	}
	if _, err := tx.Exec(ctx, `DELETE FROM tenancy.invitations WHERE accepted_at IS NOT NULL AND lower(email) = lower($1)`, email); err != nil {
		return nil, fmt.Errorf("remove user: %w", err)
	}
	return func() {
		for _, g := range gone {
			m.auditRemoved(ctx, userID, g)
		}
	}, nil
}

// --- invitations ---

type invitationJSON struct {
	ID        string      `json:"id"`
	Email     string      `json:"email"`
	Role      kernel.Role `json:"role"`
	InvitedBy *string     `json:"invitedBy"`
	CreatedAt time.Time   `json:"createdAt"`
	ExpiresAt time.Time   `json:"expiresAt"`
}

const invitationColumns = `id::text, email, role, invited_by::text, created_at, expires_at`

func (m *Module) listInvitations(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+invitationColumns+` FROM tenancy.invitations
		WHERE org_id = $1 AND accepted_at IS NULL AND expires_at > now() ORDER BY created_at DESC`, kernel.OrgFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[invitationJSON])
	if err != nil {
		return fmt.Errorf("list invitations: %w", err)
	}
	// mailEnabled: invitations are emailed (and can be resent by email).
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"invitations": list, "mailEnabled": m.deps.Mail.Enabled()})
	return nil
}

func (m *Module) createInvitation(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email string
		Role  kernel.Role
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Email = strings.TrimSpace(in.Email)
	fields := map[string]string{}
	if !mail.ValidAddress(in.Email) { // what core/mail sends to: never an invitation that cannot be emailed
		fields["email"] = "must be a valid email address (name@example.com)"
	}
	if !validRole(in.Role) {
		fields["role"] = "must be viewer, member, admin or owner"
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	uid := principal(r).UserID

	// Members, for the role check and to reject inviting someone who already belongs.
	rows, _ := m.deps.Pool.Query(ctx, `SELECT user_id::text, role FROM tenancy.memberships WHERE org_id = $1`, org.ID)
	type mem struct {
		ID   string
		Role kernel.Role
	}
	members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[mem])
	if err != nil {
		return fmt.Errorf("invite: %w", err)
	}
	ids := make([]string, len(members))
	var actor kernel.Role
	for i, x := range members {
		ids[i] = x.ID
		if x.ID == uid {
			actor = x.Role
		}
	}
	if in.Role.Rank() > actor.Rank() {
		return forbidden("You cannot invite someone with a role above your own.")
	}
	if !m.tokenCovers(principal(r), org.ID, in.Role) {
		return errTokenRole
	}
	var domains []string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT allowed_email_domains FROM tenancy.organizations WHERE id = $1`, org.ID).Scan(&domains); err != nil {
		return fmt.Errorf("invite: %w", err)
	}
	if !emailDomainAllowed(domains, in.Email) {
		return kernel.Invalid(map[string]string{"email": "must be an address at " + strings.Join(domains, ", ")})
	}
	users, err := m.users.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("invite: directory: %w", err)
	}
	inviter := users[uid].Name
	for _, u := range users {
		if strings.EqualFold(u.Email, in.Email) {
			return kernel.Invalid(map[string]string{"email": "is already a member"})
		}
	}

	if err := m.allowInvite(org.ID, uid); err != nil {
		return err
	}
	token := rand.Text() + rand.Text() // 52 base32 characters, 260 bits
	var inv invitationJSON
	var replaced []string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// A new invitation replaces a pending one for the same address, unless that one hands out
		// more than the caller could (revoking it would be refused too).
		rows, _ := tx.Query(ctx, `DELETE FROM tenancy.invitations WHERE org_id = $1 AND lower(email) = lower($2) AND accepted_at IS NULL
			RETURNING id::text, role`, org.ID, in.Email)
		old, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
			ID   string
			Role kernel.Role
		}])
		if err != nil {
			return err
		}
		for _, o := range old {
			if o.Role.Rank() > actor.Rank() || !m.tokenCovers(principal(r), org.ID, o.Role) {
				return errInvitationAbove
			}
			replaced = append(replaced, o.ID)
		}
		rows, _ = tx.Query(ctx, `INSERT INTO tenancy.invitations (org_id, email, role, token_hash, invited_by)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+invitationColumns, org.ID, in.Email, in.Role, hash(token), uid)
		inv, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[invitationJSON])
		return err
	})
	if err != nil {
		return fmt.Errorf("invite: %w", err)
	}
	m.auditDropped(ctx, org.ID, replaced, "replaced")
	emailed := m.mailInvitation(ctx, inviter, org, inv, token)
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.member.invited", OrgID: org.ID, TargetType: "invitation", TargetID: inv.ID,
		Meta: map[string]any{"role": in.Role, "emailed": emailed}})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"invitation": inv, "token": token, "emailed": emailed})
	return nil
}

// resendInvitation gives a pending invitation a new link (the old one stops working), valid for 7
// days from now with the caller as inviter, and emails it when email is configured. Same role
// rule as revoking.
func (m *Module) resendInvitation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	id := r.PathValue("id")
	if !isUUID(id) {
		return errNotFound
	}
	uid := principal(r).UserID
	var role, actor kernel.Role
	err := m.deps.Pool.QueryRow(ctx, `SELECT i.role, ms.role FROM tenancy.invitations i
		JOIN tenancy.memberships ms ON ms.org_id = i.org_id AND ms.user_id = $3
		WHERE i.id = $1 AND i.org_id = $2 AND i.accepted_at IS NULL`, id, org.ID, uid).Scan(&role, &actor)
	if err != nil {
		return notFound(err)
	}
	if role.Rank() > actor.Rank() || !m.tokenCovers(principal(r), org.ID, role) {
		return errInvitationAbove
	}
	if err := m.allowInvite(org.ID, uid); err != nil {
		return err
	}
	token := rand.Text() + rand.Text()
	rows, _ := m.deps.Pool.Query(ctx, `UPDATE tenancy.invitations SET token_hash = $3, invited_by = $4, expires_at = now() + interval '7 days'
		WHERE id = $1 AND org_id = $2 AND accepted_at IS NULL RETURNING `+invitationColumns, id, org.ID, hash(token), uid)
	inv, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[invitationJSON])
	if err != nil {
		return notFound(err)
	}
	users, err := m.users.Users(ctx, []string{uid})
	if err != nil {
		return fmt.Errorf("resend invitation: directory: %w", err)
	}
	emailed := m.mailInvitation(ctx, users[uid].Name, org, inv, token)
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.invitation.resent", OrgID: org.ID, TargetType: "invitation", TargetID: id,
		Meta: map[string]any{"role": role, "emailed": emailed}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"invitation": inv, "token": token, "emailed": emailed})
	return nil
}

// invitesPerHour bounds invitations created or resent per org and per acting user (across orgs, so
// creating organizations does not lift it): every one may send an email with user-chosen names.
const invitesPerHour = 50

var errInviteLimited = kernel.Errorf(http.StatusTooManyRequests, "rate_limited",
	"Too many invitations: at most 50 per hour per organization and per person. Try again later.")

func (m *Module) allowInvite(orgID, userID string) error {
	if !m.invites.Allow("org:"+orgID, invitesPerHour, time.Hour) || !m.invites.Allow("user:"+userID, invitesPerHour, time.Hour) {
		return errInviteLimited
	}
	return nil
}

// mailInvitation emails the invitation link when email is configured and reports whether the mail
// was queued. Names are user-chosen: they go in quoted, on one line, shortened.
func (m *Module) mailInvitation(ctx context.Context, inviter string, org kernel.Org, inv invitationJSON, token string) bool {
	if !m.deps.Mail.Enabled() {
		return false
	}
	base := config.BaseURL()
	who := "Someone"
	if inviter != "" {
		who = quoteName(inviter)
	}
	text := who + " invited you to join the organization " + quoteName(org.Name) + " on Pulseward (" + base + ") as " + string(inv.Role) + ".\n\n" +
		"Accept the invitation with this link. It is valid for 7 days and only for this email address:\n" +
		base + "/invite/" + token + "\n\n" +
		"If you did not expect this invitation, ignore this email.\n"
	err := m.deps.Mail.Send(ctx, kernel.Mail{To: []string{inv.Email}, Subject: "Invitation to join " + quoteName(org.Name) + " on Pulseward",
		Text: text, Tag: "tenancy.invitation"})
	if err != nil {
		m.deps.Log.Error("invitation email", "invitation", inv.ID, "err", err)
		return false
	}
	return true
}

// quoteName puts a user-chosen name in quotes on one line, at most 80 characters.
func quoteName(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 80 {
		r = append(r[:79], '…')
	}
	return `"` + string(r) + `"`
}

func (m *Module) revokeInvitation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	id := r.PathValue("id")
	if !isUUID(id) {
		return errNotFound
	}
	// Nobody revokes an invitation above their own role (as for role changes).
	var role, actor kernel.Role
	err := m.deps.Pool.QueryRow(ctx, `SELECT i.role, ms.role FROM tenancy.invitations i
		JOIN tenancy.memberships ms ON ms.org_id = i.org_id AND ms.user_id = $3
		WHERE i.id = $1 AND i.org_id = $2 AND i.accepted_at IS NULL`, id, org.ID, principal(r).UserID).Scan(&role, &actor)
	if err != nil {
		return notFound(err)
	}
	if role.Rank() > actor.Rank() || !m.tokenCovers(principal(r), org.ID, role) {
		return errInvitationAbove
	}
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM tenancy.invitations WHERE id = $1 AND org_id = $2 AND accepted_at IS NULL`, id, org.ID)
	if err != nil {
		return fmt.Errorf("revoke invitation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.invitation.revoked", OrgID: org.ID, TargetType: "invitation", TargetID: id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type pendingInvitation struct {
	id, orgID, orgSlug, orgName, email string
	role                               kernel.Role
	invitedBy                          *string
}

func (m *Module) pending(ctx context.Context, token string) (pendingInvitation, error) {
	var p pendingInvitation
	err := m.deps.Pool.QueryRow(ctx, `SELECT i.id::text, o.id::text, o.slug, o.name, i.email, i.role, i.invited_by::text
		FROM tenancy.invitations i JOIN tenancy.organizations o ON o.id = i.org_id
		WHERE i.token_hash = $1 AND i.accepted_at IS NULL AND i.expires_at > now()`, hash(token)).
		Scan(&p.id, &p.orgID, &p.orgSlug, &p.orgName, &p.email, &p.role, &p.invitedBy)
	return p, notFound(err)
}

var errEmailUnverified = kernel.Errorf(http.StatusForbidden, "email_unverified",
	"Verify your email address first: open the link we emailed you, or send a new one from your account page.")

var errInvitationInvalid = kernel.Errorf(http.StatusGone, "invitation_invalid",
	"This invitation is no longer valid because the person who sent it lost the right to. Ask for a new one.")

// checkInviter re-checks at acceptance that the inviter still may hand out the invited role.
func (m *Module) checkInviter(ctx context.Context, tx pgx.Tx, p pendingInvitation) error {
	if p.invitedBy == nil {
		return errInvitationInvalid
	}
	var role kernel.Role
	err := tx.QueryRow(ctx, `SELECT role FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2`, p.orgID, *p.invitedBy).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role.Rank() < p.role.Rank()) {
		return errInvitationInvalid
	}
	if err != nil {
		return err
	}
	// The inviter's own session is not involved, so the org's session requirements are not theirs to pass here.
	inviter := kernel.Principal{Kind: kernel.PrincipalUser, UserID: *p.invitedBy}
	ok, err := m.can(ctx, tx, inviter, "tenancy.members.manage", kernel.Org{ID: p.orgID, Slug: p.orgSlug, Name: p.orgName}, nil, false)
	if err != nil {
		return err
	}
	if !ok {
		return errInvitationInvalid
	}
	return nil
}

// dropInvitations deletes target's pending invitations above maxRole (all when maxRole is "")
// and returns their IDs, for auditing after commit.
func dropInvitations(ctx context.Context, tx pgx.Tx, orgID, target string, maxRole kernel.Role) ([]string, error) {
	rows, _ := tx.Query(ctx, `DELETE FROM tenancy.invitations
		WHERE org_id = $1 AND invited_by = $2 AND accepted_at IS NULL
		  AND ($3 = '' OR array_position(ARRAY['viewer','member','admin','owner'], role) > array_position(ARRAY['viewer','member','admin','owner'], $3))
		RETURNING id::text`, orgID, target, string(maxRole))
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var (
	errTokenRole       = forbidden("This API token's scopes do not cover every permission of that role.")
	errInvitationAbove = forbidden("A pending invitation for this address hands out a role above your own.")
)

// tokenCovers reports whether p's API token (if any) covers every permission of each role: a token
// never hands out, or acts on members with, more than its scopes. Sessions always pass.
func (m *Module) tokenCovers(p kernel.Principal, orgID string, roles ...kernel.Role) bool {
	if p.TokenID == "" {
		return true
	}
	for _, perm := range m.perms.All() {
		for _, role := range roles {
			if m.perms.RoleHas(role, perm.Key) && !p.TokenAllows(perm.Key, orgID) {
				return false
			}
		}
	}
	return true
}

type droppedGrant struct{ UserID, Permission, ProjectID string }

// dropIssuedGrants deletes the grants member issued that role does not hold ("" = every grant, the
// member is leaving), like dropInvitations: a grant stays only while its granter's role could give
// it. Without this, members who granted each other a role's power keep it after a demotion.
// It then drops, until none is left, the grants whose granter holds the permission neither by role
// nor by a remaining grant covering them: grants given back to the member, or passed on by others.
// ponytail: for the member itself only the role counts; a permission it held by a grant of its own
// goes too, which errs on the side of less access.
func (m *Module) dropIssuedGrants(ctx context.Context, tx pgx.Tx, orgID, member string, role kernel.Role) ([]droppedGrant, error) {
	keys := []string{}
	for _, p := range m.perms.All() {
		if role == "" || !m.perms.RoleHas(role, p.Key) {
			keys = append(keys, p.Key)
		}
	}
	rows, _ := tx.Query(ctx, `DELETE FROM tenancy.grants WHERE org_id = $1 AND granted_by = $2 AND permission = ANY($3)
		RETURNING user_id::text, permission, coalesce(project_id::text, '')`, orgID, member, keys)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[droppedGrant])
	if err != nil {
		return nil, err
	}
	more, err := m.dropOrphanGrants(ctx, tx, orgID, out)
	return append(out, more...), err
}

// dropOrphanGrants follows dropped grants down the chain: whoever lost one and holds the permission
// neither by role nor by a remaining grant loses what they issued with it, and so on. It ends
// because every round deletes the grants it returns.
func (m *Module) dropOrphanGrants(ctx context.Context, tx pgx.Tx, orgID string, dropped []droppedGrant) ([]droppedGrant, error) {
	var out []droppedGrant
	for queue := dropped; len(queue) > 0; queue = queue[1:] {
		d := queue[0]
		roles := []string{}
		for _, r := range []kernel.Role{kernel.RoleViewer, kernel.RoleMember, kernel.RoleAdmin, kernel.RoleOwner} {
			if m.perms.RoleHas(r, d.Permission) {
				roles = append(roles, string(r))
			}
		}
		rows, _ := tx.Query(ctx, `DELETE FROM tenancy.grants g WHERE g.org_id = $1 AND g.granted_by = $2 AND g.permission = $3
			AND NOT EXISTS (SELECT 1 FROM tenancy.memberships ms WHERE ms.org_id = $1 AND ms.user_id = $2 AND ms.role = ANY($4))
			AND NOT EXISTS (SELECT 1 FROM tenancy.grants h WHERE h.org_id = $1 AND h.user_id = $2 AND h.permission = $3
				AND (h.project_id IS NULL OR h.project_id = g.project_id))
			RETURNING user_id::text, permission, coalesce(project_id::text, '')`, orgID, d.UserID, d.Permission, roles)
		gs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[droppedGrant])
		if err != nil {
			return nil, err
		}
		out, queue = append(out, gs...), append(queue, gs...)
	}
	return out, nil
}

func (m *Module) auditDroppedGrants(ctx context.Context, orgID string, gs []droppedGrant, reason string) {
	for _, g := range gs {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.grant.removed", OrgID: orgID, ProjectID: g.ProjectID,
			TargetType: "user", TargetID: g.UserID, Meta: map[string]any{"permission": g.Permission, "reason": reason}})
	}
}

func (m *Module) auditDropped(ctx context.Context, orgID string, ids []string, reason string) {
	for _, id := range ids {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.invitation.revoked", OrgID: orgID, TargetType: "invitation", TargetID: id,
			Meta: map[string]any{"reason": reason}})
	}
}

func (m *Module) getInvitation(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pending(r.Context(), r.PathValue("token"))
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"orgName": p.orgName, "email": p.email, "role": p.role})
	return nil
}

func (m *Module) acceptInvitation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.pending(ctx, r.PathValue("token"))
	if err != nil {
		return err
	}
	uid := principal(r).UserID
	users, err := m.users.Users(ctx, []string{uid})
	if err != nil {
		return fmt.Errorf("accept invitation: directory: %w", err)
	}
	if u, ok := users[uid]; !ok || !strings.EqualFold(u.Email, p.email) {
		return forbidden("This invitation was sent to a different email address.")
	}
	// With email on, the account must have proved it owns the address: otherwise anyone could
	// register someone else's address (open sign-up) and take their invitations, also past
	// allowed_email_domains. Without email nothing can verify, so it stays as before.
	if m.deps.Mail.Enabled() {
		verified := false
		if v, ok := m.users.(emailVerifier); ok {
			if verified, err = v.EmailVerified(ctx, uid); err != nil {
				return fmt.Errorf("accept invitation: %w", err)
			}
		}
		if !verified {
			return errEmailUnverified
		}
	}
	joined := false
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// The org row lock serializes this with role changes and removals (memberTx).
		if _, err := tx.Exec(ctx, `SELECT 1 FROM tenancy.organizations WHERE id = $1 FOR UPDATE`, p.orgID); err != nil {
			return err
		}
		if err := m.checkInviter(ctx, tx, p); err != nil {
			return err
		}
		// The domain policy may have changed since the invitation was sent.
		var domains []string
		if err := tx.QueryRow(ctx, `SELECT allowed_email_domains FROM tenancy.organizations WHERE id = $1`, p.orgID).Scan(&domains); err != nil {
			return err
		}
		if !emailDomainAllowed(domains, p.email) {
			return forbidden("This organization no longer accepts members with this email domain.")
		}
		tag, err := tx.Exec(ctx, `UPDATE tenancy.invitations SET accepted_at = now() WHERE id = $1 AND accepted_at IS NULL`, p.id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNotFound // accepted concurrently
		}
		// Already a member: keep the current role.
		tag, err = tx.Exec(ctx, `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			p.orgID, uid, p.role)
		joined = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return fmt.Errorf("accept invitation: %w", err) // an *APIError inside still reaches the client
	}
	if joined {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "tenancy.member.joined", OrgID: p.orgID, TargetType: "user", TargetID: uid,
			Meta: map[string]any{"role": p.role, "invitation": p.id}})
	}
	o, err := m.loadOrg(ctx, p.orgID, uid)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"org": o})
	return nil
}

// MembersSince returns the org's members with the time they joined. The audit module uses it to
// show members' account events in the org log (wired in cmd/pulseward).
func (m *Module) MembersSince(ctx context.Context, orgID string) (map[string]time.Time, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT user_id::text, created_at FROM tenancy.memberships WHERE org_id = $1`, orgID)
	out := map[string]time.Time{}
	var id string
	var t time.Time
	_, err := pgx.ForEachRow(rows, []any{&id, &t}, func() error { out[id] = t; return nil })
	return out, err
}
