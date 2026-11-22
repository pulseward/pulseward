import { Link, useNavigate, useSearchParams } from "react-router";
import { HeartPulse, Plus, Radio } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { Sparkline } from "@a31labs/rax/sparkline";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { monitorsMarkdown } from "./ai";
import { fmtInterval, fmtMs, fmtPct, linkButton, shownStatus, StatusBadge, TYPE_LABEL, UptimeBars, useApi, usePoll, useUptime } from "./lib";
import type { Counts, Monitor } from "./types";

const ALL = "*";
const STATUSES = ["down", "degraded", "up", "pending", "paused", "maintenance"] as const;
const STATUS_LABEL: Record<(typeof STATUSES)[number], string> = {
  down: "down",
  degraded: "degraded",
  up: "up",
  pending: "pending",
  paused: "paused",
  maintenance: "in maintenance",
};

/** Monitors (kind "checks") or heartbeats. Filters live in the URL; counts link to the filtered list. */
export function MonitorsPage({ kind = "checks" }: { kind?: "checks" | "heartbeats" }) {
  const u = useUptime();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const status = params.get("status") ?? "";
  const type = kind === "heartbeats" ? "heartbeat" : (params.get("type") ?? "");
  const q = params.get("q") ?? "";
  const res = useApi<{ monitors: Monitor[]; counts: Counts }>(u.api("/monitors", { status, type, q, kind: !type && kind === "checks" && "checks" }));
  usePoll(res.reload);
  const set = (key: string, value: string) =>
    setParams((p) => {
      if (value) p.set(key, value);
      else p.delete(key);
      return p;
    }, { replace: key === "q" });
  const canManage = u.can("uptime.monitors.manage");
  const heartbeats = kind === "heartbeats";
  const title = heartbeats ? "Heartbeats" : "Monitors";
  const listPath = heartbeats ? "/heartbeats" : "";

  const columns: Column<Monitor>[] = [
    {
      id: "name",
      header: heartbeats ? "Heartbeat" : "Monitor",
      sortValue: (m) => m.name,
      cell: (m) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={m.name}>
            {m.name}
          </span>
          <span className="truncate text-sm font-normal text-ink-2" title={m.target}>
            {TYPE_LABEL[m.type]} · {m.target}
            {!u.project && ` · ${m.project}`}
          </span>
        </span>
      ),
    },
    {
      id: "status",
      header: "Status",
      sortValue: (m) => ["down", "degraded", "pending", "up", "paused"].indexOf(shownStatus(m)),
      cell: (m) => (
        <span className="flex flex-col items-start gap-1">
          <StatusBadge status={shownStatus(m)} />
          {m.inMaintenance && <StatusBadge status="maintenance" />}
        </span>
      ),
    },
    {
      id: "bars",
      header: "Last 30 days",
      cell: (m) => (
        <span className="block w-40">
          <UptimeBars days={m.days ?? []} label={`${m.name}, last 30 days`} height={20} />
        </span>
      ),
    },
    { id: "uptime", header: "24h", numeric: true, sortValue: (m) => m.uptime24h ?? -1, cell: (m) => fmtPct(m.uptime24h) },
    {
      id: "response",
      header: heartbeats ? "Run time" : "Response",
      numeric: true,
      sortValue: (m) => m.lastResponseMs ?? -1,
      cell: (m) => (
        <span className="inline-flex items-center gap-2">
          {(m.spark?.length ?? 0) > 1 && (
            <Sparkline data={m.spark!} width={64} height={20} label={`${m.name} response times: latest ${fmtMs(m.lastResponseMs)}`} />
          )}
          {fmtMs(m.lastResponseMs)}
        </span>
      ),
    },
    {
      id: "last",
      header: heartbeats ? "Last ping" : "Last check",
      firstSort: "desc",
      sortValue: (m) => m.lastCheckAt ?? "",
      cell: (m) => {
        const t = heartbeats ? m.lastPingAt : m.lastCheckAt;
        return t ? <RelativeTime date={t} /> : null;
      },
    },
    { id: "interval", header: "Every", cell: (m) => (m.config.cron ? <span className="font-mono text-sm">{m.config.cron}</span> : fmtInterval(m.interval)), defaultHidden: true, hideable: true },
  ];

  const counts = res.data?.counts;
  const total = counts ? Object.entries(counts).reduce((s, [k, n]) => (k === "maintenance" ? s : s + n), 0) : 0;

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={heartbeats ? <HeartPulse /> : <Radio />}
        title={title}
        actions={
          <div className="flex flex-wrap gap-2">
            <CopyForAI getText={() => monitorsMarkdown(title, res.data?.monitors ?? [], { status, type, q, project: u.project?.slug })} />
            {canManage && (
              <Link to={u.href("/monitors/new", heartbeats ? { type: "heartbeat" } : undefined)} className={linkButton.primary}>
                <Plus aria-hidden size={16} /> {heartbeats ? "New heartbeat" : "New monitor"}
              </Link>
            )}
          </div>
        }
      />
      {counts && total > 0 && (
        <nav aria-label="Status counts" className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          <Link to={u.href(listPath, { type: !heartbeats && type, q })} className={status ? "text-ink-2 underline" : "font-semibold"}>
            {total} total
          </Link>
          {STATUSES.filter((s) => counts[s] > 0).map((s) => (
            <Link key={s} to={u.href(listPath, { status: s, type: !heartbeats && type, q })} className={status === s ? "font-semibold" : "text-ink-2 underline"}>
              {counts[s]} {STATUS_LABEL[s]}
            </Link>
          ))}
        </nav>
      )}
      <FilterBar query={q} onQueryChange={(v) => set("q", v)} placeholder="Search name, URL or host">
        <Select
          aria-label="Status"
          className="w-full sm:w-44"
          value={status || ALL}
          onValueChange={(v) => set("status", v === ALL ? "" : (v ?? ""))}
          items={[{ value: ALL, label: "Any status" }, ...STATUSES.map((s) => ({ value: s, label: STATUS_LABEL[s].replace(/^./, (c) => c.toUpperCase()) }))]}
        />
        {!heartbeats && (
          <Select
            aria-label="Type"
            className="w-full sm:w-44"
            value={type || ALL}
            onValueChange={(v) => set("type", v === ALL ? "" : (v ?? ""))}
            items={[{ value: ALL, label: "All types" }, ...(["http", "tcp", "dns", "tls"] as const).map((t) => ({ value: t, label: TYPE_LABEL[t] }))]}
          />
        )}
      </FilterBar>
      <DataTable
        label={title}
        rows={res.data?.monitors ?? []}
        columns={columns}
        getRowId={(m) => m.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={100}
        rowHref={(m) => u.href(`/monitors/${m.id}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={
          status || q || type !== (heartbeats ? "heartbeat" : "")
            ? { title: "No matching monitors", description: "Try a different filter." }
            : heartbeats
              ? { title: "No heartbeats yet", description: "A heartbeat expects your cron job or worker to ping a URL; a missed ping raises an incident." }
              : { title: "No monitors yet", description: "Check a website, API, TCP port, DNS record or TLS certificate on a schedule." }
        }
      />
    </div>
  );
}

export const HeartbeatsPage = () => <MonitorsPage kind="heartbeats" />;
