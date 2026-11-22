import { useContext, useEffect, useState, type ReactNode } from "react";
import { Link, Navigate } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Card, CardGrid } from "@a31labs/rax/card";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Spinner } from "@a31labs/rax/spinner";
import { api } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { modules } from "@/modules";
import { rootTarget, store, visibleModules, withEnv } from "./routing";
import { ScopeCtx } from "./tenant";

// rax Button renders a <button>; navigation stays a real link, styled with rax's button classes.
const linkButton = "rax-btn rax-btn--primary";

/** "/": the last used org and project, or onboarding when the user has no org yet. */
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

/** /:org: the products and the projects of the organization. */
export function OrgOverview() {
  const { org } = useTenant();
  const scope = useContext(ScopeCtx)!;
  const link = ({ href, className, children }: { href: string; className: string; children: ReactNode }) => (
    <Link to={href} className={className}>{children}</Link>
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={org.name} />
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Products</h2>
        <CardGrid>
          {modules.map((m) => (
            <Card
              key={m.id}
              title={
                <span className="flex items-center gap-2">
                  <m.icon aria-hidden className="size-5 text-accent" />
                  {m.label}
                </span>
              }
              description={m.description}
            />
          ))}
        </CardGrid>
      </section>
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Projects</h2>
        {scope.projects.length === 0 ? (
          <EmptyState title="No projects yet" description="Projects group the data of one app. An admin creates them in the organization settings." />
        ) : (
          <CardGrid>
            {scope.projects.map((p) => (
              <Card key={p.slug} title={p.name} description={p.slug} href={`/${org.slug}/${p.slug}`} renderLink={link} />
            ))}
          </CardGrid>
        )}
      </section>
    </div>
  );
}

/** /:org/:project: opens the first product the user may see. */
export function ProjectIndex() {
  const { org, project, environment, can } = useTenant();
  const first = visibleModules(modules, can)[0];
  if (first) return <Navigate to={withEnv(`/${org.slug}/${project!.slug}/${first.id}`, environment)} replace />;
  return <EmptyState title="No products available" description="Your role gives you access to none of the products in this project. Ask an admin for access." />;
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
