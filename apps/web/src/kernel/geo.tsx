// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { api } from "./api";

export type GeoSource = { name: string; url: string };
/** GET /api/v1/geoip?ip=: what the server's geolocation database says about a public IP. */
export type GeoLocation = { ip?: string; country?: string; countryCode?: string; region?: string; city?: string; asn?: number; asOrg?: string };
/** The server's clientinfo.Info as modules return it for a client event: the geolocation plus what the user agent says. */
export type ClientInfo = GeoLocation & {
  browser?: string;
  browserVersion?: string;
  os?: string;
  osVersion?: string;
  deviceType?: string;
  deviceBrand?: string;
  deviceModel?: string;
};

// ponytail: one request per page load; the configured database changes only with a restart.
let sources: Promise<GeoSource[]> | undefined;
const loadSources = () => (sources ??= api<{ sources: GeoSource[] }>("/api/v1/geoip").then((r) => r.sources, () => []));

/** Looks up a public IP in the server's geolocation database (empty fields without one). */
/** "AT" -> the flag emoji (regional indicator symbols); "" for anything but two letters. */
export const countryFlag = (code?: string) =>
  code && /^[A-Za-z]{2}$/.test(code) ? String.fromCodePoint(...[...code.toUpperCase()].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65)) : "";

export const geoLookup =(ip: string, signal?: AbortSignal) =>
  api<{ location: GeoLocation }>(`/api/v1/geoip?ip=${encodeURIComponent(ip)}`, { signal }).then((r) => r.location);

/**
 * The credit the geolocation data's license asks for ("IP geolocation by DB-IP"), shown wherever
 * geo data is displayed. Renders nothing when the server has no database.
 */
export function GeoAttribution({ className = "m-0 text-sm text-ink-2" }: { className?: string }) {
  const [list, setList] = useState<GeoSource[]>([]);
  useEffect(() => {
    let live = true;
    void loadSources().then((s) => live && setList(s));
    return () => {
      live = false;
    };
  }, []);
  if (!list.length) return null;
  return (
    <p className={className}>
      IP geolocation by{" "}
      {list.map((s, i) => (
        <span key={s.name}>
          {i > 0 && ", "}
          {s.url ? (
            <a href={s.url} target="_blank" rel="noopener noreferrer" className="underline underline-offset-2">
              {s.name}
            </a>
          ) : (
            s.name
          )}
        </span>
      ))}
    </p>
  );
}
