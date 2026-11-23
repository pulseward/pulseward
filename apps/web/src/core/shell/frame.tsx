import { useContext, type ReactNode } from "react";
import { Link, Outlet, useLocation, useSearchParams } from "react-router";
import { ChevronLeft } from "lucide-react";
import { Select } from "@a31labs/rax/select";
import { SidebarShell } from "@a31labs/rax/sidebar-shell";
import { TenantCtx, useSession } from "@/kernel/context";
import { modules } from "@/modules";
import { ProductDisabled } from "./disabled";
import { ChooseProject } from "./pages";
import { activeModule } from "./routing";
import { navGroups, TopBar } from "./sidebar";
import { ScopeCtx } from "./tenant";

const ALL = "*"; // Select value for "all environments"; never a valid slug


const backLink = "inline-flex items-center gap-1 self-start rounded-ctl px-2 py-1 text-sm text-ink-2 hover:bg-surface-2 hover:text-ink";

/**
 * The signed-in frame: a top bar with the context pickers (organization / scope (all projects or one) / product / page)
 * and the user menu, a sidebar with the current level's navigation (a drawer below 1024px), and the
 * page. `children` replaces the routed page (loading and error states).
 */
export function Frame({ children }: { children?: ReactNode }) {
  const { user } = useSession();
  const tenant = useContext(TenantCtx);
  const scope = useContext(ScopeCtx);
  const { pathname } = useLocation();
  // Signed out (only /invite/:token gets here): the page without navigation.
  if (!user) return <main className="min-h-dvh bg-bg px-4 py-6">{children ?? <Outlet />}</main>;

  const org = tenant?.org;
  const { module, entry } = org ? activeModule(modules, pathname, org.slug) : { module: undefined, entry: undefined };
  // Pages that need one project (modules not yet org-wide, per-project configuration) ask for it.
  // A disabled product's URL opened directly says so instead of rendering the product.
  const page =
    children ??
    (module && tenant && scope && tenant.moduleEnabled?.(module.id) === false ? (
      <ProductDisabled module={module} />
    ) : module && tenant && scope && !tenant.project && (!module.orgWide || entry?.project) ? (
      <ChooseProject module={module} />
    ) : undefined);
  let navStart: ReactNode;
  if (!org) {
    navStart = (
      <Link to="/" className={backLink}>
        <ChevronLeft aria-hidden className="size-4" />
        Back to Pulseward
      </Link>
    );
  } else if (module && scope) {
    // No link back to the org: the top bar's org and scope pickers are the way up.
    navStart = <EnvironmentSelect environments={scope.environments} current={tenant.environment} />;
  }

  return (
    <SidebarShell className="bg-bg" topbar={<TopBar />} navStart={navStart} nav={navGroups(tenant, scope, pathname)} collapsible>
      {page ?? <Outlet />}
    </SidebarShell>
  );
}

/** The selected environment, kept in the `env` query parameter. */
function EnvironmentSelect({ environments, current }: { environments: { slug: string; name: string }[]; current: string | null }) {
  const [, setParams] = useSearchParams();
  return (
    <Select
      aria-label="Environment"
      value={current ?? ALL}
      items={[{ value: ALL, label: "All environments" }, ...environments.map((e) => ({ value: e.slug, label: e.name }))]}
      onValueChange={(v) =>
        setParams((p) => {
          if (v === ALL) p.delete("env");
          else p.set("env", v);
          return p;
        })
      }
    />
  );
}
