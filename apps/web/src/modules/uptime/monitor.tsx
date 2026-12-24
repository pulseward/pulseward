// SPDX-License-Identifier: AGPL-3.0-only

import { memo, useMemo, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import {
  Copy,
  Ellipsis,
  ExternalLink,
  Pause,
  Pencil,
  Play,
  Radio,
  RefreshCw,
  Trash2,
} from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import {
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  chartVar,
} from "@a31labs/rax/chart";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { IconButton } from "@a31labs/rax/icon-button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Menu } from "@a31labs/rax/menu";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { Switch } from "@a31labs/rax/switch";
import {
  Area,
  ComposedChart,
  CartesianGrid,
  Line,
  XAxis,
  YAxis,
} from "recharts";
import { api, ApiError } from "@/kernel/api";
import { DetailFallback, useAction } from "@/kernel/data";
import { useChannels } from "@/kernel/channels";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { changesMarkdown, monitorMarkdown } from "./ai";
import {
  CertBadge,
  fmtInterval,
  fmtMs,
  fmtPct,
  HeartbeatBar,
  LoadError,
  shownStatus,
  StatusBadge,
  TagPill,
  textLink,
  TYPE_LABEL,
  UptimeBars,
  useApi,
  useParam,
  usePoll,
  useUptime,
  validId,
} from "./lib";
import { incidentColumns } from "./incidents";
import type {
  Beat,
  Chart,
  CheckResult,
  ContentChange,
  Incident,
  Monitor,
  Ping,
  Stats,
} from "./types";

const STATUS_WORD: Record<string, string> = {
  up: "Up",
  down: "Down",
  degraded: "Degraded",
  pending: "Pending",
  paused: "Paused",
};
const STATUS_TEXT: Record<string, string> = {
  up: "text-ok-ink",
  down: "text-danger-ink",
  degraded: "text-warn-ink",
};
const STATUS_DOT: Record<string, string> = {
  up: "bg-ok",
  down: "bg-danger",
  degraded: "bg-warn",
};

export function MonitorPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const id = validId(useParams().id);
  const res = useApi<{ monitor: Monitor; stats: Stats }>(
    id && u.api(`/monitors/${id}`),
  );
  const incidents = useApi<{ incidents: Incident[] }>(
    id && u.api("/incidents", { monitor: id }),
  );
  // Also the check log's first page ("All"), so the page asks once.
  const recent = useApi<{ results: CheckResult[]; nextCursor: string | null }>(
    id && u.api(`/monitors/${id}/results`),
  );
  // The chart loads with the monitor, not after it (ResponseChart only renders once the monitor is there).
  const [params] = useSearchParams();
  const range = params.get("range") ?? "24h";
  const chart = useApi<Chart>(
    id && u.api(`/monitors/${id}/chart`, { range, max: 600 }),
  );
  const cur = res.data?.monitor;
  // A new check (seen by the polling) redraws the chart, so chart and status never disagree.
  const [shownCheck, setShownCheck] = useState(cur?.lastCheckAt);
  if (cur && cur.lastCheckAt !== shownCheck) {
    if (shownCheck !== undefined) chart.reload();
    setShownCheck(cur.lastCheckAt);
  }
  // A new or just edited monitor is checked at once: show that check as soon as it lands.
  const checkDue =
    !!cur &&
    !cur.paused &&
    !["heartbeat", "group"].includes(cur.type) &&
    (!cur.lastCheckAt ||
      Date.parse(cur.lastCheckAt) < Date.parse(cur.updatedAt));
  usePoll(
    () => {
      res.reload();
      recent.reload();
      incidents.reload();
    },
    checkDue ? 2000 : undefined,
  );
  const action = useAction();
  const [confirmDelete, setConfirmDelete] = useState(false);

  if (!res.data)
    return (
      <DetailFallback
        res={
          id
            ? res
            : {
                error: new ApiError(404, "not_found", "Not found"),
                reload: res.reload,
              }
        }
        header={<PageHeader icon={<Radio />} title="Monitor" />}
        what="monitor"
        description="It may have been deleted, or it belongs to a project you cannot see."
        back={{ label: "Back to monitors", href: u.href("") }}
      />
    );
  const m = res.data?.monitor;
  const stats = res.data?.stats;
  const canManage = !!m && u.canIn(m.project, "uptime.monitors.manage");
  const checks = m && m.type !== "heartbeat" && m.type !== "group";

  const act = (verb: "pause" | "resume" | "check") =>
    action.run(async () => {
      await api(`${u.apiBase}/monitors/${id}/${verb}`, { method: "POST" });
      if (verb === "check") await new Promise((r) => setTimeout(r, 2500)); // the scheduler picks it up within a second
      res.reload();
      recent.reload();
    }, verb);

  const aiText = async () => {
    const [r, p] = await Promise.all([
      api<{ results: CheckResult[] }>(u.api(`/monitors/${id}/results`)),
      m!.type === "heartbeat" ? api<{ pings: Ping[] }>(u.api(`/monitors/${id}/pings`)) : null,
    ]);
    return monitorMarkdown(
      m!,
      stats,
      r.results,
      incidents.data?.incidents ?? [],
      p?.pings ?? [],
    );
  };
  const beats: Beat[] = [...(recent.data?.results ?? [])]
    .reverse()
    .map((r) => ({
      t: r.checkedAt,
      s: r.status,
      ms: r.responseMs,
      msg: r.message,
    }));
  const isUrl = m && (m.type === "http" || m.type === "websocket");

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader
        icon={<Radio />}
        title={m?.name ?? "Monitor"}
        breadcrumbs={[
          { label: "Monitors", href: u.href("") },
          { label: m?.name ?? "…" },
        ]}
        actions={
          m && (
            <div className="flex flex-wrap gap-2">
              <AiActions org={u.org.slug} prompt="fix" target={`monitor:${m.id}`} alternate />
              <CopyForAI getText={aiText} />
              {canManage && checks && !m.paused && (
                <Button
                  onClick={() => void act("check")}
                  loading={action.running === "check"}
                >
                  <RefreshCw aria-hidden size={16} /> Check now
                </Button>
              )}
              {canManage && (
                <Button
                  onClick={() => void act(m.paused ? "resume" : "pause")}
                  loading={
                    action.running === "pause" || action.running === "resume"
                  }
                >
                  {m.paused ? (
                    <Play aria-hidden size={16} />
                  ) : (
                    <Pause aria-hidden size={16} />
                  )}{" "}
                  {m.paused ? "Resume" : "Pause"}
                </Button>
              )}
              {canManage && (
                <ButtonLink href={u.href(`/monitors/${m.id}/edit`)}>
                  <Pencil aria-hidden size={16} /> Edit
                </ButtonLink>
              )}
              {canManage && (
                // Clone and Delete in a menu: six header buttons took three rows on phones.
                <Menu
                  align="end"
                  trigger={
                    <IconButton
                      icon={<Ellipsis aria-hidden size={16} />}
                      label="More monitor actions"
                    />
                  }
                  items={[
                    {
                      label: "Clone",
                      icon: <Copy aria-hidden size={16} />,
                      href: u.href("/monitors/new", { clone: m.id }),
                    },
                    {
                      label: "Delete",
                      icon: <Trash2 aria-hidden size={16} />,
                      danger: true,
                      onSelect: () => setConfirmDelete(true),
                    },
                  ]}
                />
              )}
            </div>
          )
        }
      />
      {action.error && <Alert tone="danger">{action.error.message}</Alert>}
      {res.error && (
        <Alert tone="warn" title="Could not refresh the monitor">
          {res.error.message}
        </Alert>
      )}
      {m && (
        <>
          <Panel>
            <div className="flex min-w-0 flex-col gap-3">
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                <span
                  className={`inline-flex items-center gap-2 text-2xl font-semibold ${STATUS_TEXT[shownStatus(m)] ?? "text-ink-2"}`}
                >
                  <span
                    aria-hidden
                    className={`inline-block size-3 rounded-full ${STATUS_DOT[shownStatus(m)] ?? "bg-surface-3"}`}
                  />
                  {STATUS_WORD[shownStatus(m)] ?? shownStatus(m)}
                </span>
                <span className="text-sm text-ink-2">
                  since <RelativeTime date={m.statusSince} />
                  {m.lastCheckAt && (
                    <>
                      {" "}
                      · last check <RelativeTime date={m.lastCheckAt} />
                    </>
                  )}
                </span>
                {m.inMaintenance && <StatusBadge status="maintenance" />}
                {m.upsideDown && <Badge tone="neutral">Upside down</Badge>}
                <CertBadge expires={m.tlsExpiresAt} />
              </div>
              {m.type !== "group" && (
                <HeartbeatBar
                  beats={beats}
                  label={`${m.name}, recent checks`}
                  height={32}
                />
              )}
              {m.lastMessage && shownStatus(m) !== "up" && (
                <Alert
                  tone={m.status === "down" ? "danger" : "warn"}
                  title="Last check"
                >
                  <span className="whitespace-pre-line">{m.lastMessage}</span>
                </Alert>
              )}
              <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm text-ink-2">
                {m.type !== "group" && (
                  <span className="flex min-w-0 items-center gap-1">
                    <Copyable value={m.target} what="target" mono />
                    {isUrl && m.config.url?.startsWith("http") && (
                      <a
                        href={m.config.url}
                        target="_blank"
                        rel="noreferrer noopener"
                        className={textLink}
                        aria-label="Open the target in a new tab"
                      >
                        <ExternalLink aria-hidden size={14} />
                      </a>
                    )}
                  </span>
                )}
                <span>
                  {TYPE_LABEL[m.type]}
                  {m.type !== "group" && (
                    <>
                      {" "}
                      ·{" "}
                      {m.config.cron
                        ? `cron ${m.config.cron} (${m.config.timezone})`
                        : `every ${fmtInterval(m.interval)}`}
                    </>
                  )}
                  {m.retries > 0 &&
                    ` · ${m.retries} ${m.retries === 1 ? "retry" : "retries"}`}
                </span>
                {contentChecks(m).map((c) => (
                  <Badge key={c.label} tone={c.tone}>
                    {c.label}
                  </Badge>
                ))}
                {m.tags.map((t) => (
                  <Link
                    key={t.name}
                    to={u.href("", { tag: t.name })}
                    title={`Monitors tagged ${t.name}`}
                  >
                    <TagPill tag={t} />
                  </Link>
                ))}
              </div>
              {m.description && (
                <p className="m-0 text-sm whitespace-pre-wrap text-ink-2">
                  {m.description}
                </p>
              )}
            </div>
          </Panel>
          {m.type === "group" ? (
            <GroupChildren group={m} />
          ) : (
            <>
              <StatGrid>
                <Stat
                  label="Uptime 24h"
                  value={fmtPct(stats?.uptime["24h"])}
                  hint={
                    <span className="whitespace-nowrap">{`${stats?.checks ?? 0} ${stats?.checks === 1 ? "check" : "checks"}`}</span>
                  }
                />
                <Stat label="Uptime 7d" value={fmtPct(stats?.uptime["7d"])} />
                <Stat label="Uptime 30d" value={fmtPct(stats?.uptime["30d"])} />
                <Stat label="Uptime 1y" value={fmtPct(stats?.uptime["1y"])} />
                <Stat
                  label={
                    m.type === "heartbeat" ? "Run time avg" : "Response avg"
                  }
                  value={fmtMs(stats?.avgMs)}
                  hint="24h"
                />
                <Stat label="p95" value={fmtMs(stats?.p95Ms)} hint="24h" />
              </StatGrid>
              <ResponseChart
                title={m.type === "heartbeat" ? "Run time" : "Response time"}
                range={range}
                data={chart.stale}
                loaded={!!chart.data}
              />
              {m.type === "heartbeat" && <PushPanel m={m} />}
              {m.type === "change" && <ChangesPanel monitor={m} />}
              {m.tlsInfo && <CertPanel m={m} />}
              <Panel
                title="Last 90 days"
                description="Daily uptime (UTC days). Hover or tap a day for its value."
              >
                <UptimeBars
                  days={m.days ?? []}
                  label={`${m.name}, last 90 days`}
                />
              </Panel>
            </>
          )}
          <NotifyPanel m={m} />
          {m.type !== "group" && (
            <BadgePanel m={m} canManage={canManage} onChange={res.reload} />
          )}
          <DataTable
            title="Incidents"
            label="Incidents"
            rows={incidents.data?.incidents ?? []}
            getRowId={(i) => i.id}
            state={incidents.state}
            pageSize={10}
            rowHref={(i) => u.href(`/incidents/${i.shortId}`)}
            onRowNavigate={(h) => navigate(h)}
            columns={incidentColumns}
            empty={{
              title: "No incidents",
              description:
                "Down and degraded periods of this monitor show up here.",
            }}
          />
          {m.type !== "group" && (
            <CheckLog
              id={m.id}
              all={recent.data}
              allError={recent.error}
              reloadAll={recent.reload}
            />
          )}
        </>
      )}
      {m && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={`Delete "${m.name}"?`}
          description={
            m.type === "group"
              ? "The group is deleted; its monitors stay, without a group."
              : "Checks stop, and its incidents, statistics and status page entries are deleted. Alert history stays until it expires."
          }
          confirmLabel="Delete monitor"
          onConfirm={async () => {
            await api(`${u.apiBase}/monitors/${m.id}`, { method: "DELETE" });
            navigate(u.href(""));
          }}
        />
      )}
    </div>
  );
}

