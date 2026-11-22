import { useContext, useEffect, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { Building2, ChevronDown, FolderKanban, KeyRound, Layers, LayoutGrid, MonitorSmartphone, Settings, ShieldCheck, UserRound } from "lucide-react";
import { Avatar } from "@a31labs/rax/avatar";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import type { SidebarGroup } from "@a31labs/rax/sidebar-shell";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { TenantCtx, useSession, type Tenant, type TenantContext } from "@/kernel/context";
import { modules } from "@/modules";
import { LogoMark } from "./logo";
import { activeModule, visibleModules, visibleNav, withFilters } from "./routing";
import { projectsWith, ScopeCtx, type Scope } from "./tenant";

const accountNav = [
  { label: "Profile", path: "profile", icon: UserRound },
  { label: "Security", path: "security", icon: ShieldCheck },
  { label: "Linked accounts", path: "linked", icon: KeyRound },
  { label: "Sessions", path: "sessions", icon: MonitorSmartphone },
];

/** The product a project opens with: the first one the user may see there (none: its settings). */
export function projectHome(scope: Scope, org: string, project: string) {
  const m = modules.find((m) => scope.permissions.includes(m.viewPermission) || scope.projectPermissions[project]?.includes(m.viewPermission));
  return m ? withFilters(`/${org}/${m.id}`, { project }) : `/${org}/${project}/settings`;
}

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
  if (module && can(module.viewPermission)) {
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
    { items: [{ label: "Overview", href: `/${org.slug}`, icon: <LayoutGrid />, current: pathname === `/${org.slug}` }] },
    {
      label: "Products",
      items: visibleModules(modules, can).map((m) => ({ label: m.label, href: withFilters(`/${org.slug}/${m.id}`, { project: project?.slug }), icon: <m.icon /> })),
    },
    {
      label: "Projects",
      collapsible: true,
      items: (scope?.projects ?? []).map((p) => ({ label: p.name, href: scope ? projectHome(scope, org.slug, p.slug) : `/${org.slug}`, icon: <FolderKanban /> })),
    },
    ...projectAdmin,
    ...admin,
  ];
}

