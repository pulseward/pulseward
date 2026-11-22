import { Link, useNavigate } from "react-router";
import { Ban, Globe, KeyRound, LayoutDashboard, List, Network, ShieldAlert, TriangleAlert, UserX } from "lucide-react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { ChartContainer, ChartTooltip, ChartTooltipContent, chartVar } from "@a31labs/rax/chart";
import { DataTable } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { useMode } from "@a31labs/rax/theme-toggle";
import { AccountLink, FilterLink, fmt, IpLink, LoadError, RangePicker, timeFmt, useApi, useSecurity } from "./lib";
import { findingColumns } from "./findings";
import { overviewMarkdown } from "./ai";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { GeoAttribution } from "@/kernel/geo";
import type { AccountRow, IpRow, Overview } from "./types";

export function OverviewPage() {
  const s = useSecurity();
  const navigate = useNavigate();
  const res = useApi<Overview>(s.api("/overview", { from: s.range.from, to: s.range.to }));
  const d = res.stale;
  const range = { range: s.range.value === "24h" ? null : s.range.value };
  const stat = (n: number | undefined, to: string) => (n === undefined ? "–" : <FilterLink to={to}>{fmt(n)}</FilterLink>);
  const empty = res.data && res.data.totals.events === 0 && res.data.totals.openFindings === 0;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<LayoutDashboard />}
        title="Overview"
        actions={
          <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto">
            <RangePicker s={s} />
            {d && <CopyForAI getText={() => overviewMarkdown(d, { scope: s.scopeName, from: s.range.from, to: s.range.to })} />}
          </div>
        }
      />
      {res.error && <LoadError title="Could not load the overview" error={res.error} retry={res.reload} />}
      {empty ? (
        <Panel>
          <EmptyState
            title="No security events in this range"
            description="Add the Pulseward security SDK to your app, or widen the time range."
            action={
              <Link to={s.href("/connect")} className="rax-btn rax-btn--primary">
                Connect your app
              </Link>
            }
          />
        </Panel>
      ) : (
        <>
          <StatGrid separate>
            <Stat label="Events" value={stat(d?.totals.events, s.href("/events", range))} icon={<List />} />
            <Stat label="Failed sign-ins" value={stat(d?.totals.failedAuth, s.href("/events", { ...range, outcome: "failed" }))} icon={<UserX />} iconTone="danger" />
            <Stat label="Blocked" value={stat(d?.totals.blocked, s.href("/events", { ...range, outcome: "blocked" }))} icon={<Ban />} iconTone="warn" />
            <Stat label="Open findings" value={stat(d?.totals.openFindings, s.href("/findings", { status: "active" }))} icon={<ShieldAlert />} iconTone="danger" />
          </StatGrid>
          <Panel icon={<List />} title="Event volume" description="All events, failed sign-ins and blocked or denied requests.">
            <VolumeChart data={d} />
          </Panel>
          <DataTable
            label="Open findings"
            icon={<TriangleAlert />}
            iconTone="danger"
            title="Open findings"
            description={
              d && Object.keys(d.openBySeverity).length > 0
                ? (["critical", "high", "medium", "low", "info"] as const)
                    .filter((k) => d.openBySeverity[k])
                    .map((k) => `${d.openBySeverity[k]} ${k}`)
                    .join(" · ")
                : undefined
            }
            actions={
              <Link to={s.href("/findings", { status: "active" })} className="rax-btn rax-btn--ghost rax-btn--sm">
                All open findings
              </Link>
            }
            rows={d?.recentFindings ?? []}
            columns={findingColumns(s)}
            getRowId={(f) => f.id}
            state={res.state}
            pageSize={1000}
            rowHref={(f) => s.href(`/findings/${f.id}`)}
            onRowNavigate={(h) => navigate(h)}
            empty={{ title: "No open findings", description: "Detections across your apps appear here." }}
          />
          <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
            <DataTable<AccountRow>
              label="Top attacked accounts"
              icon={<KeyRound />}
              title="Top attacked accounts"
              description="By failed sign-ins in the range."
              rows={d?.topAccounts ?? []}
              columns={[
                { id: "account", header: "Account", cell: (a) => <AccountLink s={s} account={a.account} /> },
                { id: "failed", header: "Failed", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { ...range, account: a.account, outcome: "failed" })}>{fmt(a.failed)}</FilterLink> },
                { id: "total", header: "Events", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { ...range, account: a.account })}>{fmt(a.total)}</FilterLink> },
              ]}
              getRowId={(a) => a.account}
              state={res.state}
              pageSize={1000}
              empty={{ title: "No failed sign-ins", description: "Nobody failed to sign in in this range." }}
            />
            <DataTable<IpRow>
              label="Top IPs"
              icon={<Network />}
              title="Top IPs"
              description="By failed, denied and blocked events."
              rows={d?.topIps ?? []}
              columns={[
                { id: "ip", header: "IP", cell: (r) => <IpLink s={s} ip={r.ip} hash={r.ipHash} /> },
                { id: "country", header: "Country", cell: (r) => r.country || "–" },
                { id: "bad", header: "Suspicious", numeric: true, cell: (r) => fmt(r.failed) },
                { id: "total", header: "Events", numeric: true, cell: (r) => <FilterLink to={s.href("/events", { ...range, ip: r.ip || r.ipHash })}>{fmt(r.total)}</FilterLink> },
              ]}
              getRowId={(r) => r.ipHash}
              state={res.state}
              pageSize={1000}
              empty={{ title: "No IPs yet", description: "Events with an IP appear here." }}
            />
          </div>
          <DataTable
            label="Countries"
            icon={<Globe />}
            title="Countries"
            description={d?.countries.length ? "Events by the country of their IP." : "Needs PULSEWARD_GEOIP_DB on the server."}
            rows={d?.countries ?? []}
            columns={[
              { id: "country", header: "Country", cell: (c) => c.country },
              { id: "total", header: "Events", numeric: true, cell: (c) => fmt(c.total) },
              { id: "failed", header: "Failed sign-ins", numeric: true, cell: (c) => fmt(c.failed) },
            ]}
            getRowId={(c) => c.country}
            state={res.state}
            pageSize={1000}
            empty={{ title: "No locations", description: "Events from public IPs get a country when a GeoIP database is configured." }}
          />
          {!!d?.countries.length && <GeoAttribution className="-mt-4 mb-0 text-sm text-ink-2" />}
        </>
      )}
    </div>
  );
}

