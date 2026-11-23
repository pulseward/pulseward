import { createContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Spinner } from "@a31labs/rax/spinner";
import { api, ApiError, orgPath } from "@/kernel/api";
import { TenantCtx, type Role, type Tenant, type TenantContext } from "@/kernel/context";
import { Frame } from "./frame";
import { NotFound, TwoFactorRequired } from "./pages";
import { lastOrgKey, moduleEnabled, store } from "./routing";

type Disabling = { disabledModules?: string[] };

export type Scope = {
  org: Tenant & Disabling & { role: Role; requireTwoFactor: boolean };
  projects: (Tenant & Disabling)[];
  /** Of the selected project, or of all projects merged by slug when unfiltered. */
  environments: Tenant[];
  /** Org-wide permissions (role and org-wide grants). */
  permissions: string[];
  /** Project-scoped permissions held per project slug (role, org-wide or project grants). */
  projectPermissions: Record<string, string[]>;
};

/** The projects in which a permission is held, e.g. the projects a product shows. */
export const projectsWith = (scope: Scope, permission: string) =>
  scope.projects.filter((p) => scope.permissions.includes(permission) || scope.projectPermissions[p.slug]?.includes(permission));

/** Shell-internal: the loaded org data the sidebar, header and org overview need beyond TenantCtx. */
export const ScopeCtx = createContext<Scope | null>(null);

async function loadScope(org: string, project: string | undefined, signal: AbortSignal): Promise<Scope> {
  const opts = { signal };
  const o = await api<Scope["org"]>(orgPath(org), opts); // first: answers 404 and two_factor_required
  const query = project ? `?project=${encodeURIComponent(project)}` : "";
  const [p, a, e] = await Promise.all([
    api<{ projects: Scope["projects"] }>(`${orgPath(org)}/projects`, opts),
    api<{ permissions: string[]; projects: Record<string, string[]> }>(`${orgPath(org)}/access`, opts),
    // Org-wide: 404 when the user may see no project (or not the selected one): no environments then.
    api<{ environments: Tenant[] }>(`${orgPath(org)}/environments${query}`, opts).catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 404) return { environments: [] };
      throw err;
    }),
  ]);
  if (project && !p.projects.some((x) => x.slug === project)) throw new ApiError(404, "not_found", "Not found");
  return { org: o, projects: p.projects, environments: e.environments, permissions: a.permissions, projectPermissions: a.projects ?? {} };
}

/**
 * Layout route for /:org/**: loads the org, provides TenantCtx and renders the frame. The project
 * is the `?project=` filter of product views, or the :project of project settings.
 */
export function OrgScope() {
  const { org = "", project: projectParam } = useParams();
  const [params] = useSearchParams();
  const project = projectParam ?? (params.get("project") || undefined);
  const key = `${org}/${project ?? ""}`;
  const [state, setState] = useState<{ key: string; scope?: Scope; error?: unknown }>();
  // Bumped by refresh(): reloads in place, the current scope stays visible until the new one arrives.
  const [version, setVersion] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    loadScope(org, project, ac.signal).then(
      (scope) => {
        store.set(lastOrgKey, org);
        setState({ key, scope });
      },
      (error) => {
        if (ac.signal.aborted) return;
        // Never send "/" back to a place that is gone.
        if (error instanceof ApiError && error.status === 404 && !project) store.set(lastOrgKey, null);
        setState({ key, error });
      },
    );
    return () => ac.abort();
  }, [org, project, key, version]);

  const fresh = state?.key === key;
  // While another project of the same org loads, the frame keeps showing the org (no flicker).
  const scope = fresh || state?.key.startsWith(org + "/") ? state?.scope : undefined;
  const env = params.get("env");
  const tenant = useMemo<TenantContext | null>(() => {
    if (!scope) return null;
    const projectTenant = scope.projects.find((p) => p.slug === project) ?? null;
    // Filtered: the project's permissions. Unfiltered: held in at least one project.
    const held = projectTenant ? (scope.projectPermissions[projectTenant.slug] ?? []) : Object.values(scope.projectPermissions).flat();
    return {
      org: scope.org,
      project: projectTenant,
      environment: scope.environments.some((e) => e.slug === env) ? env : null,
      can: (permission) => scope.permissions.includes(permission) || held.includes(permission),
      canIn: (slug, permission) => scope.permissions.includes(permission) || !!scope.projectPermissions[slug]?.includes(permission),
      projects: scope.projects,
      projectsWith: (permission) => projectsWith(scope, permission),
      moduleEnabled: (id) => moduleEnabled(id, scope.org, scope.projects, projectTenant?.slug ?? null),
      refresh: () => setVersion((v) => v + 1),
    };
  }, [scope, project, env]);

  const framed = (children?: ReactNode) =>
    scope && tenant ? (
      <ScopeCtx value={scope}>
        <TenantCtx value={tenant}>
          <Frame>{children}</Frame>
        </TenantCtx>
      </ScopeCtx>
    ) : (
      <Frame>{children}</Frame>
    );

  if (!fresh) return framed(<div className="grid place-items-center py-16"><Spinner /></div>);
  const e = state.error;
  if (!e) return framed();
  if (e instanceof ApiError && e.code === "two_factor_required") return framed(<TwoFactorRequired />);
  if (e instanceof ApiError && e.status === 404) return framed(<NotFound />);
  return framed(<Alert tone="danger" title="Could not load this organization">{e instanceof Error ? e.message : "Something went wrong."}</Alert>);
}
