// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { ChevronDown, ChevronRight, List } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { FilterChips } from "@a31labs/rax/chip-group";
import { CodeBlock } from "@a31labs/rax/code-block";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { GeoAttribution } from "@/kernel/geo";
import { Copyable } from "@/kernel/copy";
import { eventMarkdown, eventsMarkdown } from "./ai";
import { AccountLink, capitalize, count, countryName, FAILED_AUTH_TYPES, FilterLink, fmtTime, IpLink, LoadError, LoadMore, OutcomeBadge, RangePicker, type Sec, subjectQuery, useCursorList, useParam, useSecurity } from "./lib";
import { clip } from "@/kernel/format";
import { AGENT_CATEGORIES, type SecurityEvent } from "./types";
import { REPUTATION, ReputationBadges } from "./reputation";
import { ListSkeleton } from "@/kernel/data";
import { EmptyState } from "@a31labs/rax/empty-state";

const OUTCOMES = ["succeeded", "failed", "denied", "blocked", "detected"];
// Lists the overview's counts link to (several outcomes at once).
const OUTCOME_SETS = [
  { value: "blocked,denied", label: "Blocked or denied" },
  { value: "failed,denied,blocked", label: "Failed, denied or blocked" },
];
const TYPES = [
  { value: "auth.*", label: "Authentication (auth.*)" },
  { value: FAILED_AUTH_TYPES, label: "Sign-ins and API keys (auth.*, api.key.invalid)" },
  { value: "auth.login.failed", label: "Failed sign-ins" },
  { value: "auth.login.succeeded", label: "Sign-ins" },
  { value: "access.denied", label: "Access denied" },
  { value: "access.scanner", label: "Scanner requests" },
  { value: "access.would_block", label: "Would have been blocked (on Monitor)" },
  { value: "rate.limited", label: "Rate limited" },
  { value: "input.rejected", label: "Input rejected" },
  { value: "admin.action", label: "Admin actions" },
  { value: "api.*", label: "API (api.*)" },
  { value: "detection.*", label: "SDK detections (detection.*)" },
];

const account = (e: SecurityEvent) => e.emailHash || e.actorId;

/** One event: a summary line that expands to every field. */
/** `ai`: Analyze with AI and Copy for AI for the event (off for a finding's evidence, which outlives retention). */
export function EventRow({ s, e, open, onToggle, ai = true }: { s: Sec; e: SecurityEvent; open: boolean; onToggle: () => void; ai?: boolean }) {
  const attrs = Object.keys(e.attributes ?? {}).length > 0;
  const c = e.client ?? {};
  const place = [c.city, c.region, c.country].filter(Boolean).join(", ");
  return (
    <li className="flex flex-col">
      <button type="button" onClick={onToggle} aria-expanded={open} className="flex w-full min-w-0 cursor-pointer items-center gap-3 bg-transparent px-4 py-2 text-left hover:bg-surface-2">
        {open ? <ChevronDown aria-hidden size={16} className="shrink-0" /> : <ChevronRight aria-hidden size={16} className="shrink-0" />}
        <time dateTime={e.timestamp} className="shrink-0 text-sm whitespace-nowrap text-ink-2 sm:w-36">
          {fmtTime(e.timestamp)}
        </time>
        <span className="min-w-0 flex-1 truncate font-mono text-sm" title={e.type}>{e.type}</span>
        {c.deviceType === "bot" && <Badge tone="info">bot</Badge>}
        {c.agent && <Badge tone="info">{c.agent}</Badge>}
        <span className="max-sm:hidden">
          <ReputationBadges tags={e.reputation} />
        </span>
        <OutcomeBadge outcome={e.outcome} />
        <span className="w-40 shrink-0 truncate text-sm text-ink-2 max-md:hidden">{e.route}</span>
      </button>
      {open && (
        <div className="flex flex-col gap-3 px-4 pt-1 pb-4 sm:pl-11">
          {ai && (
            <div className="flex flex-wrap gap-2">
              <AiActions org={s.org.slug} prompt="analyze" target={`event:${e.id}`} size="sm" />
              <CopyForAI size="sm" getText={() => eventMarkdown(e)} />
            </div>
          )}
          <KeyValueList
            className="[overflow-wrap:anywhere]"
            items={[
              { key: "Time", value: fmtTime(e.timestamp) },
              { key: "Event ID", value: <Copyable value={e.id} what="event ID" mono /> },
              { key: "Type", value: <FilterLink to={s.href("/events", { type: e.type })}>{e.type}</FilterLink> },
              { key: "Project", value: e.project ? <FilterLink to={s.href("/events", { project: e.project })}>{e.project}</FilterLink> : "–" },
              { key: "Account", value: <AccountLink s={s} account={account(e)} /> },
              ...(e.actorId && e.emailHash ? [{ key: "User ID", value: <AccountLink s={s} account={e.actorId} /> }] : []),
              { key: "IP", value: <IpLink s={s} ip={e.ip} hash={e.ipHash} /> },
              ...(place ? [{ key: "Location", value: place }] : []),
              ...(c.asOrg ? [{ key: "Network", value: c.asn ? `${c.asOrg} (AS${c.asn})` : c.asOrg }] : []),
              ...(e.reputation?.length ? [{ key: "Reputation", value: <ReputationBadges s={s} tags={e.reputation} /> }] : []),
              ...(c.agent ? [{ key: "AI agent", value: <span className="flex flex-wrap items-center gap-1">{c.agent}{c.agentCategory && <FilterLink to={s.href("/events", { agent: c.agentCategory })}>{AGENT_CATEGORIES[c.agentCategory] ?? c.agentCategory}</FilterLink>}</span> }] : []),
              ...(c.browser ? [{ key: "Browser", value: [c.browser, c.browserVersion, c.os && `on ${c.os}`].filter(Boolean).join(" ") }] : []),
              ...(e.route ? [{ key: "Request", value: <span className="flex flex-wrap items-center gap-1 font-mono">{e.method} <Copyable value={e.route} what="path" mono display={<FilterLink to={s.href("/events", { route: e.route })}>{e.route}</FilterLink>} /> {e.status ?? ""}</span> }] : []),
              ...(e.service ? [{ key: "Service", value: <FilterLink to={s.href("/events", { service: e.service })}>{e.service}</FilterLink> }] : []),
              ...(e.environment ? [{ key: "Environment", value: e.environment }] : []),
              { key: "Severity", value: e.severity },
              ...(e.outcome ? [{ key: "Outcome", value: <FilterLink to={s.href("/events", { outcome: e.outcome })}>{e.outcome}</FilterLink> }] : []),
            ]}
          />
          {attrs && <CodeBlock title="Attributes" code={JSON.stringify(e.attributes, null, 2)} language="json" />}
          {place && <GeoAttribution />}
        </div>
      )}
    </li>
  );
}

