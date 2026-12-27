// SPDX-License-Identifier: AGPL-3.0-only

import { useContext, useEffect, useState, type ReactNode } from "react";
import { Navigate, Outlet, useLocation } from "react-router";
import { useParam } from "@/kernel/url-state";
import { ChevronDown } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { RailShell, type RailSubnavItem } from "@a31labs/rax/rail-shell";
import { Select } from "@a31labs/rax/select";
import { TenantCtx, useSession } from "@/kernel/context";
import { modules } from "@/modules";
import { InterfaceSettings, SidebarFooter } from "./about";
import { ProductDisabled } from "./disabled";
import { NavSheet } from "./nav-sheet";
import { ChooseProject } from "./pages";
import { activeModule } from "./routing";
import { Brand, phoneRail, railNav, TopBar, TopBarActions } from "./sidebar";
import { instanceName } from "@/kernel/instance";
import { usePhone } from "@/kernel/media";
import { ScopeCtx } from "./scope";

/**
 * The signed-in frame (rax RailShell): a top bar with the context pickers (organization / scope (all projects or one) /
 * product / page) and the user menu, a rail with overview, connect, the products and settings (a bottom tab bar on
 * phones), the current section's pages beside it (a row above the page below 1024px, a button with a sheet on phones),
 * and the page.
 * `children` replaces the routed page (loading and error states).
 */
export function Frame({ children }: { children?: ReactNode }) {
  const { user } = useSession();
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const [collapsed, setCollapsed] = useCollapsed();
  const phone = usePhone();
  // The scrolling row of pages (640 to 1023px) starts at the current one; only sideways, so the page never jumps.
  useEffect(() => {
    const link = document.querySelector("[data-subnav-current]");
    const row = link?.closest("nav");
    if (!link || !row) return;
    const l = link.getBoundingClientRect();
    const r = row.getBoundingClientRect();
    row.scrollLeft += l.left - r.left - (r.width - l.width) / 2;
  }, [pathname, tenant?.org.slug]);
  const nav = railNav(tenant, scope, pathname, user?.instanceAdmin);
  // "WEB-12 - Issues - Errors - Acme - Pulseward": tabs, history and screen readers tell the pages apart.
  const pageName = [...(nav.subnav?.items ?? []), ...(nav.subnav?.groups ?? []).flatMap((g) => g.items)].find((i) => i.current)?.label;
  const section = nav.subnav?.title ?? [...nav.rail, ...nav.railEnd].find((i) => i.current)?.label;
  const shortId = /\/([A-Z0-9-]+-\d+)$/.exec(pathname)?.[1];
  const title = [...new Set([shortId, pageName, section, tenant?.org.name, instanceName])].filter(Boolean).join(" - ");
  useEffect(() => {
    document.title = title;
    return () => void (document.title = instanceName);
  }, [title]);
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
  const { railEnd } = phoneRail(nav, phone);
  // Phones: a button for the section's pages. The overview's (untitled) only repeat the projects of the top bar.
  const pages = phone && nav.subnav?.title ? [{ items: nav.subnav.items ?? [] }, ...(nav.subnav.groups ?? [])] : undefined;
  const environment = module && tenant && scope;
  const mark = (items: RailSubnavItem[] = []) => items.map((i) => (i.current ? { ...i, attrs: { "data-subnav-current": "" } } : i));
  // The version line sits at the bottom of the section's pages.
  const subnav = !phone && nav.subnav && { ...nav.subnav, items: mark(nav.subnav.items), groups: nav.subnav.groups?.map((g) => ({ ...g, items: mark(g.items) })), footer: <SidebarFooter />, collapsedFooter: <InterfaceSettings /> };

  return (
    <>
    <Button className="fixed top-2 left-2 z-30 not-focus-visible:sr-only" onClick={() => document.getElementById("content")?.focus()}>
      Skip to content
    </Button>
    <RailShell className="bg-bg" brand={<Brand />} context={<TopBar />} actions={<TopBarActions />} rail={nav.rail} railEnd={railEnd} subnav={subnav || undefined} subnavCollapsible subnavCollapsed={collapsed} onSubnavCollapsedChange={setCollapsed}>
      <div id="content" tabIndex={-1} className="outline-none">
      {/* The top bar has the environment from 1024px; below, it sits above the page, on phones beside the pages. */}
      {(pages || environment) && (
        <div className="mb-4 grid auto-cols-fr grid-flow-col gap-2 lg:hidden">
          {pages && (
            <NavSheet
              title={nav.subnav!.title!}
              groups={pages.map((g) => ({ ...g, items: g.items.map((i) => ({ label: i.label, to: i.href, icon: i.icon, current: i.current })) }))}
              trigger={(open) => <PagesButton current={pages.flatMap((g) => g.items).find((i) => i.current)} title={nav.subnav!.title!} onClick={open} />}
            />
          )}
          {environment && (
            <div className="min-w-0">
              <EnvironmentSelect environments={scope.environments} current={tenant.environment} />
            </div>
          )}
        </div>
      )}
      {page ?? <Outlet />}
      </div>
      {/* Without a subnav, and below 1024px where the subnav is a row, the page ends with it. */}
      <footer className={subnav ? "mt-12 border-t border-line pt-3 lg:hidden" : "mt-12 border-t border-line pt-3"}>
        <SidebarFooter />
      </footer>
    </RailShell>
    </>
  );
}

/** Names the current page of the section; opens the sheet with all of them. */
function PagesButton({ current, title, onClick }: { current?: RailSubnavItem; title: string; onClick: () => void }) {
  return (
    <Button variant="secondary" className="min-w-0" aria-haspopup="dialog" aria-label={`${title} pages: ${current?.label ?? title}`} onClick={onClick}>
      {current?.icon}
      <span className="min-w-0 flex-1 truncate text-left">{current?.label ?? title}</span>
      <ChevronDown aria-hidden />
    </Button>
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
