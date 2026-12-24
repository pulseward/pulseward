// SPDX-License-Identifier: AGPL-3.0-only

import { lazy, Suspense, useCallback, useContext, useEffect, useState } from "react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Link, Navigate, Outlet, useLocation, useNavigate, useParams } from "react-router";
import { usePhone } from "@/kernel/media";
import { textLink } from "@/kernel/entity-link";
import { ArrowRight, Building2, CircleAlert, FolderKanban, Plug, Settings } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Avatar } from "@a31labs/rax/avatar";
import { Card, CardGrid } from "@a31labs/rax/card";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Spinner } from "@a31labs/rax/spinner";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { api } from "@/kernel/api";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { useSession, useTenant } from "@/kernel/context";
import { LoadError, usePoll } from "@/kernel/data";
import { SetupOverlay } from "@/kernel/setup-guide";
import type { ModuleDef, Summary, SummaryItem } from "@/kernel/module";
import { modules } from "@/modules";
import { legacyTarget, moduleEnabled, rootTarget, store, summaryHref, visibleModules, withFilters } from "./routing";
import { setupPrompt } from "./setup-prompt";
import { FinishSetupBanner, loadSummary } from "./finish-setup";
import { UsageBanner } from "@/core/usage/banner";
import { projectsWith, ScopeCtx } from "./scope";

const ProductChart = lazy(() => import("./product-chart"));

/** /account/...: inside the last used org's Settings (/:org/settings/account/...), or here when the user has no org. */
export function AccountRedirect() {
  const { pathname, search, hash } = useLocation();
  const [to, setTo] = useState<string | null>();
  useEffect(() => {
    const ac = new AbortController();
    api<{ orgs: { slug: string }[] }>("/api/v1/orgs", { signal: ac.signal }).then(
      (r) => setTo(r.orgs.length ? `${rootTarget(r.orgs, store.get)}/settings${pathname}${search}${hash}` : null),
      () => !ac.signal.aborted && setTo(null), // the account pages work without an org
    );
    return () => ac.abort();
  }, [pathname, search, hash]);
  if (to) return <Navigate to={to} replace />;
  if (to === null) return <Outlet />;
  return <div className="grid place-items-center py-16"><Spinner /></div>;
}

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

const DAY = " (24 h)";

/** A product's live figures (ModuleDef.summary), each with its trend and linking to the rows it counts. */

