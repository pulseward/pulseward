// SPDX-License-Identifier: AGPL-3.0-only

import { useContext, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { Building2, ChevronDown, FolderKanban, Globe, Inbox, Layers, LayoutGrid, Plug, Settings, UserRound } from "lucide-react";
import { Avatar } from "@a31labs/rax/avatar";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import type { RailItem, RailShellProps } from "@a31labs/rax/rail-shell";
import { ThemeToggle, useMode } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { useApi } from "@/kernel/data";
import { usePhone } from "@/kernel/media";
import { useInstall } from "@/kernel/pwa";
import { TenantCtx, useSession, type Tenant, type TenantContext } from "@/kernel/context";
import { modules } from "@/modules";
import { accountPages } from "./account-nav";
import { CommandPalette } from "./command-palette";
import { LogoMark } from "./logo";
import { NavSheet } from "./nav-sheet";
import { NotificationBell } from "./notifications";
import { activeModule, visibleModules, visibleNav, withFilters } from "./routing";
import { projectsWith, ScopeCtx, type Scope } from "./scope";

type Nav = { rail: RailItem[]; railEnd: RailItem[]; subnav?: RailShellProps["subnav"] };

/**
 * The rail (overview, inbox, connect, the products, settings) and the subnav of the current section:
 * a product's pages, the projects under the overview, or the account pages outside an org.
 */
export function railNav(tenant: TenantContext | null, scope: Scope | null, pathname: string, instanceAdmin = false): Nav {
  const accountNav = accountPages(instanceAdmin);
  if (!tenant) {
    const account = pathname.startsWith("/account");
    return {
      rail: [
        { label: "Overview", href: "/", icon: <LayoutGrid />, current: !account },
        { label: "Account", href: "/account/profile", icon: <UserRound />, current: account },
      ],
      railEnd: [],
      subnav: account
        ? { title: "Account", items: accountNav.map((n) => ({ label: n.label, href: `/account/${n.path}`, icon: <n.icon />, current: pathname.startsWith(`/account/${n.path}`) })) }
        : undefined,
    };
  }
  const { org, project, environment: env, can } = tenant;
  const base = `/${org.slug}`;
  const { module, entry } = activeModule(modules, pathname, org.slug);
  const products = visibleModules(modules, can, tenant.moduleEnabled);
  const shown = module && products.includes(module) ? module : undefined;
  const connectPage = pathname === `${base}/connect`;
  const inboxPage = pathname === `${base}/inbox`;
  // Project settings belong to Settings, beside the organization's.
  const projectSettings = /^\/[^/]+\/[^/]+\/settings(\/|$)/.test(pathname);
  const settingsPage = pathname.startsWith(`${base}/settings`) || projectSettings;
  // The account pages, mounted inside the org's Settings.
  const accountPage = pathname.startsWith(`${base}/settings/account`);
  // Everything else under the org (overviews, entity pages) belongs to the overview.
  const overview = !module && !settingsPage && !connectPage && !inboxPage;

  // The project settings the user may open: environments or keys, as on the settings pages.
  const settingsProjects = (scope?.projects ?? []).filter((p) => ["tenancy.environments.manage", "tenancy.keys.manage"].some((k) => scope!.permissions.includes(k) || scope!.projectPermissions[p.slug]?.includes(k)));
  const orgSettings = can("tenancy.members.view");
  const settingsHref = orgSettings ? `${base}/settings` : settingsProjects[0] && `${base}/${(settingsProjects.find((p) => p.slug === project?.slug) ?? settingsProjects[0]).slug}/settings`;

  const rail: RailItem[] = [
    { label: "Overview", href: project ? `${base}/${project.slug}` : base, icon: <LayoutGrid />, current: overview },
    { label: "Inbox", href: withFilters(`${base}/inbox`, { project: project?.slug }), icon: <Inbox />, current: inboxPage },
    // A line sets the products apart from the overview.
    ...products.map((m, i) => ({ label: m.label, href: withFilters(`${base}/${m.id}`, { project: project?.slug, env: shown ? env : null }), icon: <m.icon />, current: m === shown, divider: i === 0 })),
  ];
  const railEnd: RailItem[] = [
    { label: "Connect", href: withFilters(`${base}/connect`, { project: project?.slug }), icon: <Plug />, current: connectPage },
    // Everyone has account settings, so Settings is always there.
    { label: "Settings", href: settingsHref || `${base}/settings/account/profile`, icon: <Settings />, current: settingsPage },
  ];

  let subnav: Nav["subnav"];
  if (shown) {
    // The same order in every product: its data pages, then "Configure", then Connect.
    const item = (n: (typeof shown.nav)[number]) => ({
      label: n.label,
      href: withFilters(`${base}/${shown.id}${n.path ? `/${n.path}` : ""}`, { project: project?.slug, env }),
      icon: n.icon ? <n.icon /> : undefined,
      current: n === entry,
    });
    const nav = visibleNav(shown, can);
    const connect = nav.filter((n) => n.path === "connect");
    const configure = nav.filter((n) => n.settings && n.path !== "connect");
    subnav = {
      title: shown.label,
      items: nav.filter((n) => !n.settings && n.path !== "connect").map(item),
      groups: [{ label: "Configure", items: configure.map(item) }, { items: connect.map(item) }],
    };
  } else if (overview && scope) {
    subnav = {
      items: [{ label: "All projects", href: base, icon: <Layers />, current: pathname === base }],
      groups: [{ label: "Projects", items: scope.projects.map((p) => ({ label: p.name, href: `${base}/${p.slug}`, icon: <FolderKanban />, current: pathname === `${base}/${p.slug}` })) }],
    };
  } else if (settingsPage) {
    subnav = {
      title: "Settings",
      items: orgSettings ? [{ label: "Organization", href: `${base}/settings`, icon: <Building2 />, current: pathname.startsWith(`${base}/settings`) && !accountPage }] : [],
      groups: [
        {
          label: "Projects",
          items: settingsProjects.map((p) => ({ label: p.name, href: `${base}/${p.slug}/settings`, icon: <FolderKanban />, current: pathname.startsWith(`${base}/${p.slug}/settings`) })),
        },
        {
          label: "Account",
          items: accountNav.map((n) => ({ label: n.label, href: `${base}/settings/account/${n.path}`, icon: <n.icon />, current: pathname.startsWith(`${base}/settings/account/${n.path}`) })),
        },
      ],
    };
  }
  return { rail, railEnd, subnav };
}

/** Rail items a phone's bottom bar shows before Connect and Settings move into the user menu. */
const PHONE_RAIL_MAX = 6;

/** On a crowded phone bottom bar, Connect and Settings (unless current) go to the user menu (`moved`). */
export function phoneRail(nav: Nav, phone: boolean): { railEnd: RailItem[]; moved: RailItem[] } {
  if (!phone || nav.rail.length + nav.railEnd.length <= PHONE_RAIL_MAX) return { railEnd: nav.railEnd, moved: [] };
  return { railEnd: nav.railEnd.filter((i) => i.current), moved: nav.railEnd.filter((i) => !i.current) };
}

/** The path Organization / Scope / Product / Page as pickers; on phones one button with a sheet for project and organization. */
export function TopBar() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname, search } = useLocation();
  const phone = usePhone();
  // ponytail: the picker just stays empty on errors; the page itself reports load errors
  const orgs = useApi<{ orgs: Tenant[] }>("/api/v1/orgs").data?.orgs ?? [];
  const org = tenant?.org;
  const project = tenant?.project ?? null;
  const env = tenant?.environment ?? null;
  const can = tenant?.can ?? (() => false);
  const active = org ? activeModule(modules, pathname, org.slug) : { module: undefined, entry: undefined };
  // The project overview (/:org/:project) and project settings (/:org/:project/settings).
  const projectPage = !!(org && project && (pathname === `/${org.slug}/${project.slug}` || pathname.startsWith(`/${org.slug}/${project.slug}/`)));
  const projectSettings = projectPage && pathname.startsWith(`/${org!.slug}/${project!.slug}/settings`);

  let page: string | undefined;
  if (!org) page = pathname.startsWith("/account") ? "Account" : undefined;
  else if (pathname.startsWith(`/${org.slug}/settings/account`)) page = "Account";
  else if (pathname.startsWith(`/${org.slug}/settings`)) page = "Organization settings";
  else if (projectSettings) page = "Project settings";
  else if (active.module) page = active.entry?.label ?? active.module.label;
  else if (pathname.startsWith(`/${org.slug}/ip/`)) page = "IP address";
  else if (pathname.startsWith(`/${org.slug}/user/`)) page = "User";
  else if (pathname.startsWith(`/${org.slug}/connect`)) page = "Connect";
  else if (pathname === `/${org.slug}/inbox`) page = "Inbox";
  else page = "Overview";

  const orgItems: PickerItem[] = [
    ...orgs.map((o) => ({ label: o.name, icon: <Building2 aria-hidden />, current: o.slug === org?.slug, to: `/${o.slug}` })),
    { label: "Create organization", to: "/new" },
  ];
  let scopeItems: PickerItem[] = [];
  const crumbs: ReactNode[] = [];
  // The scope (all projects or one) comes right after the org, so the path reads Org / Scope / Product / Page.
  // It is shown wherever a page can show either: overviews, products, project settings.
  const orgOverview = !!org && pathname.replace(/\/+$/, "") === `/${org.slug}`;
  const inbox = !!org && pathname === `/${org.slug}/inbox`;
  if (org && scope && (active.module || projectPage || orgOverview || inbox)) {
    const m = active.module;
    let to: (slug: string | null) => string;
    if (m) {
      // Switching the filter on a detail page (an issue of one project) goes back to its list.
      const listPath = `/${org.slug}/${m.id}${active.entry?.path ? `/${active.entry.path}` : ""}`;
      to = (slug) => {
        if (pathname.replace(/\/+$/, "") !== listPath) return withFilters(listPath, { project: slug, env });
        const q = new URLSearchParams(search);
        q.delete("cursor");
        if (slug) q.set("project", slug);
        else q.delete("project");
        return q.size ? `${listPath}?${q.toString()}` : listPath;
      };
    } else if (inbox) {
      to = (slug) => {
        const q = new URLSearchParams(search);
        if (slug) q.set("project", slug);
        else q.delete("project");
        return q.size ? `${pathname}?${q.toString()}` : pathname;
      };
    } else {
      // Overviews: "All projects" is the org overview, a project its overview (or its settings from there).
      to = (slug) => (slug ? `/${org.slug}/${slug}${projectSettings ? "/settings" : ""}` : `/${org.slug}`);
    }
    scopeItems = [
      { label: "All projects", description: `Everything in ${org.name}`, icon: <Layers aria-hidden />, current: !project, to: to(null) },
      ...(m ? projectsWith(scope, m.viewPermission) : scope.projects).map((p) => ({
        label: p.name,
        icon: <FolderKanban aria-hidden />,
        current: p.slug === project?.slug,
        to: to(p.slug),
      })),
      ...(can("tenancy.projects.manage") ? [{ label: "Create project", to: `/${org.slug}/settings/projects?new` }] : []),
    ];
    crumbs.push(
      <Picker
        key="project"
        name="Project"
        // A selected project is a filter: a soft fill, so it never looks like the neutral "All projects".
        selected={!!project}
        icon={project ? <FolderKanban aria-hidden /> : <Layers aria-hidden />}
        value={project?.name ?? "All projects"}
        items={scopeItems}
      />,
    );
  }
  if (phone) {
    const scopeName = scopeItems.length ? (project?.name ?? "All projects") : undefined;
    const orgName = org?.name ?? "Organizations";
    return (
      <NavSheet
        title={scopeName ? "Switch project" : "Switch organization"}
        groups={[
          { label: "Projects", items: scopeItems },
          { label: "Organizations", items: orgItems },
        ]}
        trigger={(open) => (
          <button
            type="button"
            onClick={open}
            aria-haspopup="dialog"
            aria-label={scopeName ? `Project: ${scopeName}, organization: ${orgName}` : `Organization: ${orgName}`}
            className="flex min-h-11 min-w-0 items-center gap-2 rounded-ctl pr-2 text-left hover:bg-surface-2"
          >
            <span className="grid min-w-0 leading-tight">
              {scopeName && <span className="truncate text-xs text-ink-2">{orgName}</span>}
              <span className="truncate text-sm font-semibold text-ink">{scopeName ?? orgName}</span>
            </span>
            <ChevronDown aria-hidden className="size-4 shrink-0 text-ink-2" />
          </button>
        )}
      />
    );
  }
  // Entity pages (IP, user) span the products; overviews and settings list the products in the sidebar.
  if (org && scope && active.module) {
    const Icon = active.module.icon;
    crumbs.push(
      <Picker
        key="product"
        name="Product"
        icon={<Icon aria-hidden />}
        value={active.module.label}
        items={visibleModules(modules, can, tenant.moduleEnabled).map((m) => ({
          label: m.label,
          description: m.description,
          icon: <m.icon aria-hidden />,
          current: m === active.module,
          // Keep the project filter and environment when switching product.
          to: withFilters(`/${org.slug}/${m.id}`, { project: project?.slug, env }),
        }))}
      />,
    );
  }
  // Below 1280px the product picker gives its room to the names before it; the rail switches products.
  // Below 1024px the organization is its icon alone when the scope picker stands next to it.
  crumbs.unshift(<Picker key="org" name="Organization" short={scopeItems.length > 0} icon={<Building2 aria-hidden />} value={org?.name ?? "Organizations"} items={orgItems} />);

  return (
    <>
      {crumbs.map((c, i) => (
        <span key={i} className={i < 2 ? "flex min-w-0 items-center gap-1" : "hidden min-w-0 items-center gap-1 xl:flex"}>
          {i > 0 && (
            <span aria-hidden className="hidden text-ink-3 lg:inline">
              /
            </span>
          )}
          {c}
        </span>
      ))}
      {page && page !== active.module?.label && (
        <span className="hidden items-center gap-1 lg:flex">
          <span aria-hidden className="text-ink-3">
            /
          </span>
          <span className="truncate px-2 font-semibold whitespace-nowrap" aria-current="page">
            {page}
          </span>
        </span>
      )}
    </>
  );
}

