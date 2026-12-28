// SPDX-License-Identifier: AGPL-3.0-only

import { Fragment, useCallback, useEffect, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { CheckCircle2, Circle } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { FieldGroup } from "@a31labs/rax/field";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ChannelPicker, useChannels } from "@/kernel/channels";
import { useTenant } from "@/kernel/context";
import { useAction } from "@/kernel/data";
import { textLink } from "@/kernel/entity-link";
import type { ModuleDef, Summary } from "@/kernel/module";
import { moduleEnabled, withFilters } from "./routing";
import type { Disabling } from "./scope";

const summaries = new Map<string, { promise: Promise<Summary>; ctl: AbortController; users: number }>();

/**
 * `module.summary`, shared by callers asking at the same time (the project overview's panel and its
 * setup banner): one request while it is in flight, aborted only once every caller aborted.
 */
export function loadSummary(m: ModuleDef, org: string, signal: AbortSignal, project?: string): Promise<Summary> {
  if (signal.aborted) return Promise.reject(signal.reason);
  const key = `${m.id}|${org}|${project ?? ""}`;
  let e = summaries.get(key);
  if (!e || e.ctl.signal.aborted) {
    // An aborted entry is never joined: its request is cancelled even if it has not settled yet.
    const ctl = new AbortController();
    const promise = m.summary!(org, ctl.signal, project);
    const entry = { promise, ctl, users: 0 };
    e = entry;
    summaries.set(key, entry);
    const drop = () => summaries.get(key) === entry && summaries.delete(key);
    promise.then(drop, drop);
  }
  const entry = e;
  entry.users++;
  signal.addEventListener(
    "abort",
    () => {
      if (--entry.users > 0) return;
      entry.ctl.abort();
      if (summaries.get(key) === entry) summaries.delete(key);
    },
    { once: true },
  );
  return new Promise((resolve, reject) => {
    entry.promise.then(resolve, reject);
    signal.addEventListener("abort", () => reject(signal.reason), { once: true });
  });
}

/** Per product: data arrived (or its app connected), and whether the project has an alert rule (null = not the user's to manage). */
type Status = { data: boolean | null; alert: boolean | null };

/**
 * What is still open in a project's setup: a notification channel, data (or a connected app) per
 * product, an alert rule per product the user may configure. From the products' own `summary` and
 * `alerts.has`; `reload` after creating rules. Without a project: data across the org and the channel only.
 */
export function useFinishSetup(products: ModuleDef[], project: string | null) {
  const { org, can, canIn } = useTenant();
  const channels = useChannels();
  const [status, setStatus] = useState<Record<string, Status> | null>(null);
  const [tick, setTick] = useState(0);
  const reload = useCallback(() => setTick((n) => n + 1), []);
  const managed = project ? products.filter((m) => m.alerts && canIn(project, m.alerts.permission)).map((m) => m.id) : [];
  // Products and permission checks are new objects on every render; this key says when they changed.
  const key = [org.slug, project, products.map((m) => m.id).join(), managed.join(), tick].join("|");
  useEffect(() => {
    const ctl = new AbortController();
    void Promise.all(
      products.map(async (m): Promise<[string, Status]> => {
        const [data, alert] = await Promise.all([
          m.summary ? loadSummary(m, org.slug, ctl.signal, project ?? undefined).then((s) => s.setUp, () => null) : null,
          project && managed.includes(m.id) ? m.alerts!.has(org.slug, project).catch(() => null) : null,
        ]);
        return [m.id, { data, alert }];
      }),
    ).then((rows) => !ctl.signal.aborted && setStatus(Object.fromEntries(rows)));
    return () => ctl.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key covers products, managed and the reload tick
  }, [key]);
  const missingAlerts = status ? products.filter((m) => managed.includes(m.id) && status[m.id]?.alert === false) : [];
  const open = status
    ? (channels.loaded && !channels.list.some((c) => c.enabled) ? 1 : 0) + products.filter((m) => status[m.id]?.data === false).length + missingAlerts.length
    : 0;
  // settled: `open` is final; channels that cannot load (an error, no permission) are left out instead of waiting forever.
  const settled = !!status && (channels.loaded || !!channels.error || !can("notify.channels.view"));
  return { status, channels, missingAlerts, open, reload, loaded: !!status && channels.loaded, settled };
}

/** Finish setup without a selected project: every project with its open steps, each linking to its checklist. */
export function FinishSetupProjects({ products }: { products: ModuleDef[] }) {
  const { projects } = useTenant();
  if (projects.length === 0) return <p className="m-0 text-sm text-ink-2">No projects yet.</p>;
  return (
    <ul className="m-0 flex list-none flex-col gap-2 p-0">
      {projects.map((p) => (
        <ProjectRow key={p.slug} products={products} project={p} />
      ))}
    </ul>
  );
}

