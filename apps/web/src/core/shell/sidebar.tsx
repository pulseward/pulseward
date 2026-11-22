import { useContext, useEffect, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { Building2, ChevronDown, FolderKanban, KeyRound, LayoutGrid, MonitorSmartphone, Settings, ShieldCheck, UserRound } from "lucide-react";
import { Avatar } from "@a31labs/rax/avatar";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import type { SidebarGroup } from "@a31labs/rax/sidebar-shell";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { TenantCtx, useSession, type Tenant, type TenantContext } from "@/kernel/context";
import { modules } from "@/modules";
import { LogoMark } from "./logo";
import { activeModule, visibleModules, visibleNav, withEnv } from "./routing";
import { ScopeCtx, type Scope } from "./tenant";

const accountNav = [
  { label: "Profile", path: "profile", icon: UserRound },
  { label: "Security", path: "security", icon: ShieldCheck },
  { label: "Linked accounts", path: "linked", icon: KeyRound },
  { label: "Sessions", path: "sessions", icon: MonitorSmartphone },
];

/** The sidebar of the current level: account, organization, or a product (or project settings) in a project. */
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

  if (!project) {
    const admin = can("tenancy.members.view") ? [{ label: "Administration", items: [settings(`/${org.slug}/settings`, "Organization settings")] }] : [];
    return [
      { items: [{ label: "Overview", href: `/${org.slug}`, icon: <LayoutGrid />, current: pathname === `/${org.slug}` }] },
      {
        label: "Projects",
        collapsible: true,
        items: (scope?.projects ?? []).map((p) => ({ label: p.name, href: `/${org.slug}/${p.slug}`, icon: <FolderKanban /> })),
      },
      ...admin,
    ];
  }

  const base = `/${org.slug}/${project.slug}`;
  const { module, entry } = activeModule(modules, pathname, org.slug, project.slug);
  const projectAdmin =
    can("tenancy.environments.manage") || can("tenancy.keys.manage") ? [{ label: "Project", items: [settings(`${base}/settings`, "Project settings")] }] : [];
  if (module && can(module.viewPermission)) {
    return [
      {
        items: visibleNav(module, can).map((n) => ({
          label: n.label,
          href: withEnv(`${base}/${module.id}${n.path ? `/${n.path}` : ""}`, env),
          icon: n.icon ? <n.icon /> : undefined,
          current: n === entry,
        })),
      },
      ...projectAdmin,
    ];
  }
  // Project home and project settings: the products to pick from.
  return [
    { label: "Products", items: visibleModules(modules, can).map((m) => ({ label: m.label, href: withEnv(`${base}/${m.id}`, env), icon: <m.icon /> })) },
    ...projectAdmin,
  ];
}

/** Brand, then the path Organization / Project / Product / Page as pickers, and the user's controls. */
export function TopBar() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const org = tenant?.org;
  const project = tenant?.project;
  const env = tenant?.environment ?? null;
  const can = tenant?.can ?? (() => false);
  const active = org && project ? activeModule(modules, pathname, org.slug, project.slug) : { module: undefined, entry: undefined };

  let page: string | undefined;
  if (!org) page = pathname.startsWith("/account") ? "Account" : undefined;
  else if (pathname.startsWith(`/${org.slug}/settings`)) page = "Organization settings";
  else if (project && pathname.startsWith(`/${org.slug}/${project.slug}/settings`)) page = "Project settings";
  else if (active.module) page = active.entry?.label ?? active.module.label;
  else if (!project) page = "Overview";

  const crumbs: ReactNode[] = [<OrgPicker key="org" current={org ?? null} />];
  if (org && scope) {
    crumbs.push(
      <Picker
        key="project"
        name="Project"
        icon={<FolderKanban aria-hidden />}
        value={project?.name ?? "Select a project"}
        items={scope.projects.map((p) => ({
          label: p.name,
          icon: <FolderKanban aria-hidden />,
          current: p.slug === project?.slug,
          // Stay in the same product and environment when switching project.
          to: withEnv(`/${org.slug}/${p.slug}${active.module ? `/${active.module.id}` : ""}`, env),
        }))}
      />,
    );
  }
  if (org && project) {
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
          to: withEnv(`/${org.slug}/${project.slug}/${m.id}`, env),
        }))}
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
          // Below 768px only the innermost picker stays; the sidebar and its back link cover the rest.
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
