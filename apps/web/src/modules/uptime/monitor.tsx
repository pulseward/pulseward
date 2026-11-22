import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Pause, Pencil, Play, Radio, RefreshCw, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ChartContainer, ChartTooltip, ChartTooltipContent, chartVar } from "@a31labs/rax/chart";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { api } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { monitorMarkdown } from "./ai";
import { fmtDuration, fmtInterval, fmtMs, fmtPct, linkButton, shownStatus, StatusBadge, TYPE_LABEL, UptimeBars, useApi, usePoll, useUptime, validId } from "./lib";
import type { ChartPoint, CheckResult, Incident, Monitor, Stats } from "./types";

export function MonitorPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const id = validId(useParams().id);
  const res = useApi<{ monitor: Monitor; stats: Stats }>(id && u.api(`/monitors/${id}`));
  const incidents = useApi<{ incidents: Incident[] }>(id && u.api("/incidents", { monitor: id }));
  usePoll(res.reload);
  const [busy, setBusy] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string>();
  const [confirmDelete, setConfirmDelete] = useState(false);

  if (!id || res.error)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Radio />} title="Monitor" />
        <Panel>
          <EmptyState
            title="Monitor not found"
            description={res.error?.message ?? "It may have been deleted, or it belongs to a project you cannot see."}
            action={
              <Link to={u.href("")} className={linkButton.primary}>
                Back to monitors
              </Link>
            }
          />
        </Panel>
      </div>
    );
  const m = res.data?.monitor;
  const stats = res.data?.stats;
  const canManage = u.can("uptime.monitors.manage");

  const act = async (action: "pause" | "resume" | "check") => {
    setBusy(action);
    setActionError(undefined);
    try {
      await api(`${u.apiBase}/monitors/${id}/${action}`, { method: "POST" });
      if (action === "check") await new Promise((r) => setTimeout(r, 2500)); // the scheduler picks it up within a second
      res.reload();
    } catch (e) {
      setActionError((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const aiText = async () => {
    const r = await api<{ results: CheckResult[] }>(u.api(`/monitors/${id}/results`));
    return monitorMarkdown(m!, stats, r.results, incidents.data?.incidents ?? []);
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Radio />}
        title={m?.name ?? "Monitor"}
        breadcrumbs={[{ label: m?.type === "heartbeat" ? "Heartbeats" : "Monitors", href: u.href(m?.type === "heartbeat" ? "/heartbeats" : "") }, { label: m?.name ?? "…" }]}
        actions={
          m && (
            <div className="flex flex-wrap gap-2">
              <CopyForAI getText={aiText} />
              {canManage && m.type !== "heartbeat" && !m.paused && (
                <Button onClick={() => void act("check")} loading={busy === "check"}>
                  <RefreshCw aria-hidden size={16} /> Check now
                </Button>
              )}
              {canManage && (
                <Button onClick={() => void act(m.paused ? "resume" : "pause")} loading={busy === "pause" || busy === "resume"}>
                  {m.paused ? <Play aria-hidden size={16} /> : <Pause aria-hidden size={16} />} {m.paused ? "Resume" : "Pause"}
                </Button>
              )}
              {canManage && (
                <Link to={u.href(`/monitors/${m.id}/edit`)} className={linkButton.secondary}>
                  <Pencil aria-hidden size={16} /> Edit
                </Link>
              )}
              {canManage && (
                <Button variant="danger" onClick={() => setConfirmDelete(true)}>
                  <Trash2 aria-hidden size={16} /> Delete
                </Button>
              )}
            </div>
          )
        }
      />
      {actionError && <Alert tone="danger">{actionError}</Alert>}
      {m && (
        <>
          <div className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge status={shownStatus(m)} />
              {m.inMaintenance && <StatusBadge status="maintenance" />}
              <span className="text-sm text-ink-2">
                since <RelativeTime date={m.statusSince} /> · {TYPE_LABEL[m.type]} · {m.config.cron ? `cron ${m.config.cron} (${m.config.timezone})` : `every ${fmtInterval(m.interval)}`}
                {m.retries > 0 && ` · ${m.retries} ${m.retries === 1 ? "retry" : "retries"}`}
              </span>
            </div>
            {m.lastMessage && shownStatus(m) !== "up" && (
              <Alert tone={m.status === "down" ? "danger" : "warn"} title="Last check">
                {m.lastMessage}
              </Alert>
            )}
            <div className="flex flex-col gap-1 text-sm">
              <span>
                Target: <Copyable value={m.target} what="target" mono />
              </span>
              <span>
                Monitor ID: <Copyable value={m.id} what="monitor ID" mono />
              </span>
              <span className="text-ink-2">Project {m.project}</span>
            </div>
          </div>
          {m.type === "heartbeat" && m.pushPath && <PushPanel pushPath={m.pushPath} id={m.id} />}
          <StatGrid>
            <Stat label="Uptime 24h" value={fmtPct(stats?.uptime["24h"])} hint={`${stats?.checks ?? 0} checks`} />
            <Stat label="Uptime 7d" value={fmtPct(stats?.uptime["7d"])} />
            <Stat label="Uptime 30d" value={fmtPct(stats?.uptime["30d"])} />
            <Stat label="Uptime 90d" value={fmtPct(stats?.uptime["90d"])} />
            <Stat label={m.type === "heartbeat" ? "Run time p50 / p95" : "Response p50 / p95"} value={stats?.p50Ms == null ? "–" : `${stats.p50Ms.toLocaleString()} / ${fmtMs(stats.p95Ms)}`} hint="24h" />
            {m.tlsExpiresAt && <Stat label="Certificate expires" value={<RelativeTime date={m.tlsExpiresAt} />} />}
          </StatGrid>
          <ResponseChart id={m.id} title={m.type === "heartbeat" ? "Run time" : "Response time"} />
          <Panel title="Last 90 days" description="Daily uptime (UTC days). Hover a day for its value.">
            <UptimeBars days={m.days ?? []} label={`${m.name}, last 90 days`} />
          </Panel>
          <DataTable
            title="Incidents"
            label="Incidents"
            rows={incidents.data?.incidents ?? []}
            getRowId={(i) => i.id}
            state={incidents.state}
            pageSize={10}
            rowHref={(i) => u.href(`/incidents/${i.id}`)}
            onRowNavigate={(h) => navigate(h)}
            columns={incidentColumns}
            empty={{ title: "No incidents", description: "Down and degraded periods of this monitor show up here." }}
          />
          <CheckLog id={m.id} />
        </>
      )}
      {m && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={`Delete "${m.name}"?`}
          description="Checks stop, and its incidents, statistics and status page entries are deleted. Alert history stays until it expires."
          confirmLabel="Delete monitor"
          onConfirm={async () => {
            await api(`${u.apiBase}/monitors/${m.id}`, { method: "DELETE" });
            navigate(u.href(m.type === "heartbeat" ? "/heartbeats" : ""));
          }}
        />
      )}
    </div>
  );
}

export const incidentColumns: Column<Incident>[] = [
  {
    id: "kind",
    header: "Incident",
    cell: (i) => (
      <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
        <span className="truncate">{i.kind === "down" ? "Down" : "Degraded"}</span>
        <span className="truncate text-sm font-normal text-ink-2" title={i.cause}>
          {i.cause}
        </span>
      </span>
    ),
  },
  { id: "status", header: "Status", cell: (i) => <StatusBadge status={i.resolvedAt ? "up" : i.kind} /> },
  { id: "started", header: "Started", cell: (i) => <RelativeTime date={i.startedAt} /> },
  { id: "duration", header: "Duration", numeric: true, cell: (i) => `${fmtDuration(i.durationSeconds)}${i.resolvedAt ? "" : " so far"}` },
];

function PushPanel({ pushPath, id }: { pushPath: string; id: string }) {
  const url = `${window.location.origin}${pushPath}`;
  return (
    <Panel title="Push URL" description="Call it when the job succeeds. /start before a run records its run time; /fail reports a failure at once.">
      <div className="flex flex-col gap-4">
        <CopyField label="Push URL" value={url} />
        <CodeBlock
          title="Shell"
          language="sh"
          code={`# at the end of the job\ncurl -fsS -m 10 --retry 3 ${url}\n\n# optional: measure the run time, report failures\ncurl -fsS -m 10 ${url}/start\n./job.sh && curl -fsS -m 10 ${url} || curl -fsS -m 10 ${url}/fail`}
        />
        <p className="m-0 text-sm text-ink-2">
          With an uptime ingest key instead of the token: <span className="font-mono break-all">{`${window.location.origin}/ingest/uptime/v1/heartbeat/${id}`}</span> with{" "}
          <span className="font-mono">Authorization: Bearer &lt;key&gt;</span> or <span className="font-mono">?key=</span>.
        </p>
      </div>
    </Panel>
  );
}

const RANGES = [
  { value: "24h", label: "24 hours" },
  { value: "7d", label: "7 days" },
  { value: "30d", label: "30 days" },
];

function ResponseChart({ id, title }: { id: string; title: string }) {
  const u = useUptime();
  const [range, setRange] = useState("24h");
  const res = useApi<{ points: ChartPoint[] }>(u.api(`/monitors/${id}/chart`, { range }));
  const points = res.data?.points ?? [];
  const timed = points.filter((p) => p.avgMs !== null);
  const avg = timed.length ? Math.round(timed.reduce((s, p) => s + (p.avgMs ?? 0), 0) / timed.length) : null;
  const failing = points.reduce((s, p) => s + p.down, 0);
  const tick = (t: string) => new Date(t).toLocaleString(undefined, range === "24h" ? { hour: "numeric", minute: "2-digit" } : { month: "short", day: "numeric" });
  return (
    <Panel title={title} actions={<SegmentedControl label="Range" value={range} onValueChange={setRange} items={RANGES} />}>
      <figure className="m-0 flex flex-col gap-2">
        <ChartContainer config={{ avgMs: { label: "Average ms", color: 1 }, maxMs: { label: "Max ms", color: "neutral" } }} height={200} label={`${title}, ${range}: average ${fmtMs(avg)}`}>
          <AreaChart data={points} margin={{ top: 4, right: 4, bottom: 0, left: -8 }}>
            <CartesianGrid vertical={false} />
            <XAxis dataKey="t" tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={32} />
            <YAxis tickLine={false} axisLine={false} width={56} tickFormatter={(v: number) => (v >= 1000 ? `${+(v / 1000).toFixed(1)} s` : `${v} ms`)} />
            <ChartTooltip content={<ChartTooltipContent formatter={(v) => fmtMs(Number(v))} />} labelFormatter={(t) => tick(String(t))} />
            <Area dataKey="maxMs" stroke={chartVar("maxMs")} fill="transparent" strokeWidth={1} isAnimationActive={false} />
            <Area dataKey="avgMs" stroke={chartVar("avgMs")} fill={chartVar("avgMs")} fillOpacity={0.15} strokeWidth={2} isAnimationActive={false} />
          </AreaChart>
        </ChartContainer>
        <figcaption className="text-sm text-ink-2">
          Average {fmtMs(avg)} {failing > 0 ? `· ${failing} failed checks in this range` : "· no failed checks in this range"}
        </figcaption>
      </figure>
    </Panel>
  );
}

function CheckLog({ id }: { id: string }) {
  const u = useUptime();
  const [params, setParams] = useSearchParams();
  const filter = params.get("checks") ?? "problems";
  const path = u.api(`/monitors/${id}/results`, { status: filter === "all" ? null : "problems" });
  const res = useApi<{ results: CheckResult[]; nextCursor: string | null }>(path);
  const [more, setMore] = useState<{ for: string; rows: CheckResult[]; next: string | null } | null>(null);
  const extra = more?.for === path ? more : null;
  const rows = [...(res.data?.results ?? []), ...(extra?.rows ?? [])];
  const next = extra ? extra.next : (res.data?.nextCursor ?? null);
  const columns: Column<CheckResult>[] = [
    { id: "time", header: "Time", cell: (r) => <RelativeTime date={r.checkedAt} /> },
    { id: "status", header: "Result", cell: (r) => <StatusBadge status={r.status} /> },
    { id: "ms", header: "Response", numeric: true, cell: (r) => fmtMs(r.responseMs) },
    {
      id: "message",
      header: "Message",
      cell: (r) =>
        r.message && (
          <span className="block max-w-xl truncate" title={r.message}>
            {r.message}
          </span>
        ),
    },
  ];
  return (
    <div className="flex flex-col gap-2">
      <DataTable
        title="Check log"
        description={`Raw results are kept for the retention period. ${filter === "all" ? "All checks." : "Only failed and degraded checks."}`}
        actions={
          <SegmentedControl
            label="Checks"
            value={filter}
            onValueChange={(v) =>
              setParams((p) => {
                if (v === "problems") p.delete("checks");
                else p.set("checks", v);
                return p;
              })
            }
            items={[
              { value: "problems", label: "Problems" },
              { value: "all", label: "All" },
            ]}
          />
        }
        label="Check log"
        rows={rows}
        columns={columns}
        getRowId={(r) => r.checkedAt}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={1000}
        empty={{ title: filter === "all" ? "No checks yet" : "No failed checks", description: "Results appear after the first check." }}
      />
      {next && (
        <div>
          <Button
            onClick={async () => {
              const page = await api<{ results: CheckResult[]; nextCursor: string | null }>(`${path}${path.includes("?") ? "&" : "?"}before=${encodeURIComponent(next)}`);
              setMore({ for: path, rows: [...(extra?.rows ?? []), ...page.results], next: page.nextCursor });
            }}
          >
            Load more
          </Button>
        </div>
      )}
    </div>
  );
}
