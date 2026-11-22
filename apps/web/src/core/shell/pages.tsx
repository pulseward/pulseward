import { useContext, useEffect, useState } from "react";
import { Link, Navigate, useLocation, useParams } from "react-router";
import { ArrowRight, Building2, FolderKanban, Settings } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Card, CardGrid, type CardLinkProps } from "@a31labs/rax/card";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Sparkline } from "@a31labs/rax/sparkline";
import { Spinner } from "@a31labs/rax/spinner";
import { api } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import type { ModuleDef, SummaryItem } from "@/kernel/module";
import { modules } from "@/modules";
import { legacyTarget, rootTarget, store, summaryHref, visibleModules, withFilters } from "./routing";
import { projectsWith, ScopeCtx } from "./tenant";

// rax Button renders a <button>; navigation stays a real link, styled with rax's button classes.
const linkButton = "rax-btn rax-btn--primary";

/** "/": the last used org, or onboarding when the user has no org yet. */
export function RootRedirect() {
  const [to, setTo] = useState<string>();
  const [error, setError] = useState("");
  useEffect(() => {
    const ac = new AbortController();
    api<{ orgs: { slug: string }[] }>("/api/v1/orgs", { signal: ac.signal }).then(
      (r) => setTo(rootTarget(r.orgs, store.get)),
      (e: Error) => {
        if (!ac.signal.aborted) setError(e.message);
      },
    );
    return () => ac.abort();
  }, []);
  if (to) return <Navigate to={to} replace />;
  if (error) return <Alert tone="danger" title="Could not load your organizations">{error}</Alert>;
  return <div className="grid place-items-center py-16"><Spinner /></div>;
}

const cardLink = ({ href, className, children }: CardLinkProps) => (
  <Link to={href} className={className}>
    {children}
  </Link>
);

/** A product's live figures (ModuleDef.summary), each with its trend and linking to the rows it counts. */
function ProductPanel({ module, org, project }: { module: ModuleDef; org: string; project: string | null }) {
  const [items, setItems] = useState<SummaryItem[] | null>(module.summary ? null : []);
  useEffect(() => {
    if (!module.summary) return;
    const ac = new AbortController();
    module.summary(org, ac.signal, project ?? undefined).then(setItems, () => !ac.signal.aborted && setItems([])); // ponytail: no figures is fine; the product page reports errors
    return () => ac.abort();
  }, [module, org, project]);
  return (
    <Panel
      title={module.label}
      description={module.description}
      icon={<module.icon aria-hidden />}
      actions={
        <Link to={withFilters(`/${org}/${module.id}`, { project })} className="rax-btn rax-btn--ghost rax-btn--sm" aria-label={`Open ${module.label}`}>
          Open
          <ArrowRight aria-hidden />
        </Link>
      }
    >
      {items === null ? (
        <Skeleton width="100%" className="h-20" />
      ) : items.length === 0 ? (
        <p className="m-0 text-sm text-ink-2">No figures yet.</p>
      ) : (
        <div className="grid grid-cols-[repeat(auto-fit,minmax(9rem,1fr))] gap-2">
          {items.map((i) => {
            const alert = i.tone === "danger" && i.value > 0;
            return (
              <Link key={i.label} to={summaryHref(org, module.id, i.path, project)} className="flex min-w-0 flex-col gap-1 rounded-ctl p-2 text-ink hover:bg-surface-2">
                <span className={`text-2xl font-bold tabular-nums ${alert ? "text-danger" : ""}`}>{i.value.toLocaleString()}</span>
                <span className="text-sm text-ink-2">{i.label}</span>
                {i.trend && i.trend.length > 1 && (
                  <Sparkline
                    data={i.trend}
                    width={160}
                    height={36}
                    area
                    preserveAspectRatio="none"
                    className={`mt-1 w-full ${alert ? "text-danger" : "text-chart-1"}`}
                    label={`${i.label}: from ${i.trend[0]!.toLocaleString()} to ${i.trend.at(-1)!.toLocaleString()}, peak ${Math.max(...i.trend).toLocaleString()}`}
                  />
                )}
              </Link>
            );
          })}
        </div>
      )}
    </Panel>
  );
}

