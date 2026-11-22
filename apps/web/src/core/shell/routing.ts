// Pure routing decisions of the shell, kept free of React so they are easy to test.
import type { ModuleDef } from "@/kernel/module";

type SessionState = { user: unknown; needsSetup: boolean };

/** Where a signed-in-only page must send the visitor instead, or null to render it. */
export function guardRedirect(s: SessionState, pathname: string, search: string): string | null {
  // The /setup and /login checks only prevent loops while the auth area has not mounted those pages.
  if (s.needsSetup) return pathname === "/setup" ? null : "/setup";
  if (s.user) return null;
  if (pathname.startsWith("/invite/") || pathname.startsWith("/login")) return null; // the invite page handles signed-out visitors
  return `/login?redirect=${encodeURIComponent(pathname + search)}`;
}

/** localStorage, but never throwing (private windows, blocked storage). */
export const store = {
  get(key: string): string | null {
    try {
      return localStorage.getItem(key);
    } catch {
      return null;
    }
  },
  set(key: string, value: string | null) {
    try {
      if (value === null) localStorage.removeItem(key);
      else localStorage.setItem(key, value);
    } catch {
      // ponytail: remembering the last org/project is a convenience; losing it is fine.
    }
  },
};
export const lastOrgKey = "pulseward:org";

/** Target of "/": the last used org, else the first. */
export function rootTarget(orgs: { slug: string }[], get: (key: string) => string | null): string {
  if (orgs.length === 0) return "/new";
  const last = get(lastOrgKey);
  return `/${orgs.find((o) => o.slug === last)?.slug ?? orgs[0]!.slug}`;
}

/**
 * A dashboard link keeping the product view's filters: the project filter (`project`) and the
 * environment (`env`). null drops a filter.
 */
export function withFilters(path: string, f: { project?: string | null; env?: string | null }) {
  const q = new URLSearchParams();
  if (f.project) q.set("project", f.project);
  if (f.env) q.set("env", f.env);
  const s = q.toString();
  return s ? `${path}?${s}` : path;
}

/** Appends the selected environment to a dashboard link, so it survives navigation. */
export const withEnv = (path: string, env: string | null) => withFilters(path, { env });

export const visibleModules = (modules: ModuleDef[], can: (p: string) => boolean) => modules.filter((m) => can(m.viewPermission));

export const visibleNav = (m: ModuleDef, can: (p: string) => boolean) => m.nav.filter((n) => !n.permission || can(n.permission));

/** The module and nav entry a path inside /:org points at (/:org/<module>/...). */
export function activeModule(modules: ModuleDef[], pathname: string, org: string) {
  const rest = pathname.slice(`/${org}/`.length).replace(/\/+$/, "");
  const [id, ...sub] = rest.split("/");
  const module = modules.find((m) => m.id === id);
  const subPath = sub.join("/");
  // The longest matching entry wins, so "issues/123" marks "Issues" and "" only marks the home page.
  const entry = module?.nav
    .filter((n) => subPath === n.path || (n.path !== "" && subPath.startsWith(n.path + "/")))
    .sort((a, b) => b.path.length - a.path.length)[0];
  return { module, entry };
}

/**
 * Where a project-style URL of the old model (/:org/:project/<module>/...) now lives: the org-wide
 * product view with the project as filter (/:org/<module>/...?project=:project), keeping the
 * query. /:org/:project alone opens `home` (the first product the user may see) filtered to the
 * project. null for paths that are not a product view.
 */
export function legacyTarget(modules: ModuleDef[], pathname: string, search: string, org: string, project: string, home: string | undefined) {
  const rest = pathname.slice(`/${org}/${project}`.length).replace(/^\/+|\/+$/g, "");
  const id = rest.split("/")[0] || home;
  if (!id || !modules.some((m) => m.id === id)) return null;
  const q = new URLSearchParams(search);
  q.set("project", project);
  return `/${org}/${rest || id}?${q.toString()}`;
}
