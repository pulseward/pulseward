// SPDX-License-Identifier: AGPL-3.0-only

import { useContext, useState, type ReactNode } from "react";
import { Navigate, Outlet, useLocation } from "react-router";
import { useParam } from "@/kernel/url-state";
import { RailShell } from "@a31labs/rax/rail-shell";
import { Select } from "@a31labs/rax/select";
import { TenantCtx, useSession } from "@/kernel/context";
import { modules } from "@/modules";
import { InterfaceSettings, SidebarFooter } from "./about";
import { ProductDisabled } from "./disabled";
import { ChooseProject } from "./pages";
import { activeModule } from "./routing";
import { Brand, phoneRail, railNav, TopBar, TopBarActions } from "./sidebar";
import { usePhone } from "@/kernel/media";
import { ScopeCtx } from "./scope";

/**
 * The signed-in frame (rax RailShell): a top bar with the context pickers (organization / scope (all projects or one) /
 * product / page) and the user menu, a rail with overview, connect, the products and settings (a bottom tab bar on
 * phones), the current section's pages beside it (a row above the page below 1024px), and the page.
 * `children` replaces the routed page (loading and error states).
 */
export function Frame({ children }: { children?: ReactNode }) {
  const { user } = useSession();
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const [collapsed, setCollapsed] = useCollapsed();
  const phone = usePhone();
  // Signed out (only /invite/:token gets here): the page without navigation.
  if (!user) return <main className="min-h-dvh bg-bg px-4 py-6">{children ?? <Outlet />}</main>;

  const org = tenant?.org;
  const { module, entry } = org ? activeModule(modules, pathname, org.slug) : { module: undefined, entry: undefined };
  // Pages that need one project (modules not yet org-wide, per-project configuration) ask for it.
  // A product the selected project disables (e.g. after switching projects) leads to the project's overview;
  // otherwise a disabled product's URL opened directly says so instead of rendering the product.
  const disabled = module && tenant && scope && tenant.moduleEnabled?.(module.id) === false;
  const page =
    children ??
    (disabled && tenant.project && !org?.disabledModules?.includes(module.id) ? (
      <Navigate to={`/${org?.slug}/${tenant.project.slug}`} replace />
    ) : disabled ? (
      <ProductDisabled module={module} />
    ) : module && tenant && scope && !tenant.project && (!module.orgWide || entry?.project) ? (
      <ChooseProject module={module} />
    ) : undefined);
  const nav = railNav(tenant, scope, pathname, user?.instanceAdmin);
  const { railEnd } = phoneRail(nav, phone);
  // The version line sits at the bottom of the section's pages.
  const subnav = nav.subnav && { ...nav.subnav, footer: <SidebarFooter />, collapsedFooter: <InterfaceSettings /> };

  return (
    <RailShell className="bg-bg" brand={<Brand />} context={<TopBar />} actions={<TopBarActions />} rail={nav.rail} railEnd={railEnd} subnav={subnav} subnavCollapsible subnavCollapsed={collapsed} onSubnavCollapsedChange={setCollapsed}>
      {/* The top bar has the environment from 768px; below, it sits above the page. */}
      {module && tenant && scope && (
        <div className="mb-4 md:hidden">
          <EnvironmentSelect environments={scope.environments} current={tenant.environment} />
        </div>
      )}
      {page ?? <Outlet />}
      {/* Without a subnav, and below 1024px where the subnav is a row, the page ends with it. */}
      <footer className={subnav ? "mt-12 border-t border-line pt-3 lg:hidden" : "mt-12 border-t border-line pt-3"}>
        <SidebarFooter />
      </footer>
    </RailShell>
  );
}

/** The selected environment, kept in the `env` query parameter. */
function EnvironmentSelect({ environments, current }: { environments: { slug: string; name: string }[]; current: string | null }) {
  const { set } = useParam();
  return (
    <Select
      aria-label="Environment"
      value={current ?? ""}
      items={[{ value: "", label: "All environments" }, ...environments.map((e) => ({ value: e.slug, label: e.name }))]}
      onValueChange={(v) => set({ env: v })}
    />
  );
}

const collapsedKey = "pulseward:subnav-collapsed";

/** Whether the subnav is collapsed to its icons, kept per browser. */
function useCollapsed(): [boolean, (v: boolean) => void] {
  const [collapsed, setState] = useState(() => {
    try {
      return localStorage.getItem(collapsedKey) === "1";
    } catch {
      return false;
    }
  });
  const set = (v: boolean) => {
    setState(v);
    try {
      if (v) localStorage.setItem(collapsedKey, "1");
      else localStorage.removeItem(collapsedKey);
    } catch {
      // ponytail: storage blocked, the state then lasts until reload
    }
  };
  return [collapsed, set];
}