export function EventList({ s, events, label, ai }: { s: Sec; events: SecurityEvent[]; label: string; ai?: boolean }) {
  const [open, setOpen] = useState<string | null>(null);
  return (
    <ul className="m-0 list-none divide-y divide-line p-0" aria-label={label}>
      {events.map((e) => (
        <EventRow key={e.id} s={s} e={e} open={open === e.id} onToggle={() => setOpen(open === e.id ? null : e.id)} ai={ai} />
      ))}
    </ul>
  );
}

/** Events explorer. Filters and the time range live in the URL. */
export function EventsPage() {
  const s = useSecurity();
  const { params, set } = useParam();
  const filters = {
    type: params.get("type") ?? "",
    outcome: params.get("outcome") ?? "",
    ip: params.get("ip") ?? "",
    account: params.get("account") ?? "",
    service: params.get("service") ?? "",
    route: params.get("route") ?? "",
    country: params.get("country") ?? "",
    reputation: params.get("reputation") ?? "",
    agent: params.get("agent") ?? "",
  };
  const list = useCursorList<SecurityEvent>(s.api("/events", { ...filters, from: s.range.from, to: s.range.to }), "events");
  const typeItems = [{ value: "", label: "All types" }, ...TYPES];
  if (filters.type && !typeItems.some((t) => t.value === filters.type)) typeItems.push({ value: filters.type, label: filters.type });
  const chips = (["service", "route", "country"] as const).filter((k) => filters[k]);
  const outcomeItems = [{ value: "", label: "All outcomes" }, ...OUTCOMES.map((o) => ({ value: o, label: capitalize(o) })), ...OUTCOME_SETS];
  if (filters.outcome && !outcomeItems.some((o) => o.value === filters.outcome)) outcomeItems.push({ value: filters.outcome, label: filters.outcome });
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<List />}
        title="Events"
        actions={
          <>
            <AiActions org={s.org.slug} prompt="analyze" />
            <CopyForAI getText={() => eventsMarkdown(list.rows, { scope: s.scopeName, from: s.range.from, to: s.range.to, filters })} />
          </>
        }
      />
      <FilterBar query={filters.ip || filters.account} onQueryChange={(v) => set(subjectQuery(v), true)} placeholder="IP, user ID, email or email hash" active={[s.range.param || s.range.absolute, filters.type, filters.outcome, filters.reputation, filters.agent].filter(Boolean).length}>
        <RangePicker s={s} />
        <Select aria-label="Type" className="w-full sm:w-56" value={filters.type} onValueChange={(v) => set({ type: v || null })} items={typeItems} />
        <Select
          aria-label="Outcome"
          className="w-full sm:w-40"
          value={filters.outcome}
          onValueChange={(v) => set({ outcome: v || null })}
          items={outcomeItems}
        />
        <Select
          aria-label="Reputation"
          className="w-full sm:w-44"
          value={filters.reputation}
          onValueChange={(v) => set({ reputation: v || null })}
          items={[{ value: "", label: "Any reputation" }, ...Object.entries(REPUTATION).map(([value, label]) => ({ value, label }))]}
        />
        <Select
          aria-label="AI agent"
          className="w-full sm:w-44"
          value={filters.agent}
          onValueChange={(v) => set({ agent: v || null })}
          items={[{ value: "", label: "All clients" }, { value: "any", label: "Any AI agent" }, ...Object.entries(AGENT_CATEGORIES).map(([value, label]) => ({ value, label }))]}
        />
        <FilterChips items={chips.map((k) => ({ value: k, label: `${k}: ${clip(k === "country" ? countryName(filters[k]) : filters[k], 24)}` }))} onRemove={(k) => set({ [k]: null })} />
      </FilterBar>
      {list.error && <LoadError title="Could not load events" error={list.error} retry={list.reload} />}
      <Panel flush title={list.next ? `${list.rows.length}+ events` : count(list.rows.length, "events")}>
        {list.state === "loading" && list.rows.length === 0 ? (
          <ListSkeleton />
        ) : list.rows.length === 0 ? (
          <EmptyState title="No events match" description="Widen the time range or remove a filter." />
        ) : (
          <EventList s={s} events={list.rows} label="Security events" />
        )}
      </Panel>
      <LoadMore list={list} />
    </div>
  );
}
