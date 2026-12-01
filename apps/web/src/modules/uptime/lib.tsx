// SPDX-License-Identifier: AGPL-3.0-only

import { type CSSProperties, useEffect, useRef, useState } from "react";
import { Badge } from "@a31labs/rax/badge";
import { Combobox } from "@a31labs/rax/combobox";
import { Field } from "@a31labs/rax/field";
import { Tracker } from "@a31labs/rax/tracker";
import { orgPath, projectPath, withQuery } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
export { ProjectField, useDefaultProject } from "@/kernel/project-field";
import type { Beat, Day, Monitor, MonitorType, PublicStatus, Tag } from "./types";
export { LoadError, useApi } from "@/kernel/data";
export { useParam } from "@/kernel/url-state";

type Params = Record<string, string | number | null | undefined | false>;

/**
 * Paths of the Uptime module. Product views are org-wide: `api` calls /api/v1/orgs/{org}/uptime
 * and `href` builds /:org/uptime links, both with the selected project as `?project=` filter (none
 * = all projects). `projectApi` is the per-project settings API (alert rule, nav `project` pages).
 */
export function useUptime() {
  const { org, project, can, canIn } = useTenant();
  const apiBase = `${orgPath(org.slug)}/uptime`;
  return {
    org,
    project,
    can,
    /** For actions on one monitor, window or page of a known project (unfiltered views). */
    canIn,
    api: (path: string, params: Params = {}) => withQuery(`${apiBase}${path}`, { ...params, project: project?.slug }),
    /** API path without the project filter, for writes on one entity (the server scopes it). */
    apiBase,
    projectApi: project ? `${projectPath(org.slug, project.slug)}/uptime` : null,
    href: (path: string, params: Params = {}) => withQuery(`/${org.slug}/uptime${path}`, { ...params, project: project?.slug }),
  };
}

/** Reloads every `ms` while the page is visible (live monitor status). */
export function usePoll(reload: () => void, ms = 15000) {
  const latest = useRef(reload);
  useEffect(() => {
    latest.current = reload;
  });
  useEffect(() => {
    const t = setInterval(() => {
      if (document.visibilityState === "visible") latest.current();
    }, ms);
    return () => clearInterval(t);
  }, [ms]);
}

export const TYPE_LABEL: Record<MonitorType, string> = {
  http: "HTTP(S)",
  change: "Content change",
  tcp: "TCP port",
  ping: "Ping",
  dns: "DNS",
  tls: "TLS certificate",
  grpc: "gRPC health",
  websocket: "WebSocket",
  smtp: "SMTP",
  postgres: "PostgreSQL",
  mysql: "MySQL / MariaDB",
  redis: "Redis",
  heartbeat: "Heartbeat / push",
  group: "Group",
};
export const TYPES = Object.keys(TYPE_LABEL) as MonitorType[];

type Tone = "ok" | "danger" | "warn" | "idle" | "info";
const STATUS: Record<string, { tone: Tone; label: string }> = {
  up: { tone: "ok", label: "Up" },
  down: { tone: "danger", label: "Down" },
  degraded: { tone: "warn", label: "Degraded" },
  pending: { tone: "idle", label: "Pending" },
  paused: { tone: "idle", label: "Paused" },
  maintenance: { tone: "info", label: "Maintenance" },
};

/** The status a person cares about: paused wins, then the check status. */
export const shownStatus = (m: Pick<Monitor, "paused" | "status">) => (m.paused ? "paused" : m.status);

export function StatusBadge({ status }: { status: string | PublicStatus }) {
  const s = STATUS[status] ?? { tone: "idle" as Tone, label: status };
  return <Badge tone={s.tone}>{s.label}</Badge>;
}

export const fmtPct = (v: number | null | undefined) => (v === null || v === undefined ? "–" : `${v.toFixed(2)}%`);
export const fmtMs = (v: number | null | undefined) => (v === null || v === undefined ? "–" : `${v.toLocaleString()} ms`);

