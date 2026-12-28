// SPDX-License-Identifier: AGPL-3.0-only

import { createContext, useContext } from "react";

/** GET /api/v1/auth/session (auth module). */
export type SessionUser = {
  id: string;
  email: string;
  name: string;
  avatarUrl: string | null;
  instanceAdmin: boolean;
  twoFactorEnabled: boolean;
  /** False for accounts that only sign in with linked accounts so far. */
  hasPassword?: boolean;
  /** Whether an authenticator app is set up. */
  totpEnabled?: boolean;
  /** Whether at least one passkey is registered. */
  hasPasskey?: boolean;
  /** Whether the user proved access to the address; accepting invitations needs it while email is configured. */
  emailVerified?: boolean;
};

export type Session = {
  user: SessionUser | null;
  /** True while no user exists yet: the dashboard shows first-run setup instead of sign-in. */
  needsSetup: boolean;
  /** Re-fetches the session (after sign-in, sign-out, profile changes). */
  refresh: () => Promise<void>;
};

export type Tenant = { id: string; slug: string; name: string };
export type Role = "viewer" | "member" | "admin" | "owner";

/**
 * The org/project/environment the user is looking at, resolved by the shell from the URL.
 * Product views are org-wide (/:org/<module>/...): `project` is the project filter.
 */
export type TenantContext = {
  /** `disabledModules`: product IDs the org hides (org settings > Products); read `moduleEnabled` instead. */
  org: Tenant & { role: Role; disabledModules?: string[] };
  /**
   * The selected project filter (`?project=<slug>` on product views), or the project of project
   * settings (/:org/:project/settings). null = all projects the user may see: send no `project`
   * parameter to OrgWide API routes then; with a project, send `?project=<slug>`.
   */
  project: (Tenant & { disabledModules?: string[] }) | null;
  /**
   * Selected environment slug, null = all environments. Kept in the `env` query parameter. Offered
   * from the selected project's environments, or from all projects' (merged by slug) when unfiltered.
   */
  environment: string | null;
  /**
   * THE client-side permission check, mirroring the server's Tenancy.Can for the current org and
   * project. Without a project, a project-scoped permission counts when held in at least one
   * project (the server narrows OrgWide routes to the projects where it is held). Only for hiding
   * UI: the server checks every request anyway.
   */
  can: (permission: string) => boolean;
  /**
   * The permission check for one project (by slug), whatever the project filter: org-wide grants
   * and the role, or grants on that project. For actions on a row or detail of a known project
   * (triage a finding of project "api") in an unfiltered view. Only for hiding UI, like `can`.
   */
  canIn?: (project: string, permission: string) => boolean;
  /** Held for the whole organization, not through a grant for a project: what org-wide actions need. */
  canOrg?: (permission: string) => boolean;
  /**
   * The organization's projects the user is a member of (the project filter's choices before the
   * per-module permission narrows them), e.g. for a project select on a create form.
   */
  projects?: Tenant[];
  /**
   * The org's projects in which `permission` is held (e.g. where the user may create monitors), for
   * project pickers on org-wide pages. Optional so test fixtures may omit it; the shell provides it.
   */
  projectsWith?: (permission: string) => Tenant[];
  /**
   * Whether a product is enabled for the current view (dashboard visibility only; ingest and APIs
   * keep working). Off when the org disables it; with a project selected, off when that project
   * disables it; unfiltered, off only when every project of the org disables it. Optional so test
   * fixtures may omit it (= everything enabled); the shell provides it.
   */
  moduleEnabled?: (module: string) => boolean;
  /** Reloads org, projects, environments and permissions, e.g. after a rename or a grant change. */
  refresh: () => void;
};

// Provided by the shell (src/core/shell). Modules only read them.
export const SessionCtx = createContext<Session | null>(null);
export const TenantCtx = createContext<TenantContext | null>(null);

export function useSession(): Session {
  const s = useContext(SessionCtx);
  if (!s) throw new Error("useSession outside SessionCtx provider");
  return s;
}

/**
 * Only inside /:org routes. The shell provides every field; `canIn`, `projects` and `projectsWith`
 * are optional in TenantContext only so hand-built contexts (tests) stay valid, and default here to
 * `can`, the selected project and those of the projects where `canIn` holds.
 */
export function useTenant(): TenantContext & Required<Pick<TenantContext, "canIn" | "canOrg" | "projects" | "projectsWith">> {
  const t = useContext(TenantCtx);
  if (!t) throw new Error("useTenant outside an /:org route");
  const canIn = t.canIn ?? ((_: string, p: string) => t.can(p));
  const projects = t.projects ?? (t.project ? [t.project] : []);
  return { ...t, canIn, canOrg: t.canOrg ?? t.can, projects, projectsWith: t.projectsWith ?? ((p) => projects.filter((x) => canIn(x.slug, p))) };
}