function GroupChildren({ group }: { group: Monitor }) {
  const u = useUptime();
  const res = useApi<{ monitors: Monitor[] }>(u.api("/monitors"));
  const kids = (res.data?.monitors ?? []).filter(
    (m) => m.parentId === group.id,
  );
  return (
    <Panel
      title="Monitors in this group"
      description="The group shows the worst status of its monitors that are not paused."
    >
      {res.error ? (
        <LoadError title="Could not load the monitors" error={res.error} retry={res.reload} />
      ) : !res.data ? (
        <Skeleton width="70%" />
      ) : kids.length === 0 ? (
        <p className="m-0 text-ink-2">
          No monitors yet. Choose this group in a monitor's settings.
        </p>
      ) : (
        <ul className="m-0 flex list-none flex-col gap-3 p-0">
          {kids.map((k) => (
            <li key={k.id} className="flex min-w-0 flex-col gap-1">
              <span className="flex flex-wrap items-center gap-2">
                <StatusBadge status={shownStatus(k)} />
                <Link
                  to={u.href(`/monitors/${k.id}`)}
                  className="font-semibold hover:underline"
                >
                  {k.name}
                </Link>
                <span className="text-sm text-ink-2">
                  {fmtPct(k.uptime24h)} 24h
                </span>
              </span>
              <HeartbeatBar
                beats={k.beats ?? []}
                label={`${k.name}, recent checks`}
                height={18}
              />
            </li>
          ))}
        </ul>
      )}
    </Panel>
  );
}

