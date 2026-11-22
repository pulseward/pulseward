import { createContext, useContext } from "react";

/** GET /api/v1/auth/session (auth module). */
export type SessionUser = {
  id: string;
  email: string;
  name: string;
  avatarUrl: string | null;
  instanceAdmin: boolean;
  twoFactorEnabled: boolean;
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
  org: Tenant & { role: Role };
  /**
   * The selected project filter (`?project=<slug>` on product views), or the project of project
   * settings (/:org/:project/settings). null = all projects the user may see: send no `project`
   * parameter to OrgWide API routes then; with a project, send `?project=<slug>`.
   */
  project: Tenant | null;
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
   * The org's projects in which `permission` is held (e.g. where the user may create monitors), for
   * project pickers on org-wide pages. Optional so test fixtures may omit it; the shell provides it.
   */
  projectsWith?: (permission: string) => Tenant[];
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

/** Only inside /:org routes. */
export function useTenant(): TenantContext {
  const t = useContext(TenantCtx);
  if (!t) throw new Error("useTenant outside an /:org route");
  return t;
}
