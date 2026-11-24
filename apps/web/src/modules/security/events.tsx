import { useState } from "react";
import { Button } from "@a31labs/rax/button";
import { ChevronDown, ChevronRight, List, X } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { GeoAttribution } from "@/kernel/geo";
import { Copyable } from "@/kernel/copy";
import { eventsMarkdown } from "./ai";
import { AccountLink, capitalize, FilterLink, fmtTime, IpLink, LoadError, LoadMore, OutcomeBadge, RangePicker, type Sec, useCursorList, useParam, useSecurity } from "./lib";
import type { SecurityEvent } from "./types";
import { ListSkeleton } from "@/kernel/data";
import { EmptyState } from "@a31labs/rax/empty-state";

const ALL = "*";
const OUTCOMES = ["succeeded", "failed", "denied", "blocked", "detected"];
const TYPES = [
  { value: "auth.*", label: "Authentication (auth.*)" },
  { value: "auth.login.failed", label: "Failed sign-ins" },
  { value: "auth.login.succeeded", label: "Sign-ins" },
  { value: "access.denied", label: "Access denied" },
  { value: "access.scanner", label: "Scanner requests" },
  { value: "rate.limited", label: "Rate limited" },
  { value: "input.rejected", label: "Input rejected" },
  { value: "admin.action", label: "Admin actions" },
  { value: "api.*", label: "API (api.*)" },
  { value: "detection.*", label: "SDK detections (detection.*)" },
];

const account = (e: SecurityEvent) => e.emailHash || e.actorId;

/** One event: a summary line that expands to every field. */
export function EventRow({ s, e, open, onToggle }: { s: Sec; e: SecurityEvent; open: boolean; onToggle: () => void }) {
  const attrs = Object.keys(e.attributes ?? {}).length > 0;
  const c = e.client ?? {};
  const place = [c.city, c.region, c.country].filter(Boolean).join(", ");
  return (
    <li className="flex flex-col">
      <button type="button" onClick={onToggle} aria-expanded={open} className="flex w-full min-w-0 cursor-pointer items-center gap-3 bg-transparent px-4 py-2 text-left hover:bg-surface-2">
        {open ? <ChevronDown aria-hidden size={16} className="shrink-0" /> : <ChevronRight aria-hidden size={16} className="shrink-0" />}
        <time dateTime={e.timestamp} className="w-36 shrink-0 text-sm whitespace-nowrap text-ink-2 max-sm:hidden">
          {fmtTime(e.timestamp)}
        </time>
        <span className="min-w-0 flex-1 truncate font-mono text-sm">{e.type}</span>
        <OutcomeBadge outcome={e.outcome} />
        <span className="w-40 shrink-0 truncate text-sm text-ink-2 max-md:hidden">{e.route}</span>
      </button>
      {open && (
        <div className="flex flex-col gap-3 px-4 pt-1 pb-4 sm:pl-11">
          <KeyValueList
            className="break-all"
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
              ...(c.browser ? [{ key: "Browser", value: [c.browser, c.browserVersion, c.os && `on ${c.os}`].filter(Boolean).join(" ") }] : []),
              ...(e.route ? [{ key: "Request", value: <span className="font-mono">{e.method} <FilterLink to={s.href("/events", { route: e.route })}>{e.route}</FilterLink> {e.status ?? ""}</span> }] : []),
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

export function EventList({ s, events, label }: { s: Sec; events: SecurityEvent[]; label: string }) {
  const [open, setOpen] = useState<string | null>(null);
  return (
    <ul className="m-0 list-none divide-y divide-line p-0" aria-label={label}>
      {events.map((e) => (
        <EventRow key={e.id} s={s} e={e} open={open === e.id} onToggle={() => setOpen(open === e.id ? null : e.id)} />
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
  };
  const list = useCursorList<SecurityEvent>(s.api("/events", { ...filters, from: s.range.from, to: s.range.to }), "events");
  const typeItems = [{ value: ALL, label: "All types" }, ...TYPES];
  if (filters.type && !typeItems.some((t) => t.value === filters.type)) typeItems.push({ value: filters.type, label: filters.type });
  const chips = (["ip", "account", "service", "route"] as const).filter((k) => filters[k]);
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<List />}
        title="Events"
        actions={<CopyForAI getText={() => eventsMarkdown(list.rows, { scope: s.scopeName, from: s.range.from, to: s.range.to, filters })} />}
      />
      <FilterBar query={filters.route} onQueryChange={(v) => set({ route: v.trim() || null })} placeholder="Exact route, e.g. /api/auth/login">
        <RangePicker s={s} />
        <Select aria-label="Type" className="w-full sm:w-56" value={filters.type || ALL} onValueChange={(v) => set({ type: v === ALL ? null : v })} items={typeItems} />
        <Select
          aria-label="Outcome"
          className="w-full sm:w-40"
          value={filters.outcome || ALL}
          onValueChange={(v) => set({ outcome: v === ALL ? null : v })}
          items={[{ value: ALL, label: "All outcomes" }, ...OUTCOMES.map((o) => ({ value: o, label: capitalize(o) }))]}
        />
        {chips.map((k) => (
          <Button key={k} size="sm" onClick={() => set({ [k]: null })} aria-label={`Remove filter ${k}`}>
            {k}: {filters[k].length > 24 ? `${filters[k].slice(0, 12)}…` : filters[k]} <X aria-hidden size={14} />
          </Button>
        ))}
      </FilterBar>
      {list.error && <LoadError title="Could not load events" error={list.error} retry={list.reload} />}
      <Panel flush title={`${list.rows.length}${list.next ? "+" : ""} events`}>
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