const RANGES = [
  { value: "1h", label: "1h" },
  { value: "3h", label: "3h" },
  { value: "24h", label: "24h" },
  { value: "7d", label: "7d" },
  { value: "30d", label: "30d" },
  { value: "90d", label: "90d" },
  { value: "1y", label: "1y" },
];

const bucketLabel = (s: number) =>
  s === 0
    ? "single checks"
    : s % 86400 === 0
      ? "per day"
      : s % 3600 === 0
        ? `per ${s / 3600 === 1 ? "hour" : `${s / 3600} hours`}`
        : `per ${s / 60 === 1 ? "minute" : `${s / 60} minutes`}`;

/** Response times of a range: single checks while they fit, else min/avg/max per bucket (server-side downsampling). */
/** Memoized with plain props: the page's polling (every 15 s, 2 s while a check is due) skips it until its data changes. */
const ResponseChart = memo(function ResponseChart({
  title,
  range,
  data: chart,
  loaded,
}: {
  title: string;
  range: string;
  data?: Chart;
  loaded: boolean;
}) {
  const { params, set } = useParam();
  const problems = new URLSearchParams(params);
  problems.set("checks", "problems");
  const points = useMemo(() => chart?.points ?? [], [chart]);
  const bucket = chart?.bucketSeconds ?? 0;
  const data = useMemo(
    () =>
      points.map((p) => ({
        ...p,
        band: p.minMs !== null && p.maxMs !== null ? [p.minMs, p.maxMs] : null,
      })),
    [points],
  );
  const timed = points.filter((p) => p.avgMs !== null);
  const avg = timed.length
    ? Math.round(timed.reduce((s, p) => s + (p.avgMs ?? 0), 0) / timed.length)
    : null;
  const failing = points.reduce((s, p) => s + p.down, 0);
  const short = ["1h", "3h", "24h"].includes(range);
  const tick = (t: string) =>
    new Date(t).toLocaleString(
      undefined,
      short
        ? { hour: "numeric", minute: "2-digit" }
        : { month: "short", day: "numeric" },
    );
  const beats = useMemo<Beat[]>(
    () =>
      points.map((p) => ({
        t: p.t,
        s: p.status,
        ms: p.avgMs,
        msg:
          p.message ||
          (bucket ? `${p.up} up, ${p.degraded} degraded, ${p.down} down` : ""),
      })),
    [points, bucket],
  );
  return (
    <Panel
      title={title}
      description={`${loaded ? `${points.length} points, ${bucketLabel(bucket)}` : "Loading"}${bucket ? " (shaded: min to max)" : ""}`}
    >
      <div className="flex min-w-0 flex-col gap-3">
        <div className="max-w-full overflow-x-auto">
          <SegmentedControl
            label="Range"
            value={range}
            onValueChange={(v) => set({ range: v }, true)}
            items={RANGES}
          />
        </div>
        <figure className="m-0 flex min-w-0 flex-col gap-2">
          <ChartContainer
            config={{
              avgMs: { label: bucket ? "Average ms" : "Response ms", color: 1 },
              band: { label: "Min to max ms", color: 1 },
            }}
            height={220}
            label={`${title}, ${range}: average ${fmtMs(avg)}`}
          >
            <ComposedChart
              data={data}
              margin={{ top: 4, right: 4, bottom: 0, left: 0 }}
            >
              <CartesianGrid vertical={false} />
              <XAxis
                dataKey="t"
                tickFormatter={tick}
                tickLine={false}
                axisLine={false}
                minTickGap={32}
                tickMargin={8}
              />
              <YAxis
                allowDecimals={false}
                tickLine={false}
                axisLine={false}
                width="auto"
                tickFormatter={(v: number) =>
                  v >= 1000 ? `${+(v / 1000).toFixed(1)} s` : `${v} ms`
                }
              />
              <ChartTooltip
                content={(p) => (
                  <ChartTooltipContent
                    active={p.active}
                    payload={p.payload}
                    label={
                      p.active
                        ? new Date(String(p.label)).toLocaleString()
                        : undefined
                    }
                    formatter={(v) =>
                      Array.isArray(v) ? `${v[0]}–${v[1]} ms` : fmtMs(Number(v))
                    }
                  />
                )}
              />
              {bucket > 0 && (
                <Area
                  dataKey="band"
                  stroke="none"
                  fill={chartVar("band")}
                  fillOpacity={0.15}
                  isAnimationActive={false}
                />
              )}
              <Line
                dataKey="avgMs"
                stroke={chartVar("avgMs")}
                strokeWidth={2}
                dot={!bucket && points.length < 120 ? { r: 2 } : false}
                isAnimationActive={false}
                connectNulls={false}
              />
            </ComposedChart>
          </ChartContainer>
          <HeartbeatBar
            beats={beats}
            slots={Math.max(beats.length, 1)}
            label={`${title} status, ${bucketLabel(bucket)}`}
            height={10}
          />
          <figcaption className="text-sm text-ink-2">
            Average {fmtMs(avg)} ·{" "}
            {failing > 0 ? (
              <Link
                to={{ search: problems.toString() }}
                className={textLink}
                onClick={() =>
                  document.getElementById("check-log")?.scrollIntoView()
                }
              >
                {failing} failed checks in this range
              </Link>
            ) : (
              "no failed checks in this range"
            )}{" "}
            · status strip {bucketLabel(bucket)}
            {bucket ? " (worst status per bucket)" : ""}
          </figcaption>
        </figure>
      </div>
    </Panel>
  );
});

