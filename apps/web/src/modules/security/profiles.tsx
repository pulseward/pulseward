// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Ban, KeyRound, List, Network, TriangleAlert, UserX } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { DataTable } from "@a31labs/rax/data-table";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { DetailFallback, ListSkeleton } from "@/kernel/data";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { GeoAttribution } from "@/kernel/geo";
import { Copyable } from "@/kernel/copy";
import { profileMarkdown } from "./ai";
import { ActionDialog, actionColumns, type ActionDraft } from "./actions";
import { EventList } from "./events";
import { findingColumns } from "./findings";
import { Badge } from "@a31labs/rax/badge";
import { EmptyState } from "@a31labs/rax/empty-state";
import { AccountLink, countryName, FAILED_AUTH_TYPES, FilterLink, fmt, fmtTime, IpLink, ipTarget, LoadError, useApi, useSecurity, type Sec } from "./lib";
import type { AccountProfile, AccountRow, IpProfile, IpRow, ProfileStats, SecurityEvent } from "./types";
import { ReputationBadges } from "./reputation";

/** Blocked (by an action or by the app's own SDK), allowed, or neither, and whether a new sign-in is required. */
export function BlockStatus({ p: { actions, appBlockedUntil } }: { p: IpProfile | AccountProfile }) {
  const active = actions.filter((a) => a.active);
  const block = active.find((a) => a.type === "block");
  const allow = active.find((a) => a.type === "allow");
  if (block) return <Badge tone="danger">{`Blocked${block.kind === "cidr" ? ` (range ${block.value})` : ""} ${block.expiresAt ? `until ${fmtTime(block.expiresAt)}` : "until revoked"}`}</Badge>;
  if (allow) return <Badge tone="ok">Allowed (exempt from rules)</Badge>;
  const stepUp = active.find((a) => a.type === "step_up");
  if (!appBlockedUntil && !stepUp) return <Badge tone="idle">Not blocked</Badge>;
  return (
    <span className="flex flex-wrap gap-1">
      {appBlockedUntil && <Badge tone="danger">{`Blocked in app until ${fmtTime(appBlockedUntil)}`}</Badge>}
      {stepUp && <Badge tone="warn">{`New sign-in required ${stepUp.expiresAt ? `until ${fmtTime(stepUp.expiresAt)}` : "until revoked"}`}</Badge>}
    </span>
  );
}

const failedAuth = { type: FAILED_AUTH_TYPES, outcome: "failed" }; // exactly the counted failed sign-ins

export function Stats({ s, st, filter }: { s: Sec; st: ProfileStats; filter: Record<string, string> }) {
  const link = (n: number, extra: Record<string, string> = {}) => ({ value: fmt(n), href: s.href("/events", { range: "30d", ...filter, ...extra }) });
  return (
    <StatGrid separate>
      <Stat label="Events" {...link(st.events)} icon={<List />} />
      <Stat label="Failed sign-ins" {...link(st.failedAuth, failedAuth)} icon={<UserX />} iconTone="danger" />
      <Stat label="Sign-ins" {...link(st.logins, { type: "auth.login.succeeded" })} icon={<KeyRound />} iconTone="ok" />
      <Stat
        label="Denied or blocked"
        value={fmt(st.denied + st.blocked)}
        hint={
          <>
            <FilterLink to={link(0, { outcome: "denied" }).href}>{`${fmt(st.denied)} denied`}</FilterLink>
            {", "}
            <FilterLink to={link(0, { outcome: "blocked" }).href}>{`${fmt(st.blocked)} blocked`}</FilterLink>
          </>
        }
        icon={<Ban />}
        iconTone="warn"
      />
    </StatGrid>
  );
}

/** The user's page in each app that set a user link (Policy), instead of names in Pulseward. */
export function userLinkItems(p: AccountProfile) {
  if (!p.userLinks.length) return [];
  return [
    {
      key: "In your app",
      value: (
        <span className="flex flex-col">
          {p.userLinks.map((l) => (
            <a key={l.project + l.userId} className="text-accent-text hover:underline" href={l.url} target="_blank" rel="noreferrer">
              {`${l.project}: ${l.userId}`}
            </a>
          ))}
        </span>
      ),
    },
  ];
}

