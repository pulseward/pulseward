// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { ButtonLink } from "@a31labs/rax/button";
import { Alert } from "@a31labs/rax/alert";
import { Ban, Globe, KeyRound, LayoutDashboard, List, Network, ShieldAlert, ShieldBan, TriangleAlert, UserX } from "lucide-react";
import { DataTable } from "@a31labs/rax/data-table";
import { SetupOverlay } from "@/kernel/setup-guide";
import { TimeBars } from "@/kernel/time-bars";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { AccountLink, countryName, FAILED_AUTH_TYPES, FilterLink, fmt, IpLink, LoadError, ModeNote, RangePicker, SdkNotice, type Sec, useApi, useSecurity } from "./lib";
import { findingColumns } from "./findings";
import { overviewMarkdown } from "./ai";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { GeoAttribution } from "@/kernel/geo";
import type { AccountRow, IpRow, Overview } from "./types";

export function OverviewPage() {
  const s = useSecurity();
  const navigate = useNavigate();
  const res = useApi<Overview>(s.api("/overview", { from: s.range.from, to: s.range.to }));
  const d = res.stale;
  const range = { range: s.range.param };
  const failed = { ...range, type: FAILED_AUTH_TYPES, outcome: "failed" }; // exactly the counted failed sign-ins
  const stat = (n: number | undefined, to: string) => (n === undefined ? { value: "–" } : { value: fmt(n), href: to });
  const empty = res.data && !res.data.setUp;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<LayoutDashboard />}
        title="Overview"
        description={d && d.projects > 0 && <ModeNote s={s} enforce={d.enforce.length} of={d.projects} />}
        actions={
          <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto">
            <RangePicker s={s} />
            <AiActions org={s.org.slug} prompt="analyze" />
            {d && <CopyForAI getText={() => overviewMarkdown(d, { scope: s.scopeName, from: s.range.from, to: s.range.to })} />}
          </div>
        }
      />
      {res.error && <LoadError title="Could not load the overview" error={res.error} retry={res.reload} />}
      <SetupOverlay
        active={!!empty}
        className="flex flex-col gap-6"
        href={s.href("/connect")}
        prompt={async () => (await import("./connect")).integrationPrompt(`${window.location.origin}/ingest/security`)}
        title="No security events yet"
        description="The Pulseward security SDK detects and blocks locally in your app and reports here."
      >
        <StatGrid separate>
          <Stat label="Events" {...stat(d?.totals.events, s.href("/events", range))} icon={<List />} />
          <Stat label="Failed sign-ins" {...stat(d?.totals.failedAuth, s.href("/events", failed))} icon={<UserX />} iconTone="danger" />
          <Stat label="Blocked or denied" {...stat(d && d.totals.blocked + d.totals.denied, s.href("/events", { ...range, outcome: "blocked,denied" }))} icon={<Ban />} iconTone="warn" />
          <Stat label="Active blocks" {...stat(d?.totals.activeBlocks, s.href("/actions", { active: "true", type: "block" }))} icon={<ShieldBan />} iconTone="warn" />
          <Stat label="Open findings" {...stat(d?.totals.openFindings, s.href("/findings", { status: "active" }))} icon={<ShieldAlert />} iconTone="danger" />
        </StatGrid>
        {d && d.enforce.length < d.projects && <WouldBlock s={s} d={d} range={range} />}
        {d?.sdk?.map((p) => <SdkNotice key={p.project} sdk={p} project={s.project ? undefined : p.project} />)}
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
            <ButtonLink href={s.href("/findings", { status: "active" })} variant="ghost" size="sm">
              All open findings
            </ButtonLink>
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
              { id: "account", header: "Account", cell: (a) => <AccountLink s={s} account={a.account} />, sortValue: (a) => a.account },
              { id: "failed", header: "Failed", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { ...failed, account: a.account })}>{fmt(a.failed)}</FilterLink>, sortValue: (a) => a.failed, firstSort: "desc", hideable: true },
              { id: "total", header: "Events", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { ...range, account: a.account })}>{fmt(a.total)}</FilterLink>, sortValue: (a) => a.total, firstSort: "desc", hideable: true },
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
              { id: "ip", header: "IP", cell: (r) => <IpLink s={s} ip={r.ip} hash={r.ipHash} />, sortValue: (r) => r.ip || r.ipHash },
              { id: "country", header: "Country", cell: (r) => (r.country ? countryName(r.country) : "–"), sortValue: (r) => (r.country ? countryName(r.country) : null), hideable: true },
              { id: "bad", header: "Suspicious", numeric: true, cell: (r) => <FilterLink to={s.href("/events", { ...range, ip: r.ip || r.ipHash, outcome: "failed,denied,blocked" })}>{fmt(r.failed)}</FilterLink>, sortValue: (r) => r.failed, firstSort: "desc", hideable: true },
              { id: "total", header: "Events", numeric: true, cell: (r) => <FilterLink to={s.href("/events", { ...range, ip: r.ip || r.ipHash })}>{fmt(r.total)}</FilterLink>, sortValue: (r) => r.total, firstSort: "desc", hideable: true },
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
          description={d?.countries.length ? "Events by the country of their IP." : "Needs IP geolocation (instance admin page)."}
          rows={d?.countries ?? []}
          columns={[
            { id: "country", header: "Country", cell: (c) => countryName(c.country), sortValue: (c) => countryName(c.country) },
            { id: "total", header: "Events", numeric: true, cell: (c) => <FilterLink to={s.href("/events", { ...range, country: c.country })}>{fmt(c.total)}</FilterLink>, sortValue: (c) => c.total, firstSort: "desc", hideable: true },
            { id: "failed", header: "Failed sign-ins", numeric: true, cell: (c) => <FilterLink to={s.href("/events", { ...failed, country: c.country })}>{fmt(c.failed)}</FilterLink>, sortValue: (c) => c.failed, firstSort: "desc", hideable: true },
          ]}
          getRowId={(c) => c.country}
          state={res.state}
          pageSize={1000}
          empty={{ title: "No locations", description: "Events from public IPs get a country when a GeoIP database is configured." }}
        />
        {!!d?.countries.length && <GeoAttribution className="-mt-4 mb-0 text-sm text-ink-2" />}
      </SetupOverlay>
    </div>
  );
}

