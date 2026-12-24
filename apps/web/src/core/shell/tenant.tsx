// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Spinner } from "@a31labs/rax/spinner";
import { api, ApiError, orgPath } from "@/kernel/api";
import { TenantCtx, type Tenant, type TenantContext } from "@/kernel/context";
import { Frame } from "./frame";
import { NotFound, TwoFactorRequired } from "./pages";
import { lastOrgKey, moduleEnabled, store } from "./routing";
import { projectsWith, ScopeCtx, type Scope } from "./scope";

type OrgPart = Omit<Scope, "environments">;

function loadEnvironments(org: string, project: string | undefined, signal: AbortSignal) {
  const query = project ? `?project=${encodeURIComponent(project)}` : "";
  // Org-wide: 404 when the user may see no project (or not the selected one): no environments then.
  return api<{ environments: Tenant[] }>(`${orgPath(org)}/environments${query}`, { signal }).then(
    (e) => e.environments,
    (err: unknown) => {
      if (err instanceof ApiError && err.status === 404) return [];
      throw err;
    },
  );
}

function loadOrgPart(org: string, signal: AbortSignal): Promise<OrgPart> {
  const opts = { signal };
  const o = api<Scope["org"]>(orgPath(org), opts);
  const p = api<{ projects: Scope["projects"] }>(`${orgPath(org)}/projects`, opts);
  const a = api<{ permissions: string[]; projects: Record<string, string[]> }>(`${orgPath(org)}/access`, opts);
  p.catch(() => {}); // read after the org (its 404 and two_factor_required win); no unhandled rejection meanwhile
  a.catch(() => {});
  return o.then(async (data) => {
    const [pp, aa] = await Promise.all([p, a]);
    return { org: data, projects: pp.projects, permissions: aa.permissions, projectPermissions: aa.projects };
  });
}

/** All requests at once. `base` (the same org's last scope) skips org, projects and access when only the project filter changed. */
async function loadScope(org: string, project: string | undefined, signal: AbortSignal, base?: OrgPart): Promise<Scope> {
  const reuse = base && (!project || base.projects.some((x) => x.slug === project));
  const part = reuse ? base : loadOrgPart(org, signal);
  const envs = loadEnvironments(org, project, signal);
  envs.catch(() => {});
  const s = await part;
  if (project && !s.projects.some((x) => x.slug === project)) throw new ApiError(404, "not_found", "Not found");
  return { ...s, environments: await envs };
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

  // The last loaded scope: switching the project filter within it reloads only the environments.
  const last = useRef<{ org: string; version: number; scope: Scope } | null>(null);

  useEffect(() => {
    const ac = new AbortController();
    const base = last.current?.org === org && last.current.version === version ? last.current.scope : undefined;
    loadScope(org, project, ac.signal, base).then(
      (scope) => {
        store.set(lastOrgKey, org);
        last.current = { org, version, scope };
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
  const scope = fresh || state?.key.startsWith(org + "/") ? state.scope : undefined;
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
      canOrg: (permission) => scope.permissions.includes(permission),
      projects: scope.projects,
      projectsWith: (permission) => projectsWith(scope, permission),
      moduleEnabled: (id) => moduleEnabled(id, scope.org, scope.projects, projectTenant?.slug ?? null),
      refresh: () => setVersion((v) => v + 1),
    };
  }, [scope, project, env]);

  // Always the same element tree, empty contexts while loading: a changing root would remount the frame (sidebar state, org picker request).
  const framed = (children?: ReactNode) => (
    <ScopeCtx value={tenant ? scope! : null}>
      <TenantCtx value={tenant}>
        <Frame>{children}</Frame>
      </TenantCtx>
    </ScopeCtx>
  );

  if (!fresh) return framed(<div className="grid place-items-center py-16"><Spinner /></div>);
  const e = state.error;
  if (!e) return framed();
  if (e instanceof ApiError && e.code === "two_factor_required") return framed(<TwoFactorRequired />);
  if (e instanceof ApiError && e.status === 404) return framed(<NotFound />);
  return framed(<Alert tone="danger" title="Could not load this organization">{e instanceof Error ? e.message : "Something went wrong."}</Alert>);
}