export function Summary({ s, st, extra, filter }: { s: Sec; st: ProfileStats; extra: { key: string; value: React.ReactNode; mono?: boolean }[]; filter: Record<string, string> }) {
  const c = st.client ?? {};
  const place = [c.city, c.region, c.country].filter(Boolean).join(", ");
  return (
    <Panel title="Summary">
      <KeyValueList
        className="[overflow-wrap:anywhere]"
        items={[
          ...extra,
          { key: "First seen", value: st.firstSeen ? <RelativeTime date={st.firstSeen} /> : "–" },
          { key: "Last seen", value: st.lastSeen ? <RelativeTime date={st.lastSeen} /> : "–" },
          { key: "Projects", value: st.projects.length ? <span className="flex flex-wrap gap-x-2">{st.projects.map((p) => <FilterLink key={p} to={s.href("/events", { project: p, range: "30d", ...filter })}>{p}</FilterLink>)}</span> : "–" },
          { key: "Countries", value: st.countries.map((x) => `${countryName(x.key)} (${fmt(x.count)})`).join(", ") || "–" },
          ...(place ? [{ key: "Last location", value: place }] : []),
          ...(c.asOrg ? [{ key: "Network", value: c.asn ? `${c.asOrg} (AS${c.asn})` : c.asOrg }] : []),
          ...(c.browser ? [{ key: "Last browser", value: [c.browser, c.browserVersion, c.os && `on ${c.os}`].filter(Boolean).join(" ") }] : []),
          {
            key: "Event types",
            value: st.types.length ? <span className="flex flex-wrap gap-x-2">{st.types.map((t) => <FilterLink key={t.key} to={s.href("/events", { type: t.key, range: "30d", ...filter })}>{`${t.key} (${fmt(t.count)})`}</FilterLink>)}</span> : "–",
          },
        ]}
      />
      {place && <GeoAttribution className="m-0 mt-2 text-sm text-ink-2" />}
    </Panel>
  );
}

/** Where the user may act on a profile's subject: the projects that saw it (its findings outlive its events). */
const actionProjects = (s: Sec, p: IpProfile | AccountProfile) => s.projectsWith("security.actions.manage", [...new Set([...p.stats.projects, ...p.findings.map((f) => f.project)])]);

/** Block an IP or lift its local blocks, for users who may act in a project that saw it. */
export function IpActions({ s, p, reload, size }: { s: Sec; p: IpProfile; reload: () => void; size?: "sm" }) {
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  const projects = actionProjects(s, p);
  if (!p.ip || !projects.length) return null;
  return (
    <>
      <Button size={size} variant="primary" tone="danger" onClick={() => setDraft({ type: "block", ...ipTarget(p.ip) })}>
        Block IP
      </Button>
      <Button size={size} onClick={() => setDraft({ type: "clear", kind: "ip", value: p.ip })}>
        Lift local blocks
      </Button>
      {draft && <ActionDialog s={s} projects={projects} draft={draft} onClose={() => setDraft(null)} onDone={() => (setDraft(null), reload())} />}
    </>
  );
}

/** Block an account, require a new sign-in or lift its local blocks: as IpActions. */
export function AccountActions({ s, p, reload, size }: { s: Sec; p: AccountProfile; reload: () => void; size?: "sm" }) {
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  const projects = actionProjects(s, p);
  if (!projects.length) return null;
  const target = { kind: "account", value: p.account } as const;
  return (
    <>
      <Button size={size} variant="primary" tone="danger" onClick={() => setDraft({ type: "block", ...target })}>
        Block account
      </Button>
      <Button size={size} onClick={() => setDraft({ type: "step_up", ...target })}>
        Require new sign-in
      </Button>
      <Button size={size} onClick={() => setDraft({ type: "clear", ...target })}>
        Lift local blocks
      </Button>
      {draft && <ActionDialog s={s} projects={projects} draft={draft} onClose={() => setDraft(null)} onDone={() => (setDraft(null), reload())} />}
    </>
  );
}