/** The logo, leading home; phones leave its room to the context button (the tab bar has Overview). */
export function Brand() {
  return (
    <Link to="/" className="flex shrink-0 items-center gap-2 rounded-ctl p-1 font-bold text-ink hover:bg-surface-2 max-sm:hidden" aria-label="Pulseward home">
      <LogoMark className="text-accent" />
      <span className="hidden lg:inline">Pulseward</span>
    </Link>
  );
}

/** Right side of the top bar: the environment on product pages (from 1024px), the quick menu, theme (phones: in the user menu) and the user menu. */
export function TopBarActions() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname, search } = useLocation();
  const org = tenant?.org;
  const product = org && activeModule(modules, pathname, org.slug).module;
  return (
    <>
      {product && scope && (
        <span className="hidden lg:flex">
          <EnvironmentPicker environments={scope.environments} current={tenant.environment} pathname={pathname} search={search} />
        </span>
      )}
      <CommandPalette />
      <NotificationBell />
      <span className="contents max-sm:hidden">
        <ThemeToggle />
      </span>
      <UserMenu />
    </>
  );
}

/** The environment filter of a product page (the `env` query parameter); below 1024px it sits above the page. */
function EnvironmentPicker({ environments, current, pathname, search }: { environments: { slug: string; name: string }[]; current: string | null; pathname: string; search: string }) {
  const to = (slug: string | null) => {
    const q = new URLSearchParams(search);
    q.delete("cursor");
    if (slug) q.set("env", slug);
    else q.delete("env");
    return q.size ? `${pathname}?${q.toString()}` : pathname;
  };
  const name = environments.find((e) => e.slug === current)?.name ?? current;
  return (
    <Picker
      name="Environment"
      selected={!!current}
      icon={<Globe aria-hidden />}
      value={name ?? "All environments"}
      items={[
        { label: "All environments", current: !current, to: to(null) },
        ...environments.map((e) => ({ label: e.name, current: e.slug === current, to: to(e.slug) })),
      ]}
    />
  );
}

