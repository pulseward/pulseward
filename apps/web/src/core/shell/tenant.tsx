import { createContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Spinner } from "@a31labs/rax/spinner";
import { api, ApiError, orgPath, projectPath } from "@/kernel/api";
import { TenantCtx, type Role, type Tenant, type TenantContext } from "@/kernel/context";
import { Frame } from "./frame";
import { NotFound, TwoFactorRequired } from "./pages";
import { lastOrgKey, lastProjectKey, store } from "./routing";

export type Scope = {
  org: Tenant & { role: Role; requireTwoFactor: boolean };
  projects: Tenant[];
  environments: Tenant[];
  permissions: string[];
};

/** Shell-internal: the loaded org data the sidebar, header and org overview need beyond TenantCtx. */
export const ScopeCtx = createContext<Scope | null>(null);

async function loadScope(org: string, project: string | undefined, signal: AbortSignal): Promise<Scope> {
  const opts = { signal };
  const o = await api<Scope["org"]>(orgPath(org), opts); // first: answers 404 and two_factor_required
  const query = project ? `?project=${encodeURIComponent(project)}` : "";
  const [p, a, e] = await Promise.all([
    api<{ projects: Tenant[] }>(`${orgPath(org)}/projects`, opts),
    api<{ permissions: string[] }>(`${orgPath(org)}/access${query}`, opts),
    project ? api<{ environments: Tenant[] }>(`${projectPath(org, project)}/environments`, opts) : { environments: [] },
  ]);
  if (project && !p.projects.some((x) => x.slug === project)) throw new ApiError(404, "not_found", "Not found");
  return { org: o, projects: p.projects, environments: e.environments, permissions: a.permissions };
}

/** Layout route for /:org/**: loads the org (and project), provides TenantCtx and renders the frame. */
export function OrgScope() {
  const { org = "", project } = useParams();
  const [params] = useSearchParams();
  const key = `${org}/${project ?? ""}`;
  const [state, setState] = useState<{ key: string; scope?: Scope; error?: unknown }>();
  // Bumped by refresh(): reloads in place, the current scope stays visible until the new one arrives.
  const [version, setVersion] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    loadScope(org, project, ac.signal).then(
      (scope) => {
        store.set(lastOrgKey, org);
        if (project) store.set(lastProjectKey(org), project);
        setState({ key, scope });
      },
      (error) => {
        if (ac.signal.aborted) return;
        // Never send "/" back to a place that is gone.
        if (error instanceof ApiError && error.status === 404) store.set(project ? lastProjectKey(org) : lastOrgKey, null);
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
    return {
      org: scope.org,
      project: projectTenant,
      environment: projectTenant && scope.environments.some((e) => e.slug === env) ? env : null,
      can: (permission) => scope.permissions.includes(permission),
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
