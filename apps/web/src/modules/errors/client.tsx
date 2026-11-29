// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import { ExternalLink } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { Copyable } from "@/kernel/copy";
import { fmtDateTime } from "@/kernel/format";
import { countryFlag, GeoAttribution } from "@/kernel/geo";
import { IpLink, ReleaseLink, searchTerm, textLink, useErrors, UserLink } from "./lib";
import type { ErrorEvent } from "./types";

/** The user's label and the derived `user` tag value (Sentry order: id, email, username, IP). */
function userOf(user: Record<string, unknown> | undefined): { label: string; tag: string } | null {
  for (const [k, prefix] of [["id", "id"], ["email", "email"], ["username", "username"], ["ip_address", "ip"]] as const) {
    const v = user?.[k];
    if (typeof v === "string" || typeof v === "number") return { label: String(user?.email ?? user?.username ?? v), tag: `${prefix}:${v}` };
  }
  return null;
}

const httpUrl = (u?: string) => (u && /^https?:\/\//i.test(u) ? u : null);
/** Tag keys the issue search accepts as `key:value` (search.go keyRe). */
const searchable = (key: string) => /^[a-zA-Z0-9_.-]+$/.test(key);

/** The event's trace ID (contexts.trace.trace_id), if it carries one. */
export const traceId = (ev: ErrorEvent) => {
  const id = (ev.contexts?.trace as { trace_id?: unknown } | undefined)?.trace_id;
  return typeof id === "string" && /^[0-9a-f]{32}$/i.test(id) ? id.toLowerCase() : null;
};

/** The trace ID with copy, linking to the Observe trace where the user may see Observe, else to the issues of the trace. */
function TraceLink({ traceId, project }: { traceId: string; project: string }) {
  const e = useErrors();
  const t = useTenant();
  const observe = (t.moduleEnabled?.("observe") ?? true) && e.canIn(project, "observe.overview.view");
  const href = observe
    ? withQuery(`/${e.org.slug}/observe/traces/${traceId}`, { project: e.project?.slug, env: e.environment })
    : e.href("/issues", { q: `trace:${traceId}` });
  return (
    <Copyable
      value={traceId}
      what="trace ID"
      mono
      display={
        <Link to={href} className={`break-all ${textLink}`} title={observe ? "Open the trace in Observe" : "Issues of this trace"}>
          {traceId}
        </Link>
      }
    />
  );
}

/** An external link icon for http(s) values (never other schemes). */
export function OpenLink({ url, what }: { url: string; what: string }) {
  const href = httpUrl(url);
  return href ? (
    <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex shrink-0 text-ink-2 hover:text-ink" aria-label={`Open ${what} in a new tab`} title={`Open ${what} in a new tab`}>
      <ExternalLink aria-hidden size={14} />
    </a>
  ) : null;
}

const CAP = 8;

/**
 * "This event": its facts (time, environment, release, trace, user, URL, client, ...) capped at
 * CAP rows with "Show all", then its tags as chips. Filterable facts and every tag link to the
 * issues with that value (all statuses); user and IP open their entity pages.
 */
export function EventFacts({ event, project }: { event: ErrorEvent; project: string }) {
  const e = useErrors();
  const [all, setAll] = useState(false);
  const c = event.client ?? {};
  const tags = new Map(event.tags ?? []);
  const user = userOf(event.user);
  const url = event.request?.url;
  const trace = traceId(event);
  const issues = (key: string, value: string) => e.href("/issues", { status: "all", q: searchTerm(key, value) });
  /** A value linked to the issues with the same tag, if the event has one of these tag keys. */
  const byTag = (value: string | undefined, ...keys: string[]) => {
    const key = keys.find((k) => tags.has(k));
    if (!value) return null;
    if (!key) return value;
    const v = tags.get(key)!;
    return (
      <Link to={issues(key, v)} className={textLink} title={`Issues with ${key} ${v}`}>
        {value}
      </Link>
    );
  };
  const place = [c.city, c.region !== c.city && c.region, c.country].filter(Boolean).join(", ");

  const items: { key: string; value: ReactNode; mono?: boolean }[] = [];
  const add = (key: string, value: ReactNode, mono?: boolean) => value && items.push({ key, value, mono });
  add("Time", <RelativeTime date={event.timestamp} title={fmtDateTime(event.timestamp)} />);
  add(
    "Environment",
    event.environment && (
      <Link to={e.href("/issues", { status: "all", env: event.environment })} className={textLink} title="Issues in this environment">
        {event.environment}
      </Link>
    ),
  );
  add("Release", event.release && <ReleaseLink e={e} version={event.release} project={project} />);
  add("Trace", trace && <TraceLink traceId={trace} project={project} />);
  // User and IP open their entity pages (all products).
  const userValue = user && (typeof event.user?.id === "string" || typeof event.user?.id === "number" ? String(event.user.id) : user.label);
  if (user && userValue) add("User", user.tag.startsWith("ip:") ? <IpLink org={e.org.slug} ip={userValue} /> : <UserLink org={e.org.slug} user={userValue} />);
  if (url)
    add(
      "URL",
      <span className="inline-flex max-w-full min-w-0 items-center gap-1">
        <Copyable
          value={url}
          what="URL"
          mono
          display={
            <button type="button" className={`cursor-pointer border-0 bg-transparent p-0 text-left font-mono break-all ${textLink}`} title="Show the request"
              onClick={() => document.getElementById("event-request")?.scrollIntoView({ behavior: "smooth", block: "start" })}>
              {url}
            </button>
          }
        />
        <OpenLink url={url} what="the URL" />
      </span>,
    );
  add("Browser", byTag(c.browser, "browser"));
  add("OS", byTag(c.os, "client_os", "os"));
  if (place)
    add(
      "Location",
      <span>
        {countryFlag(c.countryCode) && <span aria-hidden>{countryFlag(c.countryCode)} </span>}
        {byTag(place, "country")}
        {c.asn ? <span className="text-ink-2"> · AS{c.asn}</span> : null}
      </span>,
    );
  if (c.device || c.deviceType)
    add("Device", [byTag(c.device, "device"), c.deviceType && byTag(c.deviceType, "device.type")].filter(Boolean).reduce<ReactNode[]>((acc, v, i) => (i ? [...acc, ", ", v] : [v]), []));
  add("IP", c.ip && <IpLink org={e.org.slug} ip={c.ip} />);
  add("Transaction", event.transaction && byTag(event.transaction, "transaction"), true);
  add("Server", event.serverName && byTag(event.serverName, "server_name"), true);
  add("Event ID", <Copyable value={event.eventId} what="event ID" mono />);
  add("User agent", c.userAgent && <span className="break-all">{c.userAgent}</span>);

  const shown = all ? items : items.slice(0, CAP);
  return (
    <div className="flex flex-col gap-4">
      <KeyValueList items={shown} />
      {items.length > CAP && (
        <div>
          <Button size="sm" variant="ghost" onClick={() => setAll(!all)} aria-expanded={all}>
            {all ? "Show fewer" : `Show all ${items.length}`}
          </Button>
        </div>
      )}
      {place && shown.some((i) => i.key === "Location") && <GeoAttribution />}
      {!!event.tags?.length && (
        <section className="flex flex-col gap-2">
          <h3 className="m-0 text-base font-semibold">Tags</h3>
          <ul className="m-0 flex list-none flex-wrap gap-2 p-0" aria-label="Tags of this event">
            {event.tags.map(([k, v], i) => (
              <li key={`${k}-${i}`} className="inline-flex max-w-full min-w-0 items-center gap-1 rounded-full border border-line px-3 py-0.5 text-sm">
                {searchable(k) ? (
                  <Link to={issues(k, v)} className="min-w-0 break-all text-ink hover:underline" title={`Issues with ${k} ${v}`}>
                    <span className="text-ink-2">{k}:</span> {v}
                  </Link>
                ) : (
                  <span className="min-w-0 break-all">
                    <span className="text-ink-2">{k}:</span> {v}
                  </span>
                )}
                <OpenLink url={v} what={k} />
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
