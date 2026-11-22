import { useContext, useState, type MouseEvent, type ReactNode } from "react";
import { Outlet, useLocation, useNavigate, useSearchParams } from "react-router";
import { Menu as MenuIcon } from "lucide-react";
import { Breadcrumbs } from "@a31labs/rax/breadcrumbs";
import { Drawer } from "@a31labs/rax/drawer";
import { IconButton } from "@a31labs/rax/icon-button";
import { Select } from "@a31labs/rax/select";
import { TenantCtx, useSession } from "@/kernel/context";
import { modules } from "@/modules";
import { activeModule, withEnv } from "./routing";
import { Sidebar } from "./sidebar";
import { ScopeCtx } from "./tenant";

const ALL = "*"; // Select value for "all environments"; never a valid slug

/**
 * The signed-in frame: sidebar (a drawer below 768px), header with breadcrumbs and the environment
 * switcher, and the page. `children` replaces the routed page (loading and error states).
 */
export function Frame({ children }: { children?: ReactNode }) {
  const location = useLocation();
  const { user } = useSession();
  // The drawer belongs to the location it was opened on, so any navigation closes it.
  const [drawerAt, setDrawerAt] = useState<string | null>(null);
  // Signed out (only /invite/:token gets here): the page without navigation.
  if (!user) return <main className="min-h-dvh bg-bg px-4 py-6">{children ?? <Outlet />}</main>;
  return (
    <div className="min-h-dvh bg-bg md:flex">
      <aside className="sticky top-0 hidden h-dvh w-64 shrink-0 border-r border-line bg-surface md:block">
        <Sidebar />
      </aside>
      <div className="sticky top-0 z-10 flex h-14 items-center gap-2 border-b border-line bg-surface px-4 md:hidden">
        <IconButton variant="ghost" label="Open navigation" icon={<MenuIcon aria-hidden />} onClick={() => setDrawerAt(location.key)} />
        <span className="font-semibold">Pulseward</span>
      </div>
      <Drawer side="left" title="Pulseward" open={drawerAt === location.key} onOpenChange={(o) => setDrawerAt(o ? location.key : null)} className="md:hidden">
        <Sidebar />
      </Drawer>
      <div className="flex min-w-0 flex-1 flex-col">
        <Header />
        <main className="flex-1 px-4 py-6 md:px-8">{children ?? <Outlet />}</main>
      </div>
    </div>
  );
}

/** Breadcrumbs Org / Project / Product / Page, plus the environment switcher on project pages. */
function Header() {
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const [, setParams] = useSearchParams();
  if (!tenant || !scope) return null;

  const { org, project, environment } = tenant;
  const crumbs: { label: string; href?: string }[] = [{ label: org.name, href: `/${org.slug}` }];
  if (pathname.startsWith(`/${org.slug}/settings`)) crumbs.push({ label: "Settings" });
  if (project) {
    const base = `/${org.slug}/${project.slug}`;
    crumbs.push({ label: project.name, href: withEnv(base, environment) });
    const { module, entry } = activeModule(modules, pathname, org.slug, project.slug);
    if (pathname.startsWith(`${base}/settings`)) crumbs.push({ label: "Project settings" });
    if (module) {
      crumbs.push({ label: module.label, href: withEnv(`${base}/${module.id}`, environment) });
      if (entry && entry.path !== "") crumbs.push({ label: entry.label });
    }
  }
  delete crumbs[crumbs.length - 1]!.href; // the current page is not a link

  // rax Breadcrumbs renders plain anchors; route their clicks through the router (no page reload).
  const onClick = (e: MouseEvent) => {
    const a = (e.target as HTMLElement).closest("a");
    if (!a || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(a.getAttribute("href")!);
  };

  return (
    <header className="flex min-h-14 flex-wrap items-center justify-between gap-3 border-b border-line bg-surface px-4 py-1.5 md:px-8">
      <Breadcrumbs items={crumbs} onClick={onClick} className="min-w-0" />
      {project && (
        <Select
          aria-label="Environment"
          className="w-full sm:w-56"
          value={environment ?? ALL}
          items={[{ value: ALL, label: "All environments" }, ...scope.environments.map((e) => ({ value: e.slug, label: e.name }))]}
          onValueChange={(v) =>
            setParams((p) => {
              if (v === ALL) p.delete("env");
              else p.set("env", v);
              return p;
            })
          }
        />
      )}
    </header>
  );
}
