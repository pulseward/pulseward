import type { ReactNode } from "react";
import { Link } from "react-router";
import { MonitorSmartphone } from "lucide-react";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { Copyable } from "@/kernel/copy";
import { GeoAttribution } from "@/kernel/geo";
import { IpLink, textLink, useErrors, UserLink } from "./lib";
import type { ErrorEvent } from "./types";

/** "AT" -> the flag emoji (regional indicator symbols); "" for anything but two letters. */
export const flag = (code?: string) =>
  code && /^[A-Za-z]{2}$/.test(code) ? String.fromCodePoint(...[...code.toUpperCase()].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65)) : "";

/** The user's label and the derived `user` tag value (Sentry order: id, email, username, IP). */
export function userOf(user: Record<string, unknown> | undefined): { label: string; tag: string } | null {
  for (const [k, prefix] of [["id", "id"], ["email", "email"], ["username", "username"], ["ip_address", "ip"]] as const) {
    const v = user?.[k];
    if (typeof v === "string" || typeof v === "number") return { label: String(user?.email ?? user?.username ?? v), tag: `${prefix}:${v}` };
  }
  return null;
}

const httpURL = (u?: string) => (u && /^https?:\/\//i.test(u) ? u : null);

/** Who hit the error, from where and with what: the derived client fields, each linking to the events like it. */
export function ClientPanel({ event }: { event: ErrorEvent }) {
  const e = useErrors();
  const c = event.client ?? {};
  const tags = new Map(event.tags ?? []);
  const user = userOf(event.user);
  const url = event.request?.url;
  const link = (children: ReactNode, params: Record<string, string>, title: string) => (
    <Link to={e.href("/events", params)} className={textLink} title={title}>
      {children}
    </Link>
  );
  /** A value linked to the events with the same tag, if the event has that tag. */
  const byTag = (value: string | undefined, ...keys: string[]) => {
    const key = keys.find((k) => tags.has(k));
    if (!value) return null;
    return key ? link(value, { tag: `${key}:${tags.get(key)}` }, `Events with ${key} ${tags.get(key)}`) : value;
  };
  const place = [c.city, c.region !== c.city && c.region, c.country].filter(Boolean).join(", ");

  const items: { key: string; value: ReactNode; mono?: boolean }[] = [];
  // User and IP open their entity pages (all products); the events like this one are a click away there.
  const userValue = user && (typeof event.user?.id === "string" || typeof event.user?.id === "number" ? String(event.user.id) : user.label);
  if (user && userValue) items.push({ key: "User", value: user.tag.startsWith("ip:") ? <IpLink org={e.org.slug} ip={userValue} /> : <UserLink org={e.org.slug} user={userValue} /> });
  if (c.ip) items.push({ key: "IP", value: <IpLink org={e.org.slug} ip={c.ip} /> });
  if (place)
    items.push({
      key: "Location",
      value: (
        <span>
          {flag(c.countryCode) && <span aria-hidden>{flag(c.countryCode)} </span>}
          {c.countryCode && tags.has("country") ? link(place, { tag: `country:${tags.get("country")}` }, `Events from ${c.country ?? c.countryCode}`) : place}
          {c.asn ? <span className="text-ink-2"> · AS{c.asn}</span> : null}
        </span>
      ),
    });
  if (c.browser) items.push({ key: "Browser", value: byTag(c.browser, "browser") });
  if (c.os) items.push({ key: "OS", value: byTag(c.os, "client_os", "os") });
  if (c.device || c.deviceType)
    items.push({ key: "Device", value: [byTag(c.device, "device"), c.deviceType && byTag(c.deviceType, "device.type")].filter(Boolean).reduce<ReactNode[]>((acc, v, i) => (i ? [...acc, ", ", v] : [v]), []) });
  if (url) {
    const href = httpURL(url);
    items.push({
      key: "URL",
      value: (
        <Copyable
          value={url}
          what="URL"
          mono
          display={href ? <a href={href} target="_blank" rel="noopener noreferrer" className={textLink}>{url}</a> : url}
        />
      ),
    });
  }
  if (!items.length) return null;
  return (
    <Panel icon={<MonitorSmartphone />} title="Client" description={c.userAgent} className="[&_p]:break-all">
      <div className="flex flex-col gap-3">
        <KeyValueList items={items} />
        {place && <GeoAttribution />}
      </div>
    </Panel>
  );
}