type PickerItem = { label: string; to: string; icon?: ReactNode; description?: string; current?: boolean };

/** A ghost button showing the current choice; the menu switches to another one. `short`: its icon alone below 1024px. */
function Picker({ name, icon, value, items, selected, short }: { name: string; icon: ReactNode; value: string; items: PickerItem[]; selected?: boolean; short?: boolean }) {
  return (
    <Menu
      className="min-w-64 max-w-80"
      items={items.map(({ to, ...i }) => ({ ...i, href: to }))}
      trigger={
        <Button variant="ghost" size="sm" aria-label={`${name}: ${value}`} className={selected ? "min-w-0 bg-surface-2 text-ink" : "min-w-0"}>
          {icon}
          <span className={short ? "max-w-48 truncate max-lg:hidden" : "max-w-48 truncate"} title={value}>
            {value}
          </span>
          <ChevronDown aria-hidden />
        </Button>
      }
    />
  );
}

function UserMenu() {
  const session = useSession();
  const navigate = useNavigate();
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const user = session.user;
  const phone = usePhone();
  const { resolved, setMode } = useMode();
  const install = useInstall();
  const moved = phoneRail(railNav(tenant, scope, pathname, user?.instanceAdmin), phone).moved;
  if (!user) return null;
  const signOut = async () => {
    await api("/api/v1/auth/logout", { method: "POST" }).catch(() => {}); // signed out either way
    await session.refresh();
    navigate("/login");
  };
  return (
    <Menu
      align="end"
      className="min-w-56"
      items={[
        // Phones with a full bottom bar: Connect and Settings live here, first, as they are main navigation.
        ...moved.map((i) => ({ label: i.label, icon: i.icon, href: i.href })),
        // Who is signed in (the email under Profile), then the account pages people open most.
        { label: "Profile", description: user.email, icon: <UserRound aria-hidden />, href: "/account/profile" },
        { label: "Security", href: "/account/security" },
        { label: "API tokens", href: "/account/tokens" },
        ...(phone ? [{ label: resolved === "dark" ? "Light mode" : "Dark mode", onSelect: () => setMode(resolved === "dark" ? "light" : "dark") }] : []),
        ...(install ? [{ label: "Install app", onSelect: install }] : []),
        { label: "Sign out", onSelect: () => void signOut() },
      ]}
      trigger={
        <button type="button" aria-label={`Account: ${user.name || user.email}`} className="rounded-full p-0.5 hover:bg-surface-2">
          <Avatar name={user.name || user.email} />
        </button>
      }
    />
  );
}
