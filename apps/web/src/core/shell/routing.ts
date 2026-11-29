// SPDX-License-Identifier: AGPL-3.0-only

// Pure routing decisions of the shell, kept free of React so they are easy to test.
import type { ModuleDef } from "@/kernel/module";
import type { Disabling } from "./scope";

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

/** The products the user may see and that are enabled for the current view (TenantContext.moduleEnabled). */
export const visibleModules = (modules: ModuleDef[], can: (p: string) => boolean, enabled: (id: string) => boolean = () => true) =>
  modules.filter((m) => can(m.viewPermission) && enabled(m.id));

/**
 * Whether product `id` is enabled for a view (the rule behind TenantContext.moduleEnabled): off when
 * the org disables it; with a project selected, off when that project disables it; unfiltered (no
 * project), off only when the org has projects and every one of them disables it.
 */
export function moduleEnabled(id: string, org: Disabling, projects: (Disabling & { slug: string })[], project: string | null) {
  if (org.disabledModules?.includes(id)) return false;
  const off = (p: Disabling | undefined) => !!p?.disabledModules?.includes(id);
  if (project) return !off(projects.find((p) => p.slug === project));
  return projects.length === 0 || !projects.every(off);
}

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
 * query. null for paths that are not a product view (/:org/:project itself is the project overview).
 */
export function legacyTarget(modules: ModuleDef[], pathname: string, search: string, org: string, project: string) {
  const rest = pathname.slice(`/${org}/${project}`.length).replace(/^\/+|\/+$/g, "");
  if (!modules.some((m) => m.id === rest.split("/")[0])) return null;
  const q = new URLSearchParams(search);
  q.set("project", project);
  return `/${org}/${rest}?${q.toString()}`;
}

/** The link of an overview figure: its path inside /:org/<module> ("events?outcome=failed"), filtered to `project`. */
export function summaryHref(org: string, module: string, path: string, project: string | null) {
  const [p = "", query = ""] = path.split("?");
  const q = new URLSearchParams(query);
  if (project) q.set("project", project);
  const s = q.toString();
  return `/${org}/${module}${p ? `/${p}` : ""}${s ? `?${s}` : ""}`;
}