function ProductPanels({ org, project }: { org: string; project: string | null }) {
  const { can } = useTenant();
  const products = visibleModules(modules, can);
  if (products.length === 0) {
    return <EmptyState title="No products available" description="Your role gives you access to none of the products here. Ask an admin for access." />;
  }
  return (
    <div className="grid gap-4 lg:grid-cols-2">
      {products.map((m) => (
        <ProductPanel key={m.id} module={m} org={org} project={project} />
      ))}
    </div>
  );
}

/** /:org: the products (org-wide figures and trends) and the projects (each opening its overview). */
export function OrgOverview() {
  const { org } = useTenant();
  const scope = useContext(ScopeCtx)!;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={org.name} icon={<Building2 />} />
      <ProductPanels org={org.slug} project={null} />
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Projects</h2>
        {scope.projects.length === 0 ? (
          <EmptyState title="No projects yet" description="Projects group the data of one app. An admin creates them in the organization settings." />
        ) : (
          <CardGrid>
            {scope.projects.map((p) => (
              <Card key={p.slug} title={p.name} description={p.slug} href={`/${org.slug}/${p.slug}`} renderLink={cardLink} />
            ))}
          </CardGrid>
        )}
      </section>
    </div>
  );
}

/** /:org/:project: the products' figures and trends filtered to the project. */
export function ProjectOverview() {
  const { org, project, can } = useTenant();
  if (!project) return <NotFound />; // OrgScope already answers unknown projects; this only narrows the type
  const settings = can("tenancy.environments.manage") || can("tenancy.keys.manage");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={project.name}
        icon={<FolderKanban />}
        actions={
          settings && (
            <Link to={`/${org.slug}/${project.slug}/settings`} className="rax-btn rax-btn--secondary">
              <Settings aria-hidden />
              Project settings
            </Link>
          )
        }
      />
      <ProductPanels org={org.slug} project={project.slug} />
    </div>
  );
}

/** /:org/:project/<module>/...: the URL of the project-first model, redirected to the org-wide view filtered to the project. */
export function LegacyRedirect() {
  const { org } = useTenant();
  const { project = "" } = useParams();
  const { pathname, search } = useLocation();
  const to = legacyTarget(modules, pathname, search, org.slug, project);
  return to ? <Navigate to={to} replace /> : <NotFound />;
}

/** A page that needs one project, opened without a project filter: pick one. */
export function ChooseProject({ module }: { module: ModuleDef }) {
  const { org, environment } = useTenant();
  const scope = useContext(ScopeCtx)!;
  const { pathname, search } = useLocation();
  const projects = projectsWith(scope, module.viewPermission);
  const to = (project: string) => {
    const q = new URLSearchParams(search);
    q.set("project", project);
    if (environment) q.set("env", environment);
    return `${pathname}?${q.toString()}`;
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Select a project" />
      <p className="text-ink-2">This {module.label} page shows one project at a time.</p>
      {projects.length === 0 ? (
        <EmptyState title="No projects available" description={`You have access to ${module.label} in none of the projects.`} />
      ) : (
        <CardGrid>
          {projects.map((p) => (
            <Card key={p.slug} title={p.name} description={p.slug} href={to(p.slug)} renderLink={cardLink} />
          ))}
        </CardGrid>
      )}
      <Link to={`/${org.slug}`} className="self-start text-accent-text underline underline-offset-2">
        Back to {org.name}
      </Link>
    </div>
  );
}

export function NotFound() {
  return (
    <EmptyState
      title="Not found"
      description="This organization or project does not exist, or you have no access to it."
      action={<Link to="/" className={linkButton}>Go to your dashboard</Link>}
    />
  );
}

export function TwoFactorRequired() {
  return (
    <EmptyState
      title="Two-factor authentication required"
      description="This organization requires two-factor authentication. Turn it on for your account to continue."
      action={<Link to="/account/security" className={linkButton}>Set up two-factor authentication</Link>}
    />
  );
}
