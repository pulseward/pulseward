// SPDX-License-Identifier: AGPL-3.0-only

import type { Attributes, ClientInfo } from "./types";

// Client and request fields from the OpenTelemetry semantic conventions, picked from a record's
// attributes (then its resource). Shown as a compact summary and usable as attr filters.
// The server adds geolocation and the parsed user agent (clientinfo) as `client` at query time.

export type Field = { label: string; key: string; value: string };

const FIELDS: { label: string; keys: string[] }[] = [
  { label: "Method", keys: ["http.request.method", "http.method"] },
  { label: "URL", keys: ["url.full", "http.url", "url.path", "http.target", "http.route"] },
  { label: "Status", keys: ["http.response.status_code", "http.status_code"] },
  { label: "Client IP", keys: ["client.address", "source.address", "http.client_ip", "net.peer.ip"] },
  { label: "User", keys: ["user.id", "enduser.id", "user.name", "user.email"] },
  { label: "User agent", keys: ["user_agent.original", "http.user_agent"] },
  { label: "Country", keys: ["geo.country.iso_code", "geo.country.name"] },
  { label: "Region", keys: ["geo.region.iso_code", "geo.region.name"] },
  { label: "City", keys: ["geo.locality.name", "geo.city.name"] },
];

const text = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));

/** The client/request fields present in attrs (first) or resource, in a fixed order, then what the
 * server derived from them (location, browser, OS, device). */
export function clientFields(attrs: Attributes, resource: Attributes = {}, info?: ClientInfo): Field[] {
  const out: Field[] = [];
  for (const f of FIELDS) {
    for (const k of f.keys) {
      const v = attrs?.[k] ?? resource?.[k];
      if (v !== undefined && v !== null && v !== "") {
        out.push({ label: f.label, key: k, value: text(v) });
        break;
      }
    }
  }
  if (!info) return out;
  const has = (label: string) => out.some((f) => f.label === label);
  const join = (...p: (string | undefined)[]) => p.filter(Boolean).join(" ");
  const place = [info.city, info.region, info.country].filter(Boolean).join(", ");
  if (place && !has("Country")) out.push({ label: "Location", key: "", value: place });
  if (info.asOrg) out.push({ label: "Network", key: "", value: info.asn ? `${info.asOrg} (AS${info.asn})` : info.asOrg });
  if (info.browser) out.push({ label: "Browser", key: "", value: join(info.browser, info.browserVersion) });
  if (info.os) out.push({ label: "OS", key: "", value: join(info.os, info.osVersion) });
  const device = join(info.deviceType && info.deviceType !== "unknown" ? info.deviceType : "", info.deviceBrand, info.deviceModel);
  if (device) out.push({ label: "Device", key: "", value: device });
  return out;
}