// ponytail: one status load per project (summaries + channels each); fine for a handful of projects, share the channel load if orgs grow large.
function ProjectRow({ products, project }: { products: ModuleDef[]; project: Disabling & { slug: string; name: string } }) {
  const { org } = useTenant();
  // `products` is the unfiltered view's list: it still has those only this project disables.
  const s = useFinishSetup(products.filter((m) => moduleEnabled(m.id, org, [project], project.slug)), project.slug);
  const link = (
    <Link to={withFilters(`/${org.slug}/connect`, { project: project.slug })} className={textLink}>
      {project.name}
    </Link>
  );
  if (!s.settled)
    return (
      <li className="flex items-center gap-2 text-sm">
        <Circle aria-hidden size={18} className="text-ink-3" /> {link} <Skeleton width="6rem" className="h-4" />
      </li>
    );
  return (
    <li className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
      {s.open === 0 ? <CheckCircle2 aria-hidden size={18} className="text-ok" /> : <Circle aria-hidden size={18} className="text-ink-3" />}
      {link}
      <span className="text-ink-2">{s.open === 0 ? "Everything set up" : `${s.open} ${s.open === 1 ? "step" : "steps"} open`}</span>
    </li>
  );
}

/** The checklist of the Connect page: every open step with its way forward, and the recommended alert rules in one click. */
export function FinishSetup({ products, project, s }: { products: ModuleDef[]; project: { slug: string; name: string }; s: ReturnType<typeof useFinishSetup> }) {
  const { org } = useTenant();
  const [picked, setPicked] = useState<string[] | null>(null);
  const act = useAction();
  if (!s.loaded) return <Skeleton width="100%" className="h-32" />;
  const enabled = s.channels.list.filter((c) => c.enabled); // a disabled channel delivers nothing
  const chosen = picked ?? (enabled.length === 1 ? [enabled[0]!.id] : []);
  const createAll = () =>
    act.run(async () => {
      for (const m of s.missingAlerts) await m.alerts!.create(org.slug, project.slug, chosen);
      s.reload();
    });
  const hasChannel = enabled.length > 0;
  return (
    <div className="flex flex-col gap-4">
      <ul className="m-0 flex list-none flex-col gap-2 p-0">
        <Step done={hasChannel} label="A notification channel for alerts">
          {!hasChannel && (
            <Link to={s.channels.newHref} className={textLink}>
              Add a channel
            </Link>
          )}
        </Step>
        {products.map((m) => {
          const st = s.status![m.id];
          return (
            <Fragment key={m.id}>
              {st?.data !== null && (
                <Step done={!!st?.data} label={`${m.label}: data arriving or the app connected`}>
                  {!st?.data && m.nav.some((n) => n.path === "connect") && (
                    <Link to={withFilters(`/${org.slug}/${m.id}/connect`, { project: project.slug })} className={textLink}>
                      Open its setup
                    </Link>
                  )}
                </Step>
              )}
              {st?.alert !== null && st?.alert !== undefined && (
                <Step done={st.alert} label={`${m.label}: an alert rule`}>
                  {!st.alert && <span className="text-ink-2">Recommended: {m.alerts!.recommended}</span>}
                </Step>
              )}
            </Fragment>
          );
        })}
      </ul>
      {s.missingAlerts.length > 0 && hasChannel && (
        <div className="flex flex-col gap-3 border-t border-line pt-4">
          <FieldGroup label="Send the recommended alerts to" error={act.field("channels") ?? act.field("channelIds")}>
            <ChannelPicker channels={s.channels} value={chosen} onChange={setPicked} />
          </FieldGroup>
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          <div>
            <Button variant="primary" onClick={() => void createAll()} loading={act.busy} disabled={chosen.length === 0}>
              Create the recommended alerts ({s.missingAlerts.map((m) => m.label).join(", ")})
            </Button>
          </div>
        </div>
      )}
      {s.open === 0 && <Alert tone="ok">Everything is set up for {project.name}.</Alert>}
    </div>
  );
}

/** Project overview: how many setup steps are open, linking to the checklist (nothing while all are done or loading). */
export function FinishSetupBanner({ products, project }: { products: ModuleDef[]; project: string }) {
  const { org } = useTenant();
  const s = useFinishSetup(products, project);
  if (!s.loaded || s.open === 0) return null;
  return (
    <Alert tone="info" title={`Finish the setup: ${s.open} ${s.open === 1 ? "step" : "steps"} open`}>
      Data, a notification channel and the recommended alert rules.{" "}
      <Link to={withFilters(`/${org.slug}/connect`, { project })} className={textLink}>
        Open the checklist
      </Link>
    </Alert>
  );
}

function Step({ done, label, children }: { done: boolean; label: string; children?: ReactNode }) {
  return (
    <li className="flex items-start gap-2 text-sm">
      {done ? <CheckCircle2 aria-hidden size={18} className="shrink-0 text-ok" /> : <Circle aria-hidden size={18} className="shrink-0 text-ink-3" />}
      <span className="flex min-w-0 flex-wrap gap-x-2 gap-y-1">
        <span className={done ? "text-ink-2" : "font-medium"}>{label}</span>
        <span className="sr-only">{done ? "(done)" : "(open)"}</span>
        {children}
      </span>
    </li>
  );
}