function VolumeChart({ data }: { data: Overview | undefined }) {
  const { resolved } = useMode();
  if (!data) return <Skeleton width="100%" className="h-[180px]" />;
  const tick = new Intl.DateTimeFormat(undefined, data.interval >= 86400 ? { month: "short", day: "numeric" } : { hour: "numeric", minute: "2-digit" });
  const rows = data.volume.map((b) => ({ t: b.t, other: b.total - b.failed - b.blocked > 0 ? b.total - b.failed - b.blocked : 0, failed: b.failed, blocked: b.blocked }));
  return (
    <ChartContainer
      config={{ other: { label: "Other events", color: resolved === "light" ? 1 : "accent" }, failed: { label: "Failed sign-ins", color: "danger" }, blocked: { label: "Blocked or denied", color: "warn" } }}
      height={180}
      label={`Event volume: ${fmt(data.totals.events)} events, ${fmt(data.totals.failedAuth)} failed sign-ins`}
    >
      <BarChart data={rows} margin={{ top: 4, right: 4, bottom: 0, left: 0 }}>
        <CartesianGrid vertical={false} />
        <XAxis dataKey="t" tickFormatter={(t: string) => tick.format(new Date(t))} tickLine={false} axisLine={false} minTickGap={24} />
        <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={48} />
        <ChartTooltip cursor content={<ChartTooltipContent />} labelFormatter={(t) => timeFmt.format(new Date(String(t)))} />
        <Bar dataKey="other" stackId="v" fill={chartVar("other")} maxBarSize={28} />
        <Bar dataKey="blocked" stackId="v" fill={chartVar("blocked")} maxBarSize={28} />
        <Bar dataKey="failed" stackId="v" fill={chartVar("failed")} radius={[3, 3, 0, 0]} maxBarSize={28} />
      </BarChart>
    </ChartContainer>
  );
}
