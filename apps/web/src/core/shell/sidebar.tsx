import { useContext, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { Building2, ChevronDown, FolderKanban, Globe, Layers, LayoutGrid, Plug, Settings, UserRound } from "lucide-react";
import { Avatar } from "@a31labs/rax/avatar";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import type { SidebarGroup } from "@a31labs/rax/sidebar-shell";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { useApi } from "@/kernel/data";
import { TenantCtx, useSession, type Tenant, type TenantContext } from "@/kernel/context";
import { modules } from "@/modules";
import { accountNav } from "./account-nav";
import { CommandPalette } from "./command-palette";
import { LogoMark } from "./logo";
import { activeModule, visibleModules, visibleNav, withFilters } from "./routing";
import { projectsWith, ScopeCtx, type Scope } from "./scope";

/** The sidebar of the current level: account, organization (and project settings), or a product. */
export function navGroups(tenant: TenantContext | null, scope: Scope | null, pathname: string): SidebarGroup[] {
  if (!tenant) {
    return [
      {
        items: accountNav.map((n) => ({ label: n.label, href: `/account/${n.path}`, icon: <n.icon />, current: pathname.startsWith(`/account/${n.path}`) })),
      },
    ];
  }
  const { org, project, environment: env, can } = tenant;
  const settings = (href: string, label: string) => ({ label, href, icon: <Settings />, current: pathname.startsWith(href) });
  const projectAdmin =
    project && (can("tenancy.environments.manage") || can("tenancy.keys.manage"))
      ? [{ label: "Project", items: [settings(`/${org.slug}/${project.slug}/settings`, `${project.name} settings`)] }]
      : [];

  const { module, entry } = activeModule(modules, pathname, org.slug);
  if (module && visibleModules([module], can, tenant.moduleEnabled).length) {
    return [
      {
        items: visibleNav(module, can).map((n) => ({
          label: n.label,
          href: withFilters(`/${org.slug}/${module.id}${n.path ? `/${n.path}` : ""}`, { project: project?.slug, env }),
          icon: n.icon ? <n.icon /> : undefined,
          current: n === entry,
        })),
      },
      ...projectAdmin,
    ];
  }

  // Org overview, org settings and project settings: products, projects, administration.
  const admin = can("tenancy.members.view") ? [{ label: "Administration", items: [settings(`/${org.slug}/settings`, "Organization settings")] }] : [];
  return [
    {
      items: [
        { label: "Overview", href: `/${org.slug}`, icon: <LayoutGrid />, current: pathname === `/${org.slug}` },
        { label: "Connect", href: withFilters(`/${org.slug}/connect`, { project: project?.slug }), icon: <Plug />, current: pathname === `/${org.slug}/connect` },
      ],
    },
    {
      label: "Products",
      items: visibleModules(modules, can, tenant.moduleEnabled).map((m) => ({ label: m.label, href: withFilters(`/${org.slug}/${m.id}`, { project: project?.slug }), icon: <m.icon /> })),
    },
    {
      label: "Projects",
      collapsible: true,
      items: (scope?.projects ?? []).map((p) => ({ label: p.name, href: `/${org.slug}/${p.slug}`, icon: <FolderKanban />, current: pathname === `/${org.slug}/${p.slug}` })),
    },
    ...projectAdmin,
    ...admin,
  ];
}

/** Brand, then the path Organization / Scope / Product / Page as pickers, and the user's controls. */
export function TopBar() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname, search } = useLocation();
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
  else if (pathname.startsWith(`/${org.slug}/settings`)) page = "Organization settings";
  else if (projectSettings) page = "Project settings";
  else if (active.module) page = active.entry?.label ?? active.module.label;
  else if (pathname.startsWith(`/${org.slug}/ip/`)) page = "IP address";
  else if (pathname.startsWith(`/${org.slug}/user/`)) page = "User";
  else if (pathname.startsWith(`/${org.slug}/connect`)) page = "Connect";
  else page = "Overview";

  const crumbs: ReactNode[] = [<OrgPicker key="org" current={org ?? null} />];
  // The scope (all projects or one) comes right after the org, so the path reads Org / Scope / Product / Page.
  // It is shown wherever a page can show either: overviews, products, project settings.
  const orgOverview = !!org && pathname.replace(/\/+$/, "") === `/${org.slug}`;
  let scopeCrumb = -1;
  if (org && scope && (active.module || projectPage || orgOverview)) {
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
    } else {
      // Overviews: "All projects" is the org overview, a project its overview (or its settings from there).
      to = (slug) => (slug ? `/${org.slug}/${slug}${projectSettings ? "/settings" : ""}` : `/${org.slug}`);
    }
    scopeCrumb = crumbs.length;
    crumbs.push(
      <Picker
        key="project"
        name="Project"
        // A selected project is a filter: a soft fill, so it never looks like the neutral "All projects".
        selected={!!project}
        icon={project ? <FolderKanban aria-hidden /> : <Layers aria-hidden />}
        value={project?.name ?? "All projects"}
        items={[
          { label: "All projects", description: `Everything in ${org.name}`, icon: <Layers aria-hidden />, current: !project, to: to(null) },
          ...(m ? projectsWith(scope, m.viewPermission) : scope.projects).map((p) => ({
            label: p.name,
            icon: <FolderKanban aria-hidden />,
            current: p.slug === project?.slug,
            to: to(p.slug),
          })),
          ...(can("tenancy.projects.manage") ? [{ label: "Create project", to: `/${org.slug}/settings/projects?new` }] : []),
        ]}
      />,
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
  // Below 768px one picker stays: the scope where there is one, else the innermost; the sidebar covers the rest.
  const mobileCrumb = scopeCrumb >= 0 ? scopeCrumb : crumbs.length - 1;

  return (
    <div className="flex min-w-0 flex-1 items-center gap-1">
      <Link to="/" className="mr-2 flex shrink-0 items-center gap-2 rounded-ctl p-1 font-bold text-ink hover:bg-surface-2" aria-label="Pulseward home">
        <LogoMark className="text-accent" />
        <span className="hidden sm:inline">Pulseward</span>
      </Link>
      <div className="flex min-w-0 items-center gap-1">
        {crumbs.map((c, i) => (
          <span key={i} className={i === mobileCrumb ? "flex min-w-0 items-center gap-1" : "hidden min-w-0 items-center gap-1 md:flex"}>
            {i > 0 && (
              <span aria-hidden className="hidden text-ink-3 md:inline">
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
      </div>
      <div className="ml-auto flex shrink-0 items-center gap-1 pr-2">
        {org && scope && active.module && (
          <span className="hidden md:flex">
            <EnvironmentPicker environments={scope.environments} current={env} pathname={pathname} search={search} />
          </span>
        )}
        <CommandPalette />
        <ThemeToggle />
        <UserMenu />
      </div>
    </div>
  );
}

/** The environment filter of a product page (the `env` query parameter); on phones the sidebar has it. */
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

function OrgPicker({ current }: { current: Tenant | null }) {
  // ponytail: the picker just stays empty on errors; the page itself reports load errors
  const orgs = useApi<{ orgs: Tenant[] }>("/api/v1/orgs").data?.orgs ?? [];
  return (
    <Picker
      name="Organization"
      icon={<Building2 aria-hidden />}
      value={current?.name ?? "Organizations"}
      items={[
        ...orgs.map((o) => ({ label: o.name, icon: <Building2 aria-hidden />, current: o.slug === current?.slug, to: `/${o.slug}` })),
        { label: "Create organization", to: "/new" },
      ]}
    />
  );
}

type PickerItem = { label: string; to: string; icon?: ReactNode; description?: string; current?: boolean };

/** A ghost button showing the current choice; the menu switches to another one. */
function Picker({ name, icon, value, items, selected }: { name: string; icon: ReactNode; value: string; items: PickerItem[]; selected?: boolean }) {
  return (
    <Menu
      className="min-w-64 max-w-80"
      items={items.map(({ to, ...i }) => ({ ...i, href: to }))}
      trigger={
        <Button variant="ghost" size="sm" aria-label={`${name}: ${value}`} className={selected ? "min-w-0 bg-surface-2 text-ink" : "min-w-0"}>
          {/* The icon gives way on phones, so "All projects" fits next to the other top bar buttons. */}
          <span className="contents max-sm:hidden">{icon}</span>
          <span className="max-w-48 truncate" title={value}>{value}</span>
          <ChevronDown aria-hidden />
        </Button>
      }
    />
  );
}

function UserMenu() {
  const session = useSession();
  const navigate = useNavigate();
  const user = session.user;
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
        // Who is signed in (the email under Profile), then the account pages people open most.
        { label: "Profile", description: user.email, icon: <UserRound aria-hidden />, href: "/account/profile" },
        { label: "Security", href: "/account/security" },
        { label: "API tokens", href: "/account/tokens" },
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
