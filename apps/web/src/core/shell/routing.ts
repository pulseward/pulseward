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
export const lastProjectKey = (org: string) => `pulseward:project:${org}`;

/** Target of "/": the last used org (or the first), then its last used project. */
export function rootTarget(orgs: { slug: string }[], get: (key: string) => string | null): string {
  if (orgs.length === 0) return "/new";
  const last = get(lastOrgKey);
  const org = orgs.find((o) => o.slug === last)?.slug ?? orgs[0]!.slug;
  const project = get(lastProjectKey(org));
  return project ? `/${org}/${project}` : `/${org}`;
}

/** Appends the selected environment to a dashboard link, so it survives navigation. */
export const withEnv = (path: string, env: string | null) => (env ? `${path}?env=${encodeURIComponent(env)}` : path);

export const visibleModules = (modules: ModuleDef[], can: (p: string) => boolean) => modules.filter((m) => can(m.viewPermission));

export const visibleNav = (m: ModuleDef, can: (p: string) => boolean) => m.nav.filter((n) => !n.permission || can(n.permission));

/** The module and nav entry a path inside /:org/:project points at. */
export function activeModule(modules: ModuleDef[], pathname: string, org: string, project: string) {
  const rest = pathname.slice(`/${org}/${project}/`.length).replace(/\/+$/, "");
  const [id, ...sub] = rest.split("/");
  const module = modules.find((m) => m.id === id);
  const subPath = sub.join("/");
  // The longest matching entry wins, so "issues/123" marks "Issues" and "" only marks the home page.
  const entry = module?.nav
    .filter((n) => subPath === n.path || (n.path !== "" && subPath.startsWith(n.path + "/")))
    .sort((a, b) => b.path.length - a.path.length)[0];
  return { module, entry };
}