function WithBadge({ text, badge }: { text: string; badge: string }) {
  return (
    <span className="flex flex-wrap items-center gap-2">
      {text}
      {badge && <Badge tone="warn">{badge}</Badge>}
    </span>
  );
}

function CertPanel({ m }: { m: Monitor }) {
  const c = m.tlsInfo!;
  const findings = m.tlsFindings ?? [];
  const has = (code: string) => findings.some((f) => f.code === code);
  return (
    <Panel
      title="Certificate"
      description="As seen by the last check that used TLS."
    >
      <div className="flex min-w-0 flex-col gap-3">
        {!c.valid ? (
          <Alert tone="danger">Invalid: {c.error}</Alert>
        ) : (
          !findings.some((f) => f.level === "problem") && <Alert tone="ok">Valid: chain, host name and dates check out.</Alert>
        )}
        <KeyValueList
          items={[
            { key: "Subject", value: c.subject || "–" },
            { key: "Issuer", value: c.issuer || "–" },
            {
              key: "Names",
              value: (
                <span className="break-all">
                  {c.dnsNames.join(", ") || "–"}
                </span>
              ),
            },
            {
              key: "Valid from",
              value: new Date(c.notBefore).toLocaleString(),
            },
            { key: "Expires", value: <RelativeTime date={c.notAfter} /> },
            {
              key: "SHA-256",
              value: (
                <Copyable
                  value={c.fingerprint}
                  what="fingerprint"
                  display={`${c.fingerprint.slice(0, 16)}…`}
                  mono
                />
              ),
            },
            ...(c.keyAlgorithm
              ? [{ key: "Public key", value: <WithBadge text={c.keyAlgorithm} badge={has("weak_key") ? "Deprecated after 2030" : ""} /> }]
              : []),
            ...(c.version ? [{ key: "Protocol", value: <WithBadge text={c.version} badge={has("legacy_version") ? "Not TLS 1.3" : ""} /> }] : []),
            ...(c.keyExchange
              ? [
                  {
                    key: "Key exchange",
                    value: (
                      <span className="flex flex-wrap items-center gap-2">
                        {c.keyExchange}
                        <Badge tone={c.postQuantum ? "ok" : "warn"}>
                          {c.postQuantum ? "Post-quantum" : "Not post-quantum"}
                        </Badge>
                      </span>
                    ),
                  },
                ]
              : []),
          ]}
        />
        {/* invalid has its own Alert above; problems first, as the server orders them. */}
        {findings
          .filter((f) => f.code !== "invalid")
          .map((f) => (
            <Alert key={f.code} tone={f.level === "problem" ? "danger" : "warn"}>
              {f.message}
            </Alert>
          ))}
      </div>
    </Panel>
  );
}