/** Everything about one IP across the organization (or the selected project). */
export function IpPage() {
  const s = useSecurity();
  const { ip = "" } = useParams();
  const navigate = useNavigate();
  const [since] = useState(() => new Date(Date.now() - 30 * 86400e3).toISOString());
  const res = useApi<IpProfile>(s.api(`/ips/${encodeURIComponent(ip)}`));
  const events = useApi<{ events: SecurityEvent[] }>(s.api("/events", { ip, from: since }));
  const crumbs = [{ label: "Events", href: s.href("/events") }, { label: res.data?.ip || ip }];
  const p = res.data;
  if (!p)
    return (
      <DetailFallback
        res={res}
        header={<PageHeader icon={<Network />} title={`IP ${ip}`} breadcrumbs={crumbs} />}
        what="IP"
        description="No security events from this address reached a project you can see."
        back={{ label: "Back to events", href: s.href("/events") }}
      />
    );
  const label = p.ip || `hash ${p.ipHash.slice(0, 10)}…`;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Network />}
        title={`IP ${label}`}
        description={<BlockStatus p={p} />}
        breadcrumbs={crumbs}
        actions={
          <div className="flex flex-wrap gap-2">
            <IpActions s={s} p={p} reload={res.reload} />
            <AiActions org={s.org.slug} prompt="analyze" />
            <CopyForAI getText={() => profileMarkdown("IP", p.ip || p.ipHash, p, events.data?.events ?? [])} />
          </div>
        }
      />
      <Stats s={s} st={p.stats} filter={{ ip: p.ip || p.ipHash }} />
      <Summary
        s={s}
        st={p.stats}
        filter={{ ip: p.ip || p.ipHash }}
        extra={[
          ...(p.ip ? [{ key: "IP", value: <Copyable value={p.ip} what="IP" mono /> }] : []),
          { key: "IP hash", value: <Copyable value={p.ipHash} what="IP hash" mono /> },
          ...(p.reputation?.length ? [{ key: "Reputation", value: <ReputationBadges s={s} tags={p.reputation} /> }] : []),
        ]}
      />
      <DataTable<AccountRow>
        label="Accounts from this IP"
        icon={<KeyRound />}
        title="Accounts from this IP"
        rows={p.accounts}
        columns={[
          { id: "account", header: "Account", cell: (a) => <AccountLink s={s} account={a.account} />, sortValue: (a) => a.account },
          { id: "failed", header: "Failed sign-ins", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { range: "30d", ip: p.ip || p.ipHash, account: a.account, ...failedAuth })}>{fmt(a.failed)}</FilterLink>, sortValue: (a) => a.failed, firstSort: "desc", hideable: true },
          { id: "total", header: "Events", numeric: true, cell: (a) => <FilterLink to={s.href("/events", { range: "30d", ip: p.ip || p.ipHash, account: a.account })}>{fmt(a.total)}</FilterLink>, sortValue: (a) => a.total, firstSort: "desc", hideable: true },
        ]}
        getRowId={(a) => a.account}
        pageSize={1000}
        empty={{ title: "No accounts", description: "No event from this IP named an account." }}
      />
      <Related s={s} p={p} navigate={navigate} reload={res.reload} />
      <RecentEvents s={s} events={events} />
    </div>
  );
}