export function fmtDuration(seconds: number) {
  if (seconds < 60) return `${seconds}s`;
  const m = Math.floor(seconds / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ${m % 60}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}

export const fmtInterval = (s: number) => (s % 3600 === 0 ? `${s / 3600}h` : s % 60 === 0 ? `${s / 60}m` : `${s}s`);

const barClass = (u: number | null) =>
  u === null ? "bg-surface-3" : u >= 99.9 ? "bg-ok" : u >= 99 ? "bg-ok opacity-50" : u >= 95 ? "bg-warn" : "bg-danger";

/**
 * Daily uptime as thin bars (oldest left). Colour is backed by a text summary (aria-label) and a
 * title per day, so it is never the only carrier. A tap anywhere along the bar (touch has no hover,
 * and one day is a few pixels wide on a phone) or the arrow keys pick a day, named below.
 */
export function UptimeBars({ days, label, height = 28 }: { days: Pick<Day, "day" | "uptime">[]; label: string; height?: number }) {
  const [picked, setPicked] = useState<number | null>(null);
  const known = days.filter((d) => d.uptime !== null);
  const bad = known.filter((d) => (d.uptime ?? 100) < 99.9).length;
  const summary = `${label}: ${known.length} of ${days.length} days with checks${bad ? `, ${bad} below 99.9%` : ", all at or above 99.9%"}`;
  const dayText = (d: Pick<Day, "day" | "uptime">) => `${d.day}: ${d.uptime === null ? "no data" : fmtPct(d.uptime)}`;
  const day = picked === null ? undefined : days[picked];
  const pick = (i: number) => setPicked(Math.max(0, Math.min(days.length - 1, i)));
  const keys: Record<string, (i: number) => number> = {
    ArrowLeft: (i) => i - 1,
    ArrowRight: (i) => i + 1,
    Home: () => 0,
    End: () => days.length - 1,
  };
  return (
    <div className="flex w-full min-w-0 flex-col gap-1">
      <div
        role="slider"
        tabIndex={days.length ? 0 : -1}
        aria-label={summary}
        aria-valuemin={0}
        aria-valuemax={Math.max(0, days.length - 1)}
        aria-valuenow={picked ?? days.length - 1}
        aria-valuetext={day ? dayText(day) : undefined}
        className="flex w-full min-w-0 cursor-pointer touch-pan-y items-stretch gap-px"
        style={{ height }}
        onPointerDown={(e) => {
          const r = e.currentTarget.getBoundingClientRect();
          if (r.width > 0) pick(Math.floor(((e.clientX - r.left) / r.width) * days.length));
        }}
        onKeyDown={(e) => {
          const k = keys[e.key];
          if (!k || !days.length) return;
          e.preventDefault();
          pick(k(picked ?? days.length));
        }}
      >
        {days.map((d, i) => (
          <span key={d.day} title={dayText(d)} className={`min-w-0 flex-1 rounded-[2px] ${barClass(d.uptime)} ${i === picked ? "outline-2 outline-ink" : ""}`} />
        ))}
      </div>
      {day && (
        <p className="m-0 text-xs text-ink-2" aria-live="polite">
          {dayText(day)}
        </p>
      )}
    </div>
  );
}

export { textLink } from "@/kernel/entity-link";

// URL values go into API paths: accept only their real shape.
export const validId = (s: string | undefined) => (s && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(s) ? s : null);

const BEAT_TONE = { up: "ok", degraded: "warn", down: "danger", pending: "idle" } as const;
// One formatter for every beat of every bar (toLocaleString with options builds one per call).
const beatTimeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "short", timeStyle: "medium" });
const fmtTime = (t: string) => beatTimeFmt.format(new Date(t));

/**
 * The last checks as a rax Tracker (oldest left, Uptime Kuma's heartbeat bar), padded on the left to
 * `slots`. Each segment has a tooltip with time, latency and message; the whole bar a text summary.
 */
export function HeartbeatBar({ beats, slots = 50, label, height = 24 }: { beats: Beat[]; slots?: number; label: string; height?: number }) {
  const shown = beats.slice(-slots);
  const down = shown.filter((b) => b.s === "down").length;
  const degraded = shown.filter((b) => b.s === "degraded").length;
  return (
    <Tracker
      label={`${label}: last ${shown.length} checks, ${down} down, ${degraded} degraded`}
      slots={slots}
      height={height}
      // Gap shrink for many segments: remove with rax > 0.8.1 (it sets this itself).
      style={{ "--rax-tracker-n": slots } as CSSProperties}
      items={shown.map((b) => ({
        key: b.t,
        tone: BEAT_TONE[b.s] ?? "idle",
        label: `${fmtTime(b.t)} · ${b.s}${b.ms !== null ? ` · ${b.ms} ms` : ""}${b.msg ? ` · ${b.msg}` : ""}`,
      }))}
    />
  );
}

/** A tag as a small coloured pill; the colour is decoration next to the name (never alone). */
export function TagPill({ tag, onClick }: { tag: Tag; onClick?: () => void }) {
  const badge = (
    <Badge tone="neutral" className="max-w-40">
      <span aria-hidden className="inline-block size-2 shrink-0 rounded-full" style={{ background: tag.color }} />
      <span className="truncate">{tag.name}</span>
    </Badge>
  );
  // ponytail: rax Badge has no clickable form; the button only adds the filter action around it.
  return onClick ? (
    <button type="button" className="cursor-pointer rounded-badge border-0 bg-transparent p-0" onClick={onClick} title={`Filter by tag ${tag.name}`}>
      {badge}
    </button>
  ) : (
    badge
  );
}

/** Days until a certificate expires, as a badge (warn under 14 days, danger when expired). */
export function CertBadge({ expires }: { expires: string | null }) {
  const [now] = useState(Date.now);
  if (!expires) return null;
  const days = Math.floor((new Date(expires).getTime() - now) / 86400000);
  return (
    <Badge tone={days < 0 ? "danger" : days < 14 ? "warn" : "neutral"}>
      {days < 0 ? "Cert expired" : `Cert ${days}d`}
    </Badge>
  );
}


// The browser's IANA zones (the server's Go zone database knows them too), UTC first.
const TIMEZONES = (() => {
  try {
    return ["UTC", ...Intl.supportedValuesOf("timeZone").filter((z) => z !== "UTC")];
  } catch {
    return ["UTC"];
  }
})();

/** A time zone picker for cron schedules (heartbeats, maintenance windows). */
export function TimezoneField({ value, onChange, error, hint }: { value: string; onChange: (v: string) => void; error?: string; hint?: string }) {
  const zones = value && !TIMEZONES.includes(value) ? [value, ...TIMEZONES] : TIMEZONES;
  return (
    <Field label="Time zone" hint={hint} error={error}>
      <Combobox value={value} onValueChange={onChange} items={zones.map((z) => ({ value: z, label: z }))} placeholder="Europe/Vienna" />
    </Field>
  );
}