function NotifyPanel({ m }: { m: Monitor }) {
  const u = useUptime();
  const channels = useChannels();
  const eff = m.effectiveChannels;
  if (!eff) return null;
  const name = channels.name;
  const mode = {
    default: "Uses the default channels",
    add: "Default channels plus its own",
    only: "Only its own channels",
    none: "Muted: sends no alerts",
  }[m.notifyMode];
  const source = {
    project: "Default channels come from the project's alert rule.",
    org: "Default channels come from the organization's defaults.",
    none: "No default channels are set yet.",
  }[eff.source];
  return (
    <Panel title="Notifications" description={`${mode}. ${source}`}>
      <div className="flex flex-col gap-2 text-sm">
        {eff.channels.length === 0 ? (
          <p className="m-0 text-ink-2">
            No channel gets alerts of this monitor.
          </p>
        ) : (
          <ul className="m-0 flex flex-wrap gap-2 p-0">
            {eff.channels.map((id) => (
              <li key={id} className="list-none">
                <Badge tone="neutral">
                  {name(id)}
                  {eff.defaults.includes(id) ? " · default" : " · own"}
                </Badge>
              </li>
            ))}
          </ul>
        )}
        <span>
          <Link to={u.href("/alerts")} className={textLink}>
            Default channels
          </Link>{" "}
          ·{" "}
          <Link
            to={`/${u.org.slug}/settings/notifications`}
            className={textLink}
          >
            Organization settings &gt; Notifications
          </Link>
        </span>
      </div>
    </Panel>
  );
}

