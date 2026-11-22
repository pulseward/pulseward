import { useContext, useEffect, useState } from "react";
import { Link, Navigate, useLocation, useParams } from "react-router";
import { Building2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Card, CardGrid, type CardLinkProps } from "@a31labs/rax/card";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Spinner } from "@a31labs/rax/spinner";
import { api } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import type { ModuleDef, SummaryItem } from "@/kernel/module";
import { modules } from "@/modules";
import { legacyTarget, rootTarget, store, visibleModules, withFilters } from "./routing";
import { projectHome } from "./sidebar";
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
const chip = "rax-btn rax-btn--secondary rax-btn--sm";

/** A product card's live figures (ModuleDef.summary), each linking to the rows it counts. */
function ProductSummary({ module, org }: { module: ModuleDef; org: string }) {
  const [items, setItems] = useState<SummaryItem[]>([]);
  useEffect(() => {
    if (!module.summary) return;
    const ac = new AbortController();
    module.summary(org, ac.signal).then(setItems, () => {}); // ponytail: no figures is fine; the product page reports errors
    return () => ac.abort();
  }, [module, org]);
  if (!items.length) return null;
  return (
    <div className="flex flex-wrap gap-2">
      {items.map((i) => (
        <Link key={i.label} to={`/${org}/${module.id}${i.path ? `/${i.path}` : ""}`} className={chip}>
          <span className={`font-bold tabular-nums ${i.tone === "danger" && i.value > 0 ? "text-danger" : ""}`}>{i.value.toLocaleString()}</span>
          {i.label}
        </Link>
      ))}
    </div>
  );
}

/** /:org: the products (org-wide views with live figures) and the projects (each opening the products filtered to it). */
export function OrgOverview() {
  const { org, can } = useTenant();
  const scope = useContext(ScopeCtx)!;
  const products = visibleModules(modules, can);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Building2 />} title={org.name} />
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Products</h2>
        {products.length === 0 ? (
          <EmptyState title="No products available" description="Your role gives you access to none of the products. Ask an admin for access." />
        ) : (
          <CardGrid>
            {products.map((m) => (
              <Card
                key={m.id}
                href={`/${org.slug}/${m.id}`}
                renderLink={cardLink}
                title={
                  <span className="flex items-center gap-2">
                    <m.icon aria-hidden className="size-5 text-accent" />
                    {m.label}
                  </span>
                }
                description={m.description}
                actions={<ProductSummary module={m} org={org.slug} />}
              />
            ))}
          </CardGrid>
        )}
      </section>
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Projects</h2>
        {scope.projects.length === 0 ? (
          <EmptyState title="No projects yet" description="Projects group the data of one app. An admin creates them in the organization settings." />
        ) : (
          <CardGrid>
            {scope.projects.map((p) => {
              const inProject = modules.filter((m) => projectsWith(scope, m.viewPermission).some((x) => x.slug === p.slug));
              return (
                <Card
                  key={p.slug}
                  title={p.name}
                  description={p.slug}
                  href={projectHome(scope, org.slug, p.slug)}
                  renderLink={cardLink}
                  actions={
                    inProject.length > 0 && (
                      <div className="flex flex-wrap gap-2">
                        {inProject.map((m) => (
                          <Link key={m.id} to={withFilters(`/${org.slug}/${m.id}`, { project: p.slug })} className={chip} aria-label={`${m.label} in ${p.name}`}>
                            <m.icon aria-hidden />
                            {m.label}
                          </Link>
                        ))}
                      </div>
                    )
                  }
                />
              );
            })}
          </CardGrid>
        )}
      </section>
    </div>
  );
}

/** /:org/:project/...: the URL of the project-first model, redirected to the org-wide view filtered to the project. */
export function LegacyRedirect() {
  const { org, can } = useTenant();
  const { project = "" } = useParams();
  const { pathname, search } = useLocation();
  const to = legacyTarget(modules, pathname, search, org.slug, project, visibleModules(modules, can)[0]?.id);
  if (to) return <Navigate to={to} replace />;
  if (pathname.replace(/\/+$/, "") === `/${org.slug}/${project}`) {
    return <EmptyState title="No products available" description="Your role gives you access to none of the products in this project. Ask an admin for access." />;
  }
  return <NotFound />;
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
