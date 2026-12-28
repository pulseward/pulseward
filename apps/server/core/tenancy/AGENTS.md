# core/tenancy

Organizations, projects, environments, memberships, roles, grants, invitations, project API keys. Schema `tenancy`.

## Access model

- Every org member holds one predefined role (`viewer` < `member` < `admin` < `owner`); a permission's `MinRole` decides which roles hold it by default, `owner` holds everything. On top, individual permissions can be granted org-wide or for one project. Grants only add, never remove.
- `Can` is the one check; the client mirrors it in `useTenant().can` for hiding UI only. Non-members and missing permissions both get 404.
- A personal API token acts as its user narrowed by its scopes and optional org (`Principal.TokenAllows` inside `Can`, `ProjectsWith` and `/access`), never more. It never hands out or acts on a role beyond its scopes (`tokenCovers` in role changes, removals, invitations).
- Org session policies are enforced inside `Can`/`ProjectsWith` for members: `require_two_factor` (403 `two_factor_required`; the session must have passed 2FA) and `allowed_sign_in` (methods `password`, `passkey` or a provider ID, matched against `Principal.Method` = the session's `auth.sessions.method`; 403 `sign_in_method_required`). Changing these policies needs `tenancy.org.security` (owners by default), and only to a policy the caller's own session meets.
- Invitations above the caller's role can neither be revoked nor replaced; demoting or removing a member deletes the grants they issued that their new role does not hold (`dropIssuedGrants`).
- `allowed_email_domains` restricts invitations (checked at creation and acceptance).

## Orgs and projects

- `GET /orgs` accepts tokens (`UserOrToken`) and lists only the token's org when restricted.
- Projects: `tenancy.projects.manage` creates and renames, `tenancy.projects.delete` (migration 0006 copied every `tenancy.projects.manage` grant, and every `security.settings.manage` grant to `security.alerts.manage`; auth migration 0009 did the same for token scopes naming the old keys exactly) deletes.
- Project slugs that are dashboard routes under `/:org` (`settings`, `connect`, `inbox`, the entity pages `ip` and `user`, every product module ID, plus the planned `errors`/`observe`/`security`/`uptime`) are rejected on create and rename; existing colliding projects are logged as a warning at startup (no migration).
- `Orgs(ctx)` lists every org (for core/usage's instance admin list; not in `kernel.Tenancy`).
- `GET /orgs/{org}/access` without `?project` adds `projects: {<slug>: project-scoped keys}`
- `GET /orgs/{org}/environments` (OrgWide) merges the environments of the projects in scope by slug.
- Disabled products: `disabled_modules text[]` on organizations and projects (migration 0005), exposed as `disabledModules` in the org payload and the project list, set via `PATCH /orgs/{org}` (`tenancy.org.manage`) and `PATCH /orgs/{org}/projects/{project}` (`tenancy.projects.manage`), validated against the registered product modules (`SetModules`), audited in `tenancy.org.updated`/`tenancy.project.updated` meta.
  - Dashboard hiding only (`apps/web/src/modules/AGENTS.md`), ingest and APIs keep working.

## Invitations

- Invitation email (with SMTP, `mailInvitation`): creating an invitation emails the link (`PULSEWARD_BASE_URL/invite/<token>`; inviter and org name quoted on one line, `quoteName`), the response and audit meta carry `emailed`
- `POST /orgs/{org}/invitations/{id}/resend` gives a new token (the old link dies), 7 more days and the caller as inviter, and emails it (same role rule as revoking, audited `tenancy.invitation.resent`)
- `GET /invitations` carries `mailEnabled` (the UI's Resend button).
- Invitation addresses must pass core/mail's `ValidAddress` (422 on `email`), so none is created that cannot be mailed; create and resend are limited to 50 per hour per org and per acting user (`allowInvite`, 429).
- With SMTP on, accepting needs a verified address (403 `email_unverified`; checked via the Directory's `EmailVerified`), so open sign-up cannot claim someone else's invitation or slip past `allowed_email_domains`; without SMTP acceptance works as before.
