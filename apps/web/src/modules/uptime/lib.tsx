import { useEffect, useState } from "react";
import { Badge } from "@a31labs/rax/badge";
import { Field } from "@a31labs/rax/field";
import { Select } from "@a31labs/rax/select";
import { api, ApiError, orgPath, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import type { Beat, Day, Monitor, MonitorType, PublicStatus, Tag } from "./types";

type Params = Record<string, string | number | null | undefined | false>;

const withQuery = (path: string, params: Params = {}) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== null && v !== undefined && v !== false && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s ? `${path}?${s}` : path;
};

/**
 * Paths of the Uptime module. Product views are org-wide: `api` calls /api/v1/orgs/{org}/uptime
 * and `href` builds /:org/uptime links, both with the selected project as `?project=` filter (none
 * = all projects). `projectApi` is the per-project settings API (alert rule, nav `project` pages).
 */
export function useUptime() {
  const { org, project, can } = useTenant();
  const apiBase = `${orgPath(org.slug)}/uptime`;
  return {
    org,
    project,
    can,
    api: (path: string, params: Params = {}) => withQuery(`${apiBase}${path}`, { ...params, project: project?.slug }),
    /** API path without the project filter, for writes on one entity (the server scopes it). */
    apiBase,
    projectApi: project ? `${projectPath(org.slug, project.slug)}/uptime` : null,
    href: (path: string, params: Params = {}) => withQuery(`/${org.slug}/uptime${path}`, { ...params, project: project?.slug }),
  };
}

// ponytail: copy of errors/lib useApi (modules must not import each other); proposed as a kernel hook.
/** GET path (null = skip). Keeps the last data while reloading. */
export function useApi<T>(path: string | null) {
  const [state, setState] = useState<{ key: string; data?: T; error?: Error }>();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!path) return;
    const ac = new AbortController();
    const key = path;
    api<T>(path, { signal: ac.signal }).then(
      (data) => setState({ key, data }),
      (error: Error) => {
        if (!ac.signal.aborted) setState({ key, error });
      },
    );
    return () => ac.abort();
  }, [path, n]);
  const current = state?.key === path ? state : undefined;
  return {
    data: current?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload: () => setN((x) => x + 1),
  };
}

/** Reloads every `ms` while the page is visible (live monitor status). */
export function usePoll(reload: () => void, ms = 15000) {
  useEffect(() => {
    const t = setInterval(() => {
      if (document.visibilityState === "visible") reload();
    }, ms);
    return () => clearInterval(t);
  });
}