function BadgePanel({
  m,
  canManage,
  onChange,
}: {
  m: Monitor;
  canManage: boolean;
  onChange: () => void;
}) {
  const u = useUptime();
  const action = useAction();
  const base = `${window.location.origin}/api/v1/uptime/badge/${m.badgeToken}`;
  const toggle = (enabled: boolean) =>
    action.run(async () => {
      await api(`${u.apiBase}/monitors/${m.id}/badge`, {
        method: "POST",
        body: { enabled },
      });
      onChange();
    });
  if (!m.badgeToken && !canManage) return null;
  return (
    <Panel
      title="Badges"
      description="Public SVG badges for READMEs and wikis. They show this monitor's name and one figure, nothing else."
    >
      <div className="flex flex-col gap-4">
        {canManage && (
          <Switch
            label="Public badges"
            checked={!!m.badgeToken}
            disabled={action.busy}
            onCheckedChange={(v) => void toggle(v)}
          />
        )}
        {action.message && <Alert tone="danger">{action.message}</Alert>}
        {m.badgeToken && (
          <div className="grid gap-4 sm:grid-cols-2">
            {[
              ["Status", "status.svg"],
              ["Uptime 30 days", "uptime.svg?duration=30d"],
              ["Response time", "response.svg"],
              ["Certificate", "cert-exp.svg"],
            ].map(([label, path]) => (
              <div key={path} className="flex min-w-0 flex-col gap-2">
                <img
                  src={`${base}/${path}`}
                  alt={`${label} badge`}
                  className="h-5 self-start"
                />
                <CopyField
                  showLabel
                  label={`${label} (Markdown)`}
                  value={`![${label}](${base}/${path})`}
                />
              </div>
            ))}
          </div>
        )}
      </div>
    </Panel>
  );
}