function ProductPanel({ module, org, project, onData }: { module: ModuleDef; org: string; project: string | null; onData: OnData }) {
  const tenant = useTenant();
  const phone = usePhone();
  const [summary, setSummary] = useState<Summary | null>(module.summary ? null : { items: [], setUp: false });
  // A failed load is no "not set up": it shows the error with Retry, never the setup overlay.
  const [attempt, setAttempt] = useState(0);
  const key = `${org}|${project ?? ""}|${attempt}`;
  const [failed, setFailed] = useState<{ key: string; error: Error } | null>(null);
  const error = failed?.key === key ? failed.error : null;
  // Live figures: reloaded every 30 s while the tab is visible; the count restarts with the scope.
  const [poll, setPoll] = useState({ key, n: 0 });
  const tick = poll.key === key ? poll.n : 0;
  usePoll(() => setPoll((p) => ({ key, n: (p.key === key ? p.n : 0) + 1 })), 30000);
  useEffect(() => {
    if (!module.summary) return;
    const ac = new AbortController();
    loadSummary(module, org, ac.signal, project ?? undefined).then((s) => {
      setSummary(s);
      setFailed(null);
    }, (e: Error) => {
      if (ac.signal.aborted || tick > 0) return; // a failed refresh keeps the last figures, the next tick retries
      setSummary(null);
      setFailed({ key, error: e });
    });
    return () => ac.abort();
  }, [module, org, project, key, tick]);
  const items = summary?.items ?? null;
  const hasData = !!summary?.setUp; // data ever arrived, not just in the figures' period
  useEffect(() => {
    if (items) onData(module.id, hasData);
  }, [items, hasData, module.id, onData]);
  const connect = module.nav.some((n) => n.path === "connect");
  const trends = items?.filter((i) => i.trend && i.trend.length > 1) ?? [];
  const shares = !!items?.length && items.every((i) => i.tone) && items.some((i) => i.value > 0);
  const alert = items?.some((i) => i.tone === "danger" && i.value > 0);
  return (
    <Panel
      // the body (last child) fills the row's height, so "Start setup" sits in its middle in a shorter panel too
      className="flex flex-col *:last:flex-1"
      title={phone && items?.some((i) => i.label.endsWith(DAY)) ? `${module.label} · 24 h` : module.label}
      // Phones: no description, so a panel is a glance (name, figures, recent checks or shares).
      description={phone ? undefined : module.description}
      icon={<module.icon aria-hidden />}
      iconTone={alert ? "danger" : "accent"}
      actions={
        <ButtonLink href={withFilters(`/${org}/${module.id}`, { project })} variant="ghost" size="sm" aria-label={`Open ${module.label}`}>
          Open
          <ArrowRight aria-hidden />
        </ButtonLink>
      }
    >
      {error ? (
        <LoadError title="Could not load" error={error} retry={() => setAttempt((n) => n + 1)} />
      ) : items === null ? (
        <Skeleton width="100%" className="h-[200px]" />
      ) : items.length === 0 ? (
        <p className="m-0 text-sm text-ink-2">No figures yet.</p>
      ) : (
        // Not set up yet (no data ever, same rule as useNothingSetUp): the empty frame behind, the first step in front.
        <SetupOverlay
          active={!hasData}
          className="flex flex-col gap-3"
          href={withFilters(`/${org}/${module.id}${connect ? "/connect" : ""}`, { project })}
          prompt={module.setupPrompt && (() => setupPrompt([module], { origin: window.location.origin, org: tenant.org, project: tenant.project }))}
        >
          {/* Phones: the figures compact, two or three per row so none is left alone. Three share the width by
              their content and leave "(24 h)" to the title, so label and figure stay on one line. */}
          {phone ? (
            <StatGrid className={items.length === 1 ? "grid-cols-1" : items.length % 3 === 0 || items.length > 4 ? "grid-cols-[repeat(3,auto)]" : "grid-cols-2"}>
              {items.map((i) => {
                const attention = i.value > 0 && (i.tone === "danger" || i.tone === "warn") ? i.tone : undefined;
                return (
                  <Stat
                    key={i.label}
                    href={summaryHref(org, module.id, i.path, project)}
                    label={i.label.replace(DAY, "")}
                    value={i.value < 10_000 ? i.value.toLocaleString() : i.value.toLocaleString(undefined, { notation: "compact", maximumFractionDigits: 1 })}
                    tone={attention}
                    size="sm"
                  />
                );
              })}
            </StatGrid>
          ) : (
            <StatGrid separate>
              {items.map((i) => {
                const n = trends.indexOf(i);
                const attention = i.value > 0 && (i.tone === "danger" || i.tone === "warn") ? i.tone : undefined;
                return (
                  <Stat
                    key={i.label}
                    href={summaryHref(org, module.id, i.path, project)}
                    label={i.label}
                    value={i.value.toLocaleString()}
                    size="lg"
                    tone={attention}
                    // The alert icon goes into the hint, next to the number: Stat's `icon` switches to another layout (bold label,
                    // value lower), so stats with and without attention would look different side by side.
                    hint={
                      attention || (n >= 0 && trends.length > 1) ? (
                        <span aria-hidden className="inline-flex items-center gap-2">
                          {n >= 0 && trends.length > 1 && <span className="inline-block size-2.5 rounded-full" style={{ background: `var(--rax-chart-${n + 1})` }} />}
                          {attention && <CircleAlert className={`size-4 ${attention === "danger" ? "text-danger" : "text-warn"}`} />}
                        </span>
                      ) : undefined
                    }
                  />
                );
              })}
            </StatGrid>
          )}
          {module.SummaryView ? (
            <Suspense fallback={<Skeleton width="100%" className="h-[140px]" />}>
              <module.SummaryView org={org} project={project} />
            </Suspense>
          ) : trends.length > 0 && !phone ? (
            <Suspense fallback={<Skeleton width="100%" className="h-[140px]" />}>
              <ProductChart items={items} label={module.label} />
            </Suspense>
          ) : (
            shares && <ShareBar items={items} />
          )}
        </SetupOverlay>
      )}
    </Panel>
  );
}