/** Brand, then the path Organization / Product / Project filter / Page as pickers, and the user's controls. */
export function TopBar() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname, search } = useLocation();
  const org = tenant?.org;
  const project = tenant?.project ?? null;
  const env = tenant?.environment ?? null;
  const can = tenant?.can ?? (() => false);
  const active = org ? activeModule(modules, pathname, org.slug) : { module: undefined, entry: undefined };
  const projectSettings = !!(org && project && pathname.startsWith(`/${org.slug}/${project.slug}/settings`));

  let page: string | undefined;
  if (!org) page = pathname.startsWith("/account") ? "Account" : undefined;
  else if (pathname.startsWith(`/${org.slug}/settings`)) page = "Organization settings";
  else if (projectSettings) page = "Project settings";
  else if (active.module) page = active.entry?.label ?? active.module.label;
  else if (pathname.startsWith(`/${org.slug}/ip/`)) page = "IP address";
  else if (pathname.startsWith(`/${org.slug}/user/`)) page = "User";
  else page = "Overview";

  const crumbs: ReactNode[] = [<OrgPicker key="org" current={org ?? null} />];
  // Entity pages (IP, user) span the products: no product picker there.
  const entityPage = !!org && /^\/[^/]+\/(ip|user)\//.test(pathname);
  if (org && scope && !entityPage) {
    const Icon = active.module?.icon ?? LayoutGrid;
    crumbs.push(
      <Picker
        key="product"
        name="Product"
        icon={<Icon aria-hidden />}
        value={active.module?.label ?? "Select a product"}
        items={visibleModules(modules, can).map((m) => ({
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
  if (org && scope && active.module) {
    const m = active.module;
    // Switching the filter on a detail page (an issue of one project) goes back to its list.
    const listPath = `/${org.slug}/${m.id}${active.entry?.path ? `/${active.entry.path}` : ""}`;
    const to = (slug: string | null) => {
      if (pathname.replace(/\/+$/, "") !== listPath) return withFilters(listPath, { project: slug, env });
      const q = new URLSearchParams(search);
      q.delete("cursor");
      if (slug) q.set("project", slug);
      else q.delete("project");
      return q.size ? `${listPath}?${q.toString()}` : listPath;
    };
    crumbs.push(
      <Picker
        key="project"
        name="Project"
        icon={<FolderKanban aria-hidden />}
        value={project?.name ?? "All projects"}
        items={[
          { label: "All projects", icon: <Layers aria-hidden />, current: !project, to: to(null) },
          ...projectsWith(scope, m.viewPermission).map((p) => ({ label: p.name, icon: <FolderKanban aria-hidden />, current: p.slug === project?.slug, to: to(p.slug) })),
        ]}
      />,
    );
  } else if (org && scope && projectSettings) {
    crumbs.push(
      <Picker
        key="project"
        name="Project"
        icon={<FolderKanban aria-hidden />}
        value={project!.name}
        items={scope.projects.map((p) => ({ label: p.name, icon: <FolderKanban aria-hidden />, current: p.slug === project!.slug, to: `/${org.slug}/${p.slug}/settings` }))}
      />,
    );
  }

  return (
    <div className="flex min-w-0 flex-1 items-center gap-1">
      <Link to="/" className="mr-2 flex shrink-0 items-center gap-2 rounded-ctl p-1 font-bold text-ink hover:bg-surface-2" aria-label="Pulseward home">
        <LogoMark className="text-accent" />
        <span className="hidden sm:inline">Pulseward</span>
      </Link>
      <div className="flex min-w-0 items-center gap-1">
        {crumbs.map((c, i) => (
          // Below 768px only the innermost picker stays (in a product: the project filter); the sidebar and its back link cover the rest.
          <span key={i} className={i < crumbs.length - 1 ? "hidden min-w-0 items-center gap-1 md:flex" : "flex min-w-0 items-center gap-1"}>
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
      <div className="ml-auto flex shrink-0 items-center gap-1">
        <ThemeToggle />
        <UserMenu />
      </div>
    </div>
  );
}

function OrgPicker({ current }: { current: Tenant | null }) {
  const [orgs, setOrgs] = useState<Tenant[]>([]);
  useEffect(() => {
    const ac = new AbortController();
    api<{ orgs: Tenant[] }>("/api/v1/orgs", { signal: ac.signal }).then(
      (r) => setOrgs(r.orgs),
      () => {}, // ponytail: the picker just stays empty; the page itself reports load errors
    );
    return () => ac.abort();
  }, []);
  return (
    <Picker
      name="Organization"
      icon={<Building2 aria-hidden />}
      value={current?.name ?? "Select an organization"}
      items={[
        ...orgs.map((o) => ({ label: o.name, icon: <Building2 aria-hidden />, current: o.slug === current?.slug, to: `/${o.slug}` })),
        { label: "Create organization", to: "/new" },
      ]}
    />
  );
}

type PickerItem = { label: string; to: string; icon?: ReactNode; description?: string; current?: boolean };

/** A ghost button showing the current choice; the menu switches to another one. */
function Picker({ name, icon, value, items }: { name: string; icon: ReactNode; value: string; items: PickerItem[] }) {
  const navigate = useNavigate();
  return (
    <Menu
      className="min-w-64"
      items={items.map(({ to, ...i }) => ({ ...i, onSelect: () => navigate(to) }))}
      trigger={
        <Button variant="ghost" size="sm" aria-label={`${name}: ${value}`} className="min-w-0">
          {icon}
          <span className="max-w-48 truncate">{value}</span>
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
      items={[
        { label: "Account", description: user.email, icon: <UserRound aria-hidden />, onSelect: () => navigate("/account") },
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