function PushPanel({ m }: { m: Monitor }) {
  const u = useUptime();
  const origin = window.location.origin;
  const url = `${origin}${m.pushPath}`;
  const pings = useApi<{ pings: Ping[] }>(u.api(`/monitors/${m.id}/pings`));
  usePoll(pings.reload);
  const columns: Column<Ping>[] = [
    {
      id: "t",
      header: "Received",
      cell: (p) => <RelativeTime date={p.receivedAt} />,
      sortValue: (p) => p.receivedAt,
      firstSort: "desc",
    },
    {
      id: "kind",
      header: "Event",
      sortValue: (p) =>
        p.kind === "fail" && p.exitCode !== null
          ? `exit ${p.exitCode}`
          : p.kind,
      hideable: true,
      cell: (p) => (
        <Badge
          tone={
            p.kind === "fail"
              ? "danger"
              : p.kind === "success"
                ? "ok"
                : p.kind === "start"
                  ? "info"
                  : "neutral"
          }
        >
          {p.kind === "fail" && p.exitCode !== null
            ? `exit ${p.exitCode}`
            : p.kind}
        </Badge>
      ),
    },
    {
      id: "dur",
      header: "Run time",
      numeric: true,
      cell: (p) => fmtMs(p.durationMs),
      sortValue: (p) => p.durationMs,
      firstSort: "desc",
      hideable: true,
    },
    {
      id: "msg",
      header: "Message / body",
      sortValue: (p) => p.message || p.body,
      hideable: true,
      cell: (p) =>
        (p.message || p.body) && (
          <details className="max-w-xl">
            <summary className="cursor-pointer break-words">
              {p.message || p.body.slice(0, 80)}
            </summary>
            {p.body && (
              <CodeBlock
                className="mt-1 max-h-48 overflow-auto"
                title="Request body"
                code={p.body}
                wrap
              />
            )}
          </details>
        ),
    },
  ];
  return (
    <>
      {m.pushPath && <Panel
        title="Push URL"
        description="Call it when the job succeeds. Healthchecks.io style actions and Uptime Kuma's ?status=up|down&msg=&ping= both work; a POST body is kept (first 10 KB)."
      >
        <div className="flex min-w-0 flex-col gap-4">
          <CopyField showLabel label="Push URL" value={url} />
          {m.kumaPushPath && (
            <CopyField
              showLabel
              label="Uptime Kuma push URL (imported, your existing jobs keep working)"
              value={`${origin}${m.kumaPushPath}?status=up&msg=OK&ping=`}
            />
          )}
          <CodeBlock
            title="Shell"
            language="sh"
            code={`# at the end of the job\ncurl -fsS -m 10 --retry 3 ${url}\n\n# run time, exit status and output (Healthchecks.io style)\ncurl -fsS -m 10 ${url}/start\n./job.sh > /tmp/job.log 2>&1\ncurl -fsS -m 10 --data-binary @/tmp/job.log ${url}/$?\n\n# a log line without changing the status\ncurl -fsS -m 10 --data-raw "step 1 done" ${url}/log`}
          />
          <CopyField
            showLabel
            label="With an uptime ingest key instead of the token (Authorization: Bearer <key>)"
            value={`${origin}/ingest/uptime/v1/heartbeat/${m.id}`}
          />
        </div>
      </Panel>}
      <DataTable
        title="Ping log"
        description="Every received start, success, failure and log ping (kept for the retention period, at most 1000)."
        label="Ping log"
        rows={pings.data?.pings ?? []}
        columns={columns}
        getRowId={(p) => p.receivedAt + p.kind}
        state={pings.state}
        pageSize={20}
        empty={{
          title: "No pings yet",
          description:
            "Pings show up here as soon as the job calls the push URL.",
        }}
      />
    </>
  );
}

/** What a content change monitor saw change, newest first, the newest diff open. */
function ChangesPanel({ monitor }: { monitor: Monitor }) {
  const u = useUptime();
  const res = useApi<{ changes: ContentChange[] }>(
    u.api(`/monitors/${monitor.id}/changes`),
  );
  usePoll(res.reload);
  const changes = res.data?.changes ?? [];
  const lines = (n: number) => `${n} ${n === 1 ? "line" : "lines"}`;
  return (
    <Panel
      title="Changes"
      description="Each time the compared content changed, with the changed lines (- before, + after). The last 100 are kept."
      actions={changes.length > 0 && <CopyForAI size="sm" getText={() => changesMarkdown(monitor, changes)} />}
    >
      {res.error ? (
        <Alert tone="danger">{res.error.message}</Alert>
      ) : changes.length === 0 ? (
        <p className="m-0 text-ink-2">
          {res.data
            ? "No changes yet. The first check stored the current content; changes show up here."
            : "Loading…"}
        </p>
      ) : (
        <Accordion
          defaultValue={[changes[0]!.id]}
          multiple
          items={changes.map((c) => ({
            value: c.id,
            title: `${new Date(c.detectedAt).toLocaleString()}: ${c.diff ? `${lines(c.added)} added, ${lines(c.removed)} removed` : `binary content, ${c.sizeBytes.toLocaleString()} bytes`}`,
            content: c.diff ? (
              <CodeBlock code={c.diff} language="diff" />
            ) : (
              <p className="m-0 text-ink-2">
                The content is not text, so there is no line diff.
              </p>
            ),
          }))}
        />
      )}
    </Panel>
  );
}

const checkColumns: Column<CheckResult>[] = [
  {
    id: "time",
    header: "Time",
    cell: (r) => <RelativeTime date={r.checkedAt} />,
    sortValue: (r) => r.checkedAt,
    firstSort: "desc",
  },
  {
    id: "status",
    header: "Result",
    cell: (r) => <StatusBadge status={r.status} />,
    sortValue: (r) => r.status,
    hideable: true,
  },
  {
    id: "ms",
    header: "Response",
    numeric: true,
    cell: (r) => fmtMs(r.responseMs),
    sortValue: (r) => r.responseMs,
    firstSort: "desc",
    hideable: true,
  },
  {
    id: "message",
    header: "Message",
    sortValue: (r) => r.message,
    hideable: true,
    cell: (r) =>
      r.message && (
        <span className="block max-w-xl min-w-48 py-1 break-words whitespace-normal">
          {r.message}
        </span>
      ),
  },
];