/** Everything about one account (user ID or email hash) across the organization. */
export function AccountPage() {
  const s = useSecurity();
  const { account = "" } = useParams();
  const navigate = useNavigate();
  const [since] = useState(() => new Date(Date.now() - 30 * 86400e3).toISOString());
  const res = useApi<AccountProfile>(s.api(`/accounts/${encodeURIComponent(account)}`));
  const events = useApi<{ events: SecurityEvent[] }>(s.api("/events", { account, from: since }));
  const p = res.data;
  // The server keys an email by its hash (like the SDK): show and copy that key, never the email in the URL.
  const key = p?.account ?? (account.includes("@") ? "" : account);
  const shortAccount = /^[0-9a-f]{64}$/.test(key) ? `${key.slice(0, 10)}…` : key;
  const crumbs = [{ label: "Events", href: s.href("/events") }, { label: shortAccount || "Account" }];
  if (!p)
    return (
      <DetailFallback
        res={res}
        header={<PageHeader icon={<KeyRound />} title={shortAccount ? `Account ${shortAccount}` : "Account"} breadcrumbs={crumbs} />}
        what="account"
        description="No security events of this account reached a project you can see."
        back={{ label: "Back to events", href: s.href("/events") }}
      />
    );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<KeyRound />}
        title={`Account ${shortAccount}`}
        description={<BlockStatus p={p} />}
        breadcrumbs={crumbs}
        actions={
          <div className="flex flex-wrap gap-2">
            <AccountActions s={s} p={p} reload={res.reload} />
            <AiActions org={s.org.slug} prompt="analyze" />
            <CopyForAI getText={() => profileMarkdown("account", key, p, events.data?.events ?? [])} />
          </div>
        }
      />
      <Stats s={s} st={p.stats} filter={{ account: key }} />
      <Summary
        s={s}
        st={p.stats}
        filter={{ account: key }}
        extra={[
          { key: "Account", value: <Copyable value={key} what="account" mono /> },
          ...userLinkItems(p),
          ...(p.actorIds.filter((x) => x !== key).length ? [{ key: "User IDs", value: <span className="flex flex-col">{p.actorIds.filter((x) => x !== key).map((x) => <AccountLink key={x} s={s} account={x} />)}</span> }] : []),
          ...(p.emailHashes.filter((x) => x !== key).length ? [{ key: "Email hashes", value: <span className="flex flex-col">{p.emailHashes.filter((x) => x !== key).map((x) => <AccountLink key={x} s={s} account={x} />)}</span> }] : []),
        ]}
      />
      <DataTable<IpRow>
        label="IPs of this account"
        icon={<Network />}
        title="IPs of this account"
        rows={p.ips}
        columns={[
          { id: "ip", header: "IP", cell: (r) => <IpLink s={s} ip={r.ip} hash={r.ipHash} />, sortValue: (r) => r.ip || r.ipHash },
          { id: "country", header: "Country", cell: (r) => (r.country ? countryName(r.country) : "–"), sortValue: (r) => (r.country ? countryName(r.country) : null), hideable: true },
          { id: "failed", header: "Failed sign-ins", numeric: true, cell: (r) => <FilterLink to={s.href("/events", { range: "30d", account: key, ip: r.ip || r.ipHash, ...failedAuth })}>{fmt(r.failed)}</FilterLink>, sortValue: (r) => r.failed, firstSort: "desc", hideable: true },
          { id: "total", header: "Events", numeric: true, cell: (r) => <FilterLink to={s.href("/events", { range: "30d", account: key, ip: r.ip || r.ipHash })}>{fmt(r.total)}</FilterLink>, sortValue: (r) => r.total, firstSort: "desc", hideable: true },
        ]}
        getRowId={(r) => r.ipHash}
        pageSize={1000}
        empty={{ title: "No IPs", description: "No event of this account had an IP." }}
      />
      <Related s={s} p={p} navigate={navigate} reload={res.reload} />
      <RecentEvents s={s} events={events} />
    </div>
  );
}

export function Related({ s, p, navigate, reload }: { s: Sec; p: IpProfile | AccountProfile; navigate: (h: string) => void; reload: () => void }) {
  return (
    <>
      <DataTable
        label="Findings"
        icon={<TriangleAlert />}
        title="Findings"
        rows={p.findings}
        columns={findingColumns(s)}
        getRowId={(f) => f.id}
        pageSize={1000}
        rowHref={(f) => s.href(`/findings/${f.shortId}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No findings", description: "No rule has fired for it." }}
      />
      <DataTable label="Actions" icon={<Ban />} title="Actions" rows={p.actions} columns={actionColumns(s, reload)} getRowId={(a) => a.id} pageSize={1000} empty={{ title: "No actions", description: "Not blocked, allowed or flagged." }} />
    </>
  );
}

function RecentEvents({ s, events: res }: { s: Sec; events: { data?: { events: SecurityEvent[] }; error?: Error; reload: () => void } }) {
  const events = res.data?.events;
  return (
    <Panel flush title="Recent events" description="The last 50 in the last 30 days.">
      {res.error ? <LoadError title="Could not load recent events" error={res.error} retry={res.reload} /> : !events ? <ListSkeleton /> : events.length === 0 ? <EmptyState title="No events" description="Nothing in the last 30 days." /> : <EventList s={s} events={events} label="Recent events" />}
    </Panel>
  );
}
