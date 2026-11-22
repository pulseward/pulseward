import { useContext, useEffect, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { ChevronsUpDown, FolderKanban, LayoutGrid, Settings, type LucideIcon } from "lucide-react";
import { cx } from "@a31labs/rax";
import { Avatar } from "@a31labs/rax/avatar";
import { Menu } from "@a31labs/rax/menu";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { TenantCtx, useSession, type Tenant } from "@/kernel/context";
import { modules } from "@/modules";
import { activeModule, visibleModules, visibleNav, withEnv } from "./routing";
import { ScopeCtx } from "./tenant";

/** Sidebar content, used in the desktop aside and the mobile drawer. */
export function Sidebar() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const org = tenant?.org;
  const project = tenant?.project;
  const base = org && project ? `/${org.slug}/${project.slug}` : "";
  const env = tenant?.environment ?? null;
  const can = tenant?.can ?? (() => false);
  const active = org && project ? activeModule(modules, pathname, org.slug, project.slug) : { module: undefined, entry: undefined };

  return (
    <nav aria-label="Main" className="flex h-full flex-col gap-5 overflow-y-auto p-3">
      <div className="flex flex-col gap-1">
        <OrgSwitcher current={org ?? null} />
        {org && scope && (
          <Switcher
            label="Project"
            value={project?.name ?? "Select a project"}
            items={scope.projects.map((p) => ({
              label: p.slug === project?.slug ? `${p.name} (current)` : p.name,
              // Stay in the same product and environment when switching project.
              to: withEnv(`/${org.slug}/${p.slug}${active.module ? `/${active.module.id}` : ""}`, env),
            }))}
          />
        )}
      </div>

      {org && project && (
        <>
          <Section title="Products">
            {visibleModules(modules, can).map((m) => (
              <NavItem key={m.id} to={withEnv(`${base}/${m.id}`, env)} label={m.label} icon={m.icon} current={m === active.module} product />
            ))}
          </Section>
          {active.module && can(active.module.viewPermission) && (
            <Section title={active.module.label}>
              {visibleNav(active.module, can).map((n) => (
                <NavItem
                  key={n.path}
                  to={withEnv(`${base}/${active.module!.id}${n.path ? `/${n.path}` : ""}`, env)}
                  label={n.label}
                  icon={n.icon}
                  current={n === active.entry}
                />
              ))}
            </Section>
          )}
        </>
      )}
      {org && !project && scope && (
        <Section title="Organization">
          <NavItem to={`/${org.slug}`} label="Overview" icon={LayoutGrid} current={pathname === `/${org.slug}`} />
          {scope.projects.map((p) => (
            <NavItem key={p.slug} to={`/${org.slug}/${p.slug}`} label={p.name} icon={FolderKanban} />
          ))}
        </Section>
      )}

      <div className="mt-auto flex flex-col gap-1 border-t border-line pt-3">
        {project && (can("tenancy.environments.manage") || can("tenancy.keys.manage")) && (
          <NavItem to={`${base}/settings`} label="Project settings" icon={Settings} current={pathname.startsWith(`${base}/settings`)} />
        )}
        {org && can("tenancy.members.view") && (
          <NavItem to={`/${org.slug}/settings`} label="Organization settings" icon={Settings} current={pathname.startsWith(`/${org.slug}/settings`)} />
        )}
        <div className="flex items-center gap-1">
          <UserMenu />
          <ThemeToggle />
        </div>
      </div>
    </nav>
  );
}

function OrgSwitcher({ current }: { current: Tenant | null }) {
  const [orgs, setOrgs] = useState<Tenant[]>([]);
  useEffect(() => {
    const ac = new AbortController();
    api<{ orgs: Tenant[] }>("/api/v1/orgs", { signal: ac.signal }).then(
      (r) => setOrgs(r.orgs),
      () => {}, // ponytail: the switcher just stays empty; the page itself reports load errors
    );
    return () => ac.abort();
  }, []);
  return (
    <Switcher
      label="Organization"
      value={current?.name ?? "Select an organization"}
      items={[
        ...orgs.map((o) => ({ label: o.slug === current?.slug ? `${o.name} (current)` : o.name, to: `/${o.slug}` })),
        { label: "Create organization", to: "/new" },
      ]}
    />
  );
}

/** A labelled menu button showing the current choice, like Infisical's org and project pickers. */
function Switcher({ label, value, items }: { label: string; value: string; items: { label: string; to: string }[] }) {
  const navigate = useNavigate();
  return (
    <Menu
      className="min-w-56"
      items={items.map((i) => ({ label: i.label, onSelect: () => navigate(i.to) }))}
      trigger={
        <button type="button" className="flex w-full items-center gap-2 rounded-ctl px-2 py-1.5 text-left hover:bg-surface-2">
          <span className="min-w-0 flex-1">
            <span className="block text-sm text-ink-2">{label}</span>
            <span className="block truncate font-semibold">{value}</span>
          </span>
          <ChevronsUpDown aria-hidden className="size-4 shrink-0 text-ink-3" />
        </button>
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
        { label: "Account", onSelect: () => navigate("/account") },
        { label: "Sign out", onSelect: () => void signOut() },
      ]}
      trigger={
        <button type="button" className="flex min-w-0 flex-1 items-center gap-2 rounded-ctl px-2 py-1.5 text-left hover:bg-surface-2">
          <Avatar name={user.name || user.email} />
          <span className="min-w-0 flex-1">
            <span className="block truncate font-medium">{user.name || user.email}</span>
            {user.name && <span className="block truncate text-sm text-ink-2">{user.email}</span>}
          </span>
        </button>
      }
    />
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      <h2 className="px-2 text-sm font-medium text-ink-2">{title}</h2>
      <ul className="flex flex-col gap-0.5">{children}</ul>
    </div>
  );
}

function NavItem(props: { to: string; label: string; icon?: LucideIcon; current?: boolean; product?: boolean }) {
  const { to, label, icon: Icon, current, product } = props;
  return (
    <li>
      <Link
        to={to}
        aria-current={current ? (product ? "true" : "page") : undefined}
        className={cx(
          "relative flex h-9 items-center gap-2.5 rounded-ctl px-2.5 text-ink-2 hover:bg-surface-2 hover:text-ink focus-visible:outline-offset-[-2px]",
          current && "font-semibold text-ink",
          current && (product ? "bg-accent-soft" : "bg-surface-2"),
          // The active product carries the accent marker, so it is unmistakable at a glance.
          current && product && "before:absolute before:inset-y-1.5 before:left-0 before:w-[3px] before:rounded-full before:bg-accent",
        )}
      >
        {Icon && <Icon aria-hidden className={cx("size-4 shrink-0", current && product && "text-accent")} />}
        <span className="truncate">{label}</span>
      </Link>
    </li>
  );
}