type ResultsPage = { results: CheckResult[]; nextCursor: string | null };

/** "All" shows the page's own results request (`all`, polled with the page); "Problems" loads its own. Memoized: polls without new data skip it. */
const CheckLog = memo(function CheckLog({
  id,
  all,
  allError,
  reloadAll,
}: {
  id: string;
  all?: ResultsPage;
  allError?: Error;
  reloadAll: () => void;
}) {
  const u = useUptime();
  const { params, set } = useParam();
  const filter = params.get("checks") ?? "all";
  const path = u.api(`/monitors/${id}/results`, {
    status: filter === "all" ? null : "problems",
  });
  const problems = useApi<ResultsPage>(filter === "all" ? null : path);
  const res =
    filter === "all"
      ? {
          data: all,
          error: allError,
          reload: reloadAll,
          state: (allError ? "error" : all ? "ready" : "loading") as
            "ready" | "loading" | "error",
        }
      : problems;
  // Older pages keep the first page they continued (`base`): "All" is polled, and a newer first page would leave a gap before them.
  const [more, setMore] = useState<{
    for: string;
    base: CheckResult[];
    rows: CheckResult[];
    next: string | null;
  } | null>(null);
  const extra = more?.for === path ? more : null;
  const rows = useMemo(
    () => (extra ? [...extra.base, ...extra.rows] : (res.data?.results ?? [])),
    [res.data, extra],
  );
  const next = extra ? extra.next : (res.data?.nextCursor ?? null);
  const older = useAction();
  return (
    <div id="check-log" className="flex flex-col gap-2">
      <DataTable
        title="Check log"
        description={`Every check, newest first (raw results are kept for the retention period). ${filter === "all" ? "" : "Only failed and degraded checks."}`}
        actions={
          <SegmentedControl
            label="Checks"
            value={filter}
            onValueChange={(v) => set({ checks: v === "all" ? null : v })}
            items={[
              { value: "all", label: "All" },
              { value: "problems", label: "Problems" },
            ]}
          />
        }
        label="Check log"
        rows={rows}
        columns={checkColumns}
        getRowId={(r) => r.checkedAt}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={1000}
        empty={{
          title: filter === "all" ? "No checks yet" : "No failed checks",
          description: "Results appear after the first check.",
        }}
      />
      {older.error && <Alert tone="danger">{older.error.message}</Alert>}
      {next && (
        <div className="flex flex-wrap items-center gap-3">
          <Button
            loading={older.busy}
            onClick={() =>
              void older.run(async () => {
                const page = await api<ResultsPage>(
                  `${path}${path.includes("?") ? "&" : "?"}before=${encodeURIComponent(next)}`,
                );
                setMore({
                  for: path,
                  base: extra?.base ?? res.data?.results ?? [],
                  rows: [...(extra?.rows ?? []), ...page.results],
                  next: page.nextCursor,
                });
              })
            }
          >
            Load older checks
          </Button>
          <span className="text-sm text-ink-2">
            Column sorting applies to the loaded rows.
          </span>
        </div>
      )}
    </div>
  );
});

/**
 * The HTTP monitor's body checks (keyword, JSON query) with the last check's outcome:
 * passed when the check was up or degraded (the body checks run before the response time check),
 * failed when the down message names that check (see checks.go), else not checked (the request failed).
 */
export function contentChecks(m: Monitor): { label: string; tone: "ok" | "danger" | "neutral" }[] {
  if (m.type !== "http") return [];
  const c = m.config;
  const known = !m.paused && !m.upsideDown && m.status !== "pending";
  const passed = known && (m.status === "up" || m.status === "degraded");
  const failed = (prefix: string) => known && m.status === "down" && m.lastMessage.startsWith(prefix);
  const out: { label: string; tone: "ok" | "danger" | "neutral" }[] = [];
  if (c.keyword) {
    const k = `Keyword "${c.keyword}"${c.keywordIgnoreCase ? " (any case)" : ""}`;
    const bad = failed("Keyword ");
    out.push(
      passed || bad
        ? { label: `${k} ${passed !== !!c.keywordAbsent ? "found" : "not found"}`, tone: passed ? "ok" : "danger" }
        : { label: `${k} ${c.keywordAbsent ? "must be absent" : "expected"}`, tone: "neutral" },
    );
  }
  if (c.jsonPath) {
    const q = `JSON ${c.jsonPath}${c.jsonExpected ? ` ${c.jsonOp || "=="} "${c.jsonExpected}"` : ""}`;
    out.push(passed ? { label: `${q} ok`, tone: "ok" } : failed("JSON ") ? { label: `${q} failed`, tone: "danger" } : { label: q, tone: "neutral" });
  }
  return out;
}