const shareTone = { danger: "bg-danger", warn: "bg-warn", ok: "bg-ok" } as const;

/** The figures' shares of their total as one bar (e.g. monitors down / degraded / up). */
function ShareBar({ items }: { items: SummaryItem[] }) {
  const total = items.reduce((s, i) => s + i.value, 0);
  return (
    <div className="flex h-3 gap-0.5 overflow-hidden rounded-full" role="img" aria-label={items.map((i) => `${i.value.toLocaleString()} ${i.label}`).join(", ")}>
      {items.map((i) => i.value > 0 && <span key={i.label} className={shareTone[i.tone!]} style={{ flexGrow: i.value / total }} />)}
    </div>
  );
}

type OnData = (module: string, hasData: boolean) => void;

/**
 * Whether nothing is set up yet: every visible product with figures has reported and shows no data. From the panels'
 * own summaries, so it costs no request.
 */
/** [no visible product has data, onData, some product has data] */
function useNothingSetUp(): [boolean, OnData, boolean] {
  const { can, moduleEnabled } = useTenant();
  const [withData, setWithData] = useState<Record<string, boolean>>({});
  const onData = useCallback<OnData>((id, has) => setWithData((d) => (d[id] === has ? d : { ...d, [id]: has })), []);
  const products = visibleModules(modules, can, moduleEnabled).filter((m) => m.summary);
  return [products.length > 0 && products.every((m) => withData[m.id] === false), onData, products.some((m) => withData[m.id])];
}

/**
 * Copies the guide for a coding assistant that connects an app to every product the user may see. Only while no product
 * has data: afterwards each panel still waiting for setup offers its own prompt.
 */
function SetupWithAI({ project, fresh }: { project: { slug: string; name: string } | null; fresh: boolean }) {
  const { org, can, moduleEnabled } = useTenant();
  const products = visibleModules(modules, can, moduleEnabled);
  if (!fresh || !products.some((m) => m.setupPrompt)) return null;
  return (
    <>
      <ButtonLink href={`/${org.slug}/connect?way=mcp${project ? `&project=${project.slug}` : ""}`} variant="ghost" title="Let an AI assistant set Pulseward up through MCP">
        <Plug aria-hidden /> Connect via MCP
      </ButtonLink>
      <CopyForAI label="Copy AI setup prompt" prompt getText={() => setupPrompt(products, { origin: window.location.origin, org, project })} />
    </>
  );
}

function ProductPanels({ org, project, onData }: { org: string; project: string | null; onData: OnData }) {
  const { can, moduleEnabled } = useTenant();
  const products = visibleModules(modules, can, moduleEnabled);
  if (products.length === 0) {
    return <EmptyState title="No products available" description="Your role gives you access to none of the products here. Ask an admin for access." />;
  }
  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
      {products.map((m) => (
        <ProductPanel key={m.id} module={m} org={org} project={project} onData={onData} />
      ))}
    </div>
  );
}

/** /:org: the products (org-wide figures and trends) and the projects (each opening its overview). */
export function OrgOverview() {
  const { org, can } = useTenant();
  const scope = useContext(ScopeCtx)!;
  const [fresh, onData, hasData] = useNothingSetUp();
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={org.name}
        icon={<Building2 />}
        actions={
          <>
            <SetupWithAI project={null} fresh={fresh} />
            {hasData && <AiActions org={org.slug} prompt="check" />}
          </>
        }
      />
      <UsageBanner />
      <ProductPanels org={org.slug} project={null} onData={onData} />
      <section className="flex flex-col gap-3">
        <h2 className="text-lg font-bold">Projects</h2>
        {scope.projects.length === 0 ? (
          <EmptyState
            title="No projects yet"
            description={can("tenancy.projects.manage") ? "Projects group the data of one app. Create one for each app you monitor." : "Projects group the data of one app. An admin creates them in the organization settings."}
            action={
              can("tenancy.projects.manage") && (
                <ButtonLink href={`/${org.slug}/settings/projects?new`} variant="primary">
                  Create project
                </ButtonLink>
              )
            }
          />
        ) : (
          <CardGrid>
            {scope.projects.map((p) => (
              <Card
                key={p.slug}
                title={
                  <span className="flex items-center gap-3">
                    <Avatar name={p.name} aria-hidden />
                    {/* slug in the title, not the description: .rax-card__desc clips (overflow: hidden) anything pulled up under the name */}
                    <span className="flex min-w-0 flex-col">
                      <span className="truncate">{p.name}</span>
                      {/* only when it tells something the name does not */}
                      {p.slug !== p.name.toLowerCase() && <span aria-hidden className="truncate font-mono text-xs text-ink-2">{p.slug}</span>}
                    </span>
                  </span>
                }
                href={`/${org.slug}/${p.slug}`}
                actions={<ProjectProducts org={org.slug} project={p.slug} />}
              />
            ))}
          </CardGrid>
        )}
      </section>
    </div>
  );
}

