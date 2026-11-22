import type { Attributes } from "./types";

// Client and request fields from the OpenTelemetry semantic conventions, picked from a record's
// attributes (then its resource). Shown as a compact summary and usable as attr filters.
// Server-side enrichment (GeoIP, parsed user agents) can later add geo.* attributes at ingest.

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

/** The client/request fields present in attrs (first) or resource, in a fixed order. */
export function clientFields(attrs: Attributes, resource: Attributes = {}): Field[] {
  const out: Field[] = [];
  for (const f of FIELDS) {
    for (const k of f.keys) {
      const v = attrs?.[k] ?? resource?.[k];
      if (v !== undefined && v !== null && v !== "") {
        out.push({ label: f.label, key: k, value: text(v) });
        if (f.label === "User agent") {
          const ua = parseUserAgent(text(v));
          if (ua) out.push({ label: "Browser", key: k, value: ua });
        }
        break;
      }
    }
  }
  return out;
}

/** "Chrome 131 on macOS" from a user agent string, or "" when nothing is recognized. */
export function parseUserAgent(ua: string): string {
  // Order matters: Edge and Opera also say Chrome, Chrome also says Safari.
  const browsers: [string, RegExp][] = [
    ["Edge", /Edg(?:e|A|iOS)?\/(\d+)/],
    ["Opera", /OPR\/(\d+)/],
    ["Firefox", /(?:Firefox|FxiOS)\/(\d+)/],
    ["Chrome", /(?:Chrome|CriOS)\/(\d+)/],
    ["Safari", /Version\/(\d+)[\d.]* (?:Mobile\/\S+ )?Safari/],
    ["curl", /^curl\/(\d+)/],
  ];
  const oses: [string, RegExp][] = [
    ["iOS", /iPhone|iPad|iPod/],
    ["Android", /Android/],
    ["Windows", /Windows/],
    ["macOS", /Mac OS X|Macintosh/],
    ["Linux", /Linux/],
  ];
  const b = browsers.map(([n, re]) => [n, ua.match(re)] as const).find(([, m]) => m);
  const os = oses.find(([, re]) => re.test(ua))?.[0];
  const browser = b ? `${b[0]} ${b[1]![1]}` : "";
  if (browser && os) return `${browser} on ${os}`;
  return browser || os || "";
}