/**
 * Monitor mode: what enforce would have blocked in the range. Requests the SDKs' local rules would
 * have refused (access.would_block events) and findings whose automatic block was not created.
 */
function WouldBlock({ s, d, range }: { s: Sec; d: Overview; range: { range: string | null } }) {
  const w = d.wouldBlock;
  return (
    <Alert tone="info" title="What enforce mode would have blocked">
      {w.requests + w.findings === 0 ? (
        "Nothing in this range: no SDK rule would have refused a request and no finding would have been blocked automatically."
      ) : (
        <>
          Would have blocked:{" "}
          <FilterLink to={s.href("/events", { ...range, type: "access.would_block" })}>
            {fmt(w.requests)} {w.requests === 1 ? "request" : "requests"}
          </FilterLink>{" "}
          by SDK rules and{" "}
          <FilterLink to={s.href("/findings", { status: "all", wouldBlock: "true", from: s.range.from, to: s.range.to })}>
            {fmt(w.findings)} {w.findings === 1 ? "finding" : "findings"}
          </FilterLink>{" "}
          automatically, {fmt(w.subjects)} {w.subjects === 1 ? "IP or account" : "IPs and accounts"} in the range.
          {d.enforce.length > 0 && " Projects already in enforce mode add only findings their automatic blocks (off) did not block."}
        </>
      )}
    </Alert>
  );
}

function VolumeChart({ data }: { data: Overview | undefined }) {
  return (
    <TimeBars
      rows={data?.volume.map((b) => ({ t: b.t, other: Math.max(0, b.total - b.failed - b.blocked), failed: b.failed, blocked: b.blocked }))}
      series={[
        { key: "other", label: "Other events", color: "primary" },
        { key: "blocked", label: "Blocked or denied", color: "warn" },
        { key: "failed", label: "Failed sign-ins", color: "danger" },
      ]}
      interval={data?.interval ?? 3600}
      label={`Event volume: ${fmt(data?.totals.events ?? 0)} events, ${fmt(data?.totals.failedAuth ?? 0)} failed sign-ins`}
      caption={data && `${fmt(data.totals.events)} events, ${fmt(data.totals.failedAuth)} failed sign-ins`}
    />
  );
}