/** Shortcuts from a project card into the products the user may see in that project. */
function ProjectProducts({ org, project }: { org: string; project: string }) {
  const scope = useContext(ScopeCtx)!;
  const products = modules.filter(
    (m) => projectsWith(scope, m.viewPermission).some((p) => p.slug === project) && moduleEnabled(m.id, scope.org, scope.projects, project),
  );
  if (products.length === 0) return null;
  return (
    <div className="-mx-2 grid w-[calc(100%+1rem)] grid-cols-2 justify-items-start gap-1 border-t border-line pt-3">{/* -mx-2: the ghost buttons' text lines up with the card's */}
      {products.map((m) => (
        <ButtonLink key={m.id} href={withFilters(`/${org}/${m.id}`, { project })} variant="ghost" size="sm">
          <m.icon aria-hidden />
          {m.label}
        </ButtonLink>
      ))}
    </div>
  );
}

/** /:org/:project: the products' figures and trends filtered to the project. */
export function ProjectOverview() {
  const { org, project, can, moduleEnabled } = useTenant();
  const [fresh, onData, hasData] = useNothingSetUp();
  if (!project) return <NotFound />; // OrgScope already answers unknown projects; this only narrows the type
  const settings = can("tenancy.environments.manage") || can("tenancy.keys.manage");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={project.name}
        icon={<FolderKanban />}
        actions={
          <>
            <SetupWithAI project={project} fresh={fresh} />
            {hasData && <AiActions org={org.slug} prompt="check" project={project.slug} />}
            {settings && (
              <ButtonLink href={`/${org.slug}/${project.slug}/settings`}>
                <Settings aria-hidden />
                Project settings
              </ButtonLink>
            )}
          </>
        }
      />
      <FinishSetupBanner products={visibleModules(modules, can, moduleEnabled)} project={project.slug} />
      <ProductPanels org={org.slug} project={project.slug} onData={onData} />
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
      <PageHeader title="Select a project" description={`This ${module.label} page shows one project at a time.`} />
      {projects.length === 0 ? (
        <EmptyState title="No projects available" description={`You have access to ${module.label} in none of the projects.`} />
      ) : (
        <CardGrid>
          {projects.map((p) => (
            <Card key={p.slug} title={p.name} description={p.slug} href={to(p.slug)} />
          ))}
        </CardGrid>
      )}
      <Link to={`/${org.slug}`} className={`self-start ${textLink}`}>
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
      action={<ButtonLink href="/" variant="primary">Go to your dashboard</ButtonLink>}
    />
  );
}

export function TwoFactorRequired() {
  const session = useSession();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  // Same as the user menu's Sign out.
  const signOut = async () => {
    setBusy(true);
    await api("/api/v1/auth/logout", { method: "POST" }).catch(() => {}); // signed out either way
    await session.refresh();
    navigate("/login");
  };
  // 2FA on, but this session never passed it (it is older than the 2FA): a new sign-in does.
  if (session.user?.twoFactorEnabled) {
    return (
      <EmptyState
        title="Sign in again"
        description="This organization requires two-factor authentication. Your session started before you enabled it: sign out and sign in again with your code."
        action={
          <Button variant="primary" loading={busy} onClick={() => void signOut()}>
            Sign out
          </Button>
        }
      />
    );
  }
  return (
    <EmptyState
      title="Two-factor authentication required"
      description="This organization requires two-factor authentication. Turn it on for your account to continue."
      action={<ButtonLink href="/account/security" variant="primary">Set up two-factor authentication</ButtonLink>}
    />
  );
}