export const TYPE_LABEL: Record<MonitorType, string> = {
  http: "HTTP(S)",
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

export const fmtPct = (v: number | null | undefined) => (v === null || v === undefined ? "–" : `${v >= 99.995 ? "100" : v.toFixed(2)}%`);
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
  u === null ? "bg-surface-3" : u >= 99.9 ? "bg-ok" : u >= 99 ? "bg-ok opacity-70" : u >= 95 ? "bg-warn" : "bg-danger";

/**
 * Daily uptime as thin bars (oldest left). Colour is backed by a text summary (aria-label) and a
 * title per day, so it is never the only carrier.
 */
export function UptimeBars({ days, label, height = 28 }: { days: Pick<Day, "day" | "uptime">[]; label: string; height?: number }) {
  const known = days.filter((d) => d.uptime !== null);
  const bad = known.filter((d) => (d.uptime ?? 100) < 99.9).length;
  const summary = `${label}: ${known.length} of ${days.length} days with checks${bad ? `, ${bad} below 99.9%` : ", all at or above 99.9%"}`;
  return (
    <div role="img" aria-label={summary} className="flex w-full min-w-0 items-stretch gap-px" style={{ height }}>
      {days.map((d) => (
        <span key={d.day} title={`${d.day}: ${d.uptime === null ? "no data" : fmtPct(d.uptime)}`} className={`min-w-0 flex-1 rounded-[2px] ${barClass(d.uptime)}`} />
      ))}
    </div>
  );
}

/** rax button look for router links (navigation must stay a link). */
export const linkButton = { primary: "rax-btn rax-btn--primary", secondary: "rax-btn rax-btn--secondary", ghostSm: "rax-btn rax-btn--ghost rax-btn--sm" };
export const textLink = "text-accent-text underline underline-offset-2";

/** The message of a failed request, preferring the server's per-field message for `field`. */
export const errorText = (err: Error | undefined | null, field?: string) => (field && err instanceof ApiError && err.fields[field]) || err?.message;

// URL values go into API paths: accept only their real shape.
export const validId = (s: string | undefined) => (s && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(s) ? s : null);

const beatClass = (s: Beat["s"] | null) => (s === "up" ? "bg-ok" : s === "degraded" ? "bg-warn" : s === "down" ? "bg-danger" : "bg-surface-3");
const fmtTime = (t: string) => new Date(t).toLocaleString(undefined, { dateStyle: "short", timeStyle: "medium" });

/**
 * The last checks as small bars (oldest left, Uptime Kuma's heartbeat bar), padded on the left to
 * `slots`. Each bar has a title with time, latency and message; the whole bar a text summary.
 */
export function HeartbeatBar({ beats, slots = 50, label, height = 24, onSelect }: { beats: Beat[]; slots?: number; label: string; height?: number; onSelect?: (b: Beat) => void }) {
  const shown = beats.slice(-slots);
  const pad = Math.max(0, slots - shown.length);
  const down = shown.filter((b) => b.s === "down").length;
  const degraded = shown.filter((b) => b.s === "degraded").length;
  const summary = `${label}: last ${shown.length} checks, ${down} down, ${degraded} degraded`;
  return (
    <div role="img" aria-label={summary} className="flex w-full min-w-0 items-stretch gap-[2px]" style={{ height }}>
      {Array.from({ length: pad }, (_, i) => (
        <span key={`p${i}`} className="min-w-0 flex-1 rounded-[2px] bg-surface-3 opacity-50" />
      ))}
      {shown.map((b) => (
        <span
          key={b.t}
          data-status={b.s}
          title={`${fmtTime(b.t)} · ${b.s}${b.ms !== null ? ` · ${b.ms} ms` : ""}${b.msg ? ` · ${b.msg}` : ""}`}
          onClick={onSelect && (() => onSelect(b))}
          className={`min-w-0 flex-1 rounded-[2px] ${beatClass(b.s)}${onSelect ? " cursor-pointer" : ""}`}
        />
      ))}
    </div>
  );
}

/** A tag as a small coloured pill; the colour is decoration next to the name (never alone). */
export function TagPill({ tag, onClick }: { tag: Tag; onClick?: () => void }) {
  const cls = "inline-flex max-w-40 items-center gap-1 rounded-badge border border-line-strong px-1.5 text-sm leading-5 text-ink-2";
  const inner = (
    <>
      <span aria-hidden className="inline-block size-2 shrink-0 rounded-full" style={{ background: tag.color }} />
      <span className="truncate">{tag.name}</span>
    </>
  );
  return onClick ? (
    <button type="button" className={`${cls} hover:bg-surface-2`} onClick={onClick} title={`Filter by tag ${tag.name}`}>
      {inner}
    </button>
  ) : (
    <span className={cls}>{inner}</span>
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

/**
 * The project a new entity goes to: a select of the projects where the user holds `permission`
 * (the shell's list), or nothing when the project filter already decides it.
 */
export function ProjectField({ value, onChange, permission, error }: { value: string; onChange: (slug: string) => void; permission: string; error?: string }) {
  const { project, projectsWith } = useTenant();
  if (project) return error ? <p className="m-0 text-sm text-danger-ink">Project: {error}</p> : null;
  const items = (projectsWith?.(permission) ?? []).map((p) => ({ value: p.slug, label: p.name }));
  return (
    <Field label="Project" hint="Where it belongs; who can see and manage it follows the project's permissions." error={error}>
      <Select value={value} onValueChange={(v) => onChange(v ?? "")} items={items} placeholder="Choose a project" />
    </Field>
  );
}

/** The single project the user can pick from, as the default for ProjectField. */
export function useDefaultProject(permission: string) {
  const { project, projectsWith } = useTenant();
  const list = projectsWith?.(permission) ?? [];
  return project?.slug ?? (list.length === 1 ? list[0]!.slug : "");
}
