// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Plus, Radio, Send, Trash2 } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { numOrNull, numText } from "@/kernel/format";
import { NumberInput } from "@a31labs/rax/number-input";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Dialog } from "@a31labs/rax/dialog";
import { ChipGroup } from "@a31labs/rax/chip-group";
import { Field, FieldGroup, useBlurValidation } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { TagInput } from "@a31labs/rax/tag-input";
import { Textarea } from "@a31labs/rax/textarea";
import { useLeaveGuard, useUnsaved } from "@/kernel/unsaved";
import { api, ApiError } from "@/kernel/api";
import { ChannelPicker, useChannels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";
import { fmtDateTime } from "@/kernel/format";
import { DurationField, fmtDuration } from "@/kernel/duration-field";
import { fmtMs, ProjectField, StatusBadge, textLink, TimezoneField, TYPE_LABEL, TYPES, useApi, useDefaultProject, useUptime, validId } from "./lib";
import { DAYS, fromCron, toCron, type Repeat } from "./maintenance";
import type { CheckResult, Monitor, MonitorConfig, MonitorType, Tag } from "./types";

const TYPE_HELP: Record<MonitorType, string> = {
  http: "Status code, keyword, JSON value and response time of a URL.",
  tcp: "A TCP port accepts connections.",
  ping: "ICMP echo: the host answers pings.",
  dns: "A record resolves (optionally with your resolver) to an expected value.",
  tls: "A certificate is valid, matches the host and is not about to expire.",
  grpc: "The standard gRPC health check reports SERVING.",
  websocket: "A WebSocket endpoint accepts the upgrade.",
  smtp: "A mail server greets, says EHLO and offers TLS.",
  postgres: "Connect and run SELECT 1 (read-only).",
  mysql: "Connect, authenticate and ping.",
  redis: "Connect, authenticate and PING.",
  change: "A web page or a file at a URL changes (with a diff of what changed).",
  heartbeat: "A cron job, worker or health check pushes to a URL (like Healthchecks.io); a missed push is an incident.",
  group: "Shows the worst status of the monitors in it.",
};
const METHODS = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"].map((m) => ({ value: m, label: m }));
const RECORDS = ["A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV"].map((m) => ({
  value: m,
  label: m,
}));
const OPS = ["==", "!=", "<", "<=", ">", ">=", "contains"].map((m) => ({
  value: m,
  label: m,
}));
const CONN_EXAMPLE: Partial<Record<MonitorType, string>> = {
  postgres: "postgres://monitor:password@db.example.com:5432/app?sslmode=require",
  mysql: "mysql://monitor:password@db.example.com:3306/app?tls=true",
  redis: "rediss://:password@cache.example.com:6379",
};

/** Create (/monitors/new[?type=][&clone=id]) or edit (/monitors/:id/edit) a monitor. */
export function MonitorFormPage() {
  const id = validId(useParams().id);
  const [params] = useSearchParams();
  const clone = validId(params.get("clone") ?? undefined);
  const u = useUptime();
  const src = id ?? clone;
  const res = useApi<{ monitor: Monitor }>(src && u.api(`/monitors/${src}`));
  if (src && !res.data)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Radio />} title={id ? "Edit monitor" : "Clone monitor"} />
        {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      </div>
    );
  return <MonitorForm key={src ?? "new"} monitor={id ? res.data!.monitor : null} cloneOf={clone ? res.data!.monitor : null} />;
}

type Header = { name: string; value: string; set?: boolean };
const num = (s: string) => (s.trim() === "" ? 0 : Number(s));
const str = (n: number | undefined) => (n ? String(n) : "");

/** Which config fields a type shows (the rest are not sent). */
export const fieldsFor = (t: MonitorType) => ({
  url: t === "http" || t === "websocket" || t === "change",
  http: t === "http",
  request: t === "http" || t === "change",
  hostPort: ["tcp", "tls", "grpc", "smtp"].includes(t),
  host: ["tcp", "tls", "grpc", "smtp", "ping", "dns"].includes(t),
  conn: ["postgres", "mysql", "redis"].includes(t),
  certs: ["http", "change", "websocket", "tls", "grpc", "smtp", "redis"].includes(t),
  checks: t !== "heartbeat" && t !== "group",
  headers: t === "http" || t === "websocket" || t === "change",
  ipFamily: !["heartbeat", "group", "dns", "postgres", "mysql", "redis"].includes(t),
});

/** The collapsed form section that shows a server field error. */
const SECTION_FIELDS: Record<string, string[]> = {
  schedule: ["interval", "timeout", "retries", "retryInterval", "resendEvery", "config.maxResponseMs"],
  connection: [
    "config.ipFamily",
    "config.warnDays",
    "config.userAgent",
    "config.maxRedirects",
    "config.authMethod",
    "config.basicUser",
    "config.basicPass",
    "config.bearerToken",
    "config.clientCert",
    "config.clientKey",
    "config.headers",
  ],
  notifications: ["notifyMode", "channelIds"],
  details: ["description", "parentId", "tags"],
};
export const sectionsWithErrors = (keys: string[]) =>
  Object.entries(SECTION_FIELDS)
    .filter(([, fields]) => keys.some((k) => fields.some((f) => k === f || k.startsWith(`${f}.`))))
    .map(([s]) => s);
const NOTIFY_LABEL: Record<Monitor["notifyMode"], string> = {
  default: "default channels",
  add: "default channels plus own",
  only: "own channels only",
  none: "muted",
};

const NEW_GROUP = "+new";

/** Creates a group monitor in the form's project from the Group select. */
function NewGroupDialog({ apiBase, project, onClose, onCreated }: { apiBase: string; project: string; onClose: () => void; onCreated: (g: Monitor) => void }) {
  const [name, setName] = useState("");
  const act = useAction();
  const create = (ev: FormEvent) => {
    ev.preventDefault();
    ev.stopPropagation(); // the dialog is portalled, but React still bubbles submit to the monitor form
    void act.run(async () => {
      const r = await api<{ monitor: Monitor }>(`${apiBase}/monitors`, { method: "POST", body: { project, name, type: "group", config: {}, notifyMode: "default" } });
      onCreated(r.monitor);
    });
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="New group"
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" type="submit" form="new-group" loading={act.busy}>
            Create group
          </Button>
        </>
      }
    >
      <form id="new-group" onSubmit={create} noValidate className="flex flex-col gap-4">
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        <Field label="Name" error={act.field("name")}>
          <Input value={name} onChange={(e) => setName(e.target.value)} autoFocus maxLength={200} />
        </Field>
      </form>
    </Dialog>
  );
}

function MonitorForm({ monitor, cloneOf }: { monitor: Monitor | null; cloneOf: Monitor | null }) {
  const u = useUptime();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const base = monitor ?? cloneOf;
  const initialType = (base?.type ?? (TYPES.includes(params.get("type") as MonitorType) ? params.get("type") : "http")) as MonitorType;
  const [type, setType] = useState<MonitorType>(initialType);
  const defaultProject = useDefaultProject("uptime.monitors.manage");
  const [project, setProject] = useState(cloneOf?.project ?? defaultProject);
  const [name, setName] = useState(cloneOf ? `${cloneOf.name} (copy)` : (monitor?.name ?? ""));
  const [description, setDescription] = useState(base?.description ?? "");
  const [parentId, setParentId] = useState(base?.parentId ?? "");
  const [tags, setTags] = useState<string[]>(base?.tags.map((t) => t.name) ?? []);
  const [interval, setIntervalS] = useState(String(base?.interval || (initialType === "heartbeat" ? 3600 : 60)));
  const [timeout, setTimeoutS] = useState(String(base?.timeout ?? 10));
  const [retries, setRetries] = useState(String(base?.retries ?? 0));
  const [retryInterval, setRetryInterval] = useState(str(base?.retryInterval));
  const [resendEvery, setResendEvery] = useState(str(base?.resendEvery));
  const [upsideDown, setUpsideDown] = useState(!!base?.upsideDown);
  const [notifyMode, setNotifyMode] = useState<Monitor["notifyMode"]>(base?.notifyMode ?? "default");
  const [channelIds, setChannelIds] = useState<string[]>(base?.channelIds ?? []);
  const [c, setCfg] = useState<MonitorConfig>(() => ({
    method: "GET",
    followRedirects: !base,
    recordType: "A",
    graceSeconds: base ? 0 : 300, // the server leaves out a 0
    cron: "0 3 * * *",
    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone ?? "UTC",
    ...(base?.config ?? {}),
  }));
  const set = <K extends keyof MonitorConfig>(k: K, v: MonitorConfig[K]) => setCfg((x) => ({ ...x, [k]: v }));
  const [headers, setHeaders] = useState<Header[]>(base?.headers.map((h) => ({ name: h.name, value: "", set: true })) ?? []);
  const [schedule, setSchedule] = useState(base?.config.cron ? "cron" : "interval");
  const act = useAction();
  const busy = act.running;
  const [test, setTest] = useState<CheckResult | null>(null);
  const [sections, setSections] = useState<string[]>([]);
  const monitors = useApi<{ monitors: Monitor[] }>(u.api("/monitors", { type: "group" }));
  const knownTags = useApi<{ tags: Tag[] }>(u.api("/tags"));
  const channels = useChannels();
  const guard = useLeaveGuard(useUnsaved({ type, project, name, description, parentId, tags, interval, timeout, retries, retryInterval, resendEvery, upsideDown, notifyMode, channelIds, c, headers, schedule }));
  const fs = fieldsFor(type);
  const secrets = base?.secrets ?? {};

  const nameCheck = useBlurValidation(name, (v) => (v.trim() ? undefined : "is required"));
  const urlCheck = useBlurValidation(c.url ?? "", (v) =>
    !fs.url
      ? undefined
      : !v.trim()
        ? "is required"
        : type === "websocket"
          ? /^wss?:\/\/./.test(v)
            ? undefined
            : "must start with ws:// or wss://"
          : /^https?:\/\/./.test(v)
            ? undefined
            : "must start with http:// or https://",
  );
  const hostCheck = useBlurValidation(c.host ?? "", (v) => (fs.host && !v.trim() ? "is required" : undefined));
  const sf = act.fields;
  const f = (k: string, local?: string) => sf[k] ?? local;
  const general = act.message;
  const groupProject = monitor?.project ?? project;
  const [newGroup, setNewGroup] = useState(false);
  const [addedGroups, setAddedGroups] = useState<Monitor[]>([]);
  const groups = [...(monitors.data?.monitors ?? []), ...addedGroups].filter((m) => m.id !== monitor?.id && (!groupProject || m.project === groupProject));
  const tagColor = (n: string) => knownTags.data?.tags.find((t) => t.name === n)?.color;

  const input = () => {
    const config: MonitorConfig = {};
    const pick = (...keys: (keyof MonitorConfig)[]) => keys.forEach((k) => c[k] !== undefined && Object.assign(config, { [k]: c[k] }));
    if (fs.checks) pick("maxResponseMs");
    if (fs.ipFamily) pick("ipFamily");
    if (fs.certs) pick("warnDays", "ignoreTls");
    if (fs.url) pick("url", "userAgent");
    if (fs.headers) config.headers = headers.filter((h) => h.name.trim()).map((h) => ({ name: h.name.trim(), value: h.value }));
    if (fs.http) {
      pick("method", "statusCodes", "keyword", "keywordAbsent", "keywordIgnoreCase", "jsonPath", "jsonOp", "jsonExpected");
      config.body = c.method === "GET" || c.method === "HEAD" ? "" : c.body;
    }
    if (fs.request) {
      pick("followRedirects", "maxRedirects", "authMethod", "clientCert", "clientKey");
      if (c.authMethod === "basic") pick("basicUser", "basicPass");
      if (c.authMethod === "bearer") pick("bearerToken");
    }
    if (type === "change") pick("jsonPath", "ignore");
    if (fs.host) pick("host");
    if (fs.hostPort) pick("port");
    if (type === "ping") pick("count");
    if (type === "dns") pick("recordType", "expected", "resolver");
    if (type === "grpc") pick("service", "tls");
    if (type === "smtp") pick("security");
    if (fs.conn) pick("connectionString");
    if (type === "mysql") pick("allowInsecureAuth");
    if (type === "heartbeat")
      Object.assign(config, {
        graceSeconds: c.graceSeconds ?? 0,
        ...(schedule === "cron" && { cron: c.cron, timezone: c.timezone }),
      });
    return {
      ...(!monitor && { project, ...(cloneOf && { cloneFrom: cloneOf.id }) }),
      name,
      description,
      type,
      config,
      parentId: parentId || null,
      tags: tags.map((t) => ({ name: t, color: tagColor(t) ?? "" })),
      interval: type === "heartbeat" && schedule === "cron" ? 0 : num(interval),
      timeout: num(timeout),
      retries: num(retries),
      retryInterval: num(retryInterval),
      resendEvery: num(resendEvery),
      upsideDown,
      notifyMode,
      channelIds: notifyMode === "add" || notifyMode === "only" ? channelIds : [],
    };
  };

  // Like act.run, but opens the collapsed sections that hold a field error.
  const run = (fn: () => Promise<void>, key: "save" | "test") =>
    act.run(async () => {
      try {
        await fn();
      } catch (err) {
        const open = sectionsWithErrors(err instanceof ApiError ? Object.keys(err.fields) : []);
        if (open.length) setSections((s) => [...new Set([...s, ...open])]);
        throw err;
      }
    }, key);

  const save = (ev: FormEvent) => {
    ev.preventDefault();
    void run(async () => {
      const r = await api<{ monitor: Monitor }>(monitor ? `${u.apiBase}/monitors/${monitor.id}` : `${u.apiBase}/monitors`, { method: monitor ? "PUT" : "POST", body: input() });
      // A new monitor goes back to the list, an edited one or a new heartbeat (its push URL) to its page.
      guard.leave(() => navigate(u.href(monitor || r.monitor.type === "heartbeat" ? `/monitors/${r.monitor.id}` : "")));
    }, "save");
  };

  const runTest = () => {
    setTest(null);
    return run(async () => {
      const r = await api<{ result: CheckResult }>(`${u.apiBase}/monitors/test`, {
        method: "POST",
        body: { ...input(), ...(monitor && { id: monitor.id }) },
      });
      setTest(r.result);
    }, "test");
  };

  const title = monitor ? `Edit ${monitor.name}` : cloneOf ? `Clone ${cloneOf.name}` : "New monitor";
  const back = monitor ? u.href(`/monitors/${monitor.id}`) : u.href("");
  const groupName = groups.find((g) => g.id === parentId)?.name;
  const connectionSummary = [
    fs.request && c.authMethod && `${c.authMethod} auth`,
    fs.headers && headers.length > 0 && `${headers.length} ${headers.length === 1 ? "header" : "headers"}`,
    fs.request && c.clientCert && "client certificate",
    fs.ipFamily && c.ipFamily && `IPv${c.ipFamily} only`,
    fs.certs && c.ignoreTls && "TLS errors ignored",
    fs.certs && c.warnDays && `certificate warning at ${c.warnDays} days`,
  ]
    .filter(Boolean)
    .join(", ");
  const detailsSummary = [groupName && `in ${groupName}`, tags.length > 0 && tags.join(", "), description && "described"].filter(Boolean).join(", ");
  const secretHint = (k: keyof Monitor["secrets"]) => (secrets[k] ? "Saved, leave empty to keep (only for the same destination)" : "");

  return (
    <div className="flex max-w-3xl min-w-0 flex-col gap-6">
      {guard.dialog}
      <PageHeader icon={<Radio />} title={title} breadcrumbs={[{ label: "Monitors", href: u.href("") }, { label: title }]} />
      <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
        <Panel title="General">
          <div className="flex flex-col gap-5">
            {!monitor && !cloneOf && (
              <Field label="Type" hint={TYPE_HELP[type]}>
                <Select value={type} onValueChange={(v) => setType(v as MonitorType)} items={TYPES.map((t) => ({ value: t, label: TYPE_LABEL[t] }))} />
              </Field>
            )}
            {!monitor && <ProjectField value={project} onChange={(p) => (setProject(p), p !== project && setParentId(""))} permission="uptime.monitors.manage" error={sf.project} />}
            <Field label="Name" error={f("name", nameCheck.error)}>
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                onBlur={nameCheck.onBlur}
                maxLength={100}
                placeholder={type === "heartbeat" ? "Nightly backup" : type === "change" ? "Pricing page" : "API health"}
              />
            </Field>
          </div>
        </Panel>

        {type !== "group" && (
          <Panel title={`${TYPE_LABEL[type]} options`} description={TYPE_HELP[type]}>
            <div className="flex flex-col gap-5">
              {fs.url && (
                <Field label="URL" hint="Private addresses need PULSEWARD_UPTIME_ALLOW_PRIVATE on this instance." error={f("config.url", urlCheck.error)}>
                  <Input
                    type="url"
                    mono
                    value={c.url ?? ""}
                    onChange={(e) => set("url", e.target.value)}
                    onBlur={urlCheck.onBlur}
                    placeholder={type === "websocket" ? "wss://example.com/socket" : type === "change" ? "https://example.com/pricing" : "https://example.com/health"}
                  />
                </Field>
              )}
              {type === "change" && (
                <>
                  <Field label="Ignore" hint="Regular expressions removed before comparing, e.g. timestamps or tokens that change on every load. Enter adds one." error={sf["config.ignore"]}>
                    <TagInput value={c.ignore ?? []} onValueChange={(v) => set("ignore", v)} mono max={10} placeholder={c.ignore?.length ? "" : "\\d{2}:\\d{2}:\\d{2}"} />
                  </Field>
                  <Field label="JSON path" hint="Optional: compare only this value of a JSON response, e.g. data.version." error={sf["config.jsonPath"]}>
                    <Input mono value={c.jsonPath ?? ""} onChange={(e) => set("jsonPath", e.target.value)} />
                  </Field>
                  <p className="m-0 text-sm text-ink-2">
                    The first check stores the current content. Each later change is kept with a diff and sent to the monitor's channels; the monitor stays up.
                  </p>
                </>
              )}
              {fs.http && (
                <>
                  <div className="grid gap-4 sm:grid-cols-[10rem_1fr]">
                    <Field label="Method" error={sf["config.method"]}>
                      <Select value={c.method ?? "GET"} onValueChange={(v) => set("method", v)} items={METHODS} />
                    </Field>
                    <Field label="Accepted status codes" hint="Codes or ranges such as 200-299 or 301. Empty accepts 200-299." error={sf["config.statusCodes"]}>
                      <TagInput value={c.statusCodes ?? []} onValueChange={(v) => set("statusCodes", v)} placeholder="200-299" mono max={10} />
                    </Field>
                  </div>
                  {c.method !== "GET" && c.method !== "HEAD" && (
                    <Field label="Body" hint="JSON bodies are sent as application/json." error={sf["config.body"]}>
                      <Textarea value={c.body ?? ""} onChange={(e) => set("body", e.target.value)} rows={4} className="font-mono" />
                    </Field>
                  )}
                  <Field label="Keyword" hint="Optional; searched in the first 10 MB of the body." error={sf["config.keyword"]}>
                    <Input value={c.keyword ?? ""} onChange={(e) => set("keyword", e.target.value)} placeholder="ok" />
                  </Field>
                  {c.keyword && (
                    <div className="flex flex-wrap gap-x-6 gap-y-2">
                      <Checkbox label="Must NOT appear (invert)" checked={!!c.keywordAbsent} onCheckedChange={(v) => set("keywordAbsent", v)} />
                      <Checkbox label="Ignore case" checked={!!c.keywordIgnoreCase} onCheckedChange={(v) => set("keywordIgnoreCase", v)} />
                    </div>
                  )}
                  <div className="grid gap-4 sm:grid-cols-[1fr_7rem_1fr]">
                    <Field label="JSON path" hint="Optional, e.g. status or data.items[0].n" error={sf["config.jsonPath"]}>
                      <Input mono value={c.jsonPath ?? ""} onChange={(e) => set("jsonPath", e.target.value)} />
                    </Field>
                    <Field label="Operator" error={sf["config.jsonOp"]}>
                      <Select value={c.jsonOp || "=="} onValueChange={(v) => set("jsonOp", v)} items={OPS} />
                    </Field>
                    <Field label="Expected value" hint="Empty: the path only has to exist." error={sf["config.jsonExpected"]}>
                      <Input mono value={c.jsonExpected ?? ""} onChange={(e) => set("jsonExpected", e.target.value)} />
                    </Field>
                  </div>
                </>
              )}
              {fs.host && (
                <div className={`grid gap-4 ${fs.hostPort || type === "dns" ? "sm:grid-cols-[1fr_10rem]" : ""}`}>
                  <Field label={type === "dns" ? "Domain" : "Host"} error={f("config.host", hostCheck.error)}>
                    <Input mono value={c.host ?? ""} onChange={(e) => set("host", e.target.value)} onBlur={hostCheck.onBlur} placeholder="example.com" />
                  </Field>
                  {type === "dns" && (
                    <Field label="Record type" error={sf["config.recordType"]}>
                      <Select value={c.recordType ?? "A"} onValueChange={(v) => set("recordType", v)} items={RECORDS} />
                    </Field>
                  )}
                  {fs.hostPort && (
                    <Field label="Port" error={sf["config.port"]}>
                      <NumberInput
                        min={1}
                        max={65535}
                        format={{ useGrouping: false }}
                        value={c.port || null}
                        onValueChange={(v) => set("port", v ?? 0)}
                        placeholder={
                          (
                            {
                              tls: "443",
                              grpc: "50051",
                              smtp: "587",
                              tcp: "5432",
                            } as Record<string, string>
                          )[type] ?? ""
                        }
                      />
                    </Field>
                  )}
                </div>
              )}
              {type === "dns" && (
                <div className="grid gap-4 sm:grid-cols-2">
                  <Field label="Expected value" hint="A record must contain this text; empty accepts any answer." error={sf["config.expected"]}>
                    <Input mono value={c.expected ?? ""} onChange={(e) => set("expected", e.target.value)} />
                  </Field>
                  <Field label="Resolver" hint="IP[:port] of a DNS server; empty = the system resolver." error={sf["config.resolver"]}>
                    <Input mono value={c.resolver ?? ""} onChange={(e) => set("resolver", e.target.value)} placeholder="1.1.1.1" />
                  </Field>
                </div>
              )}
              {type === "ping" && (
                <Field label="Packets per check" hint="1 to 10; some lost = degraded, all lost = down." error={sf["config.count"]}>
                  <NumberInput min={0} value={c.count || null} onValueChange={(v) => set("count", v ?? 0)} placeholder="3" />
                </Field>
              )}
              {type === "grpc" && (
                <>
                  <Field label="Service" hint="Empty checks the server as a whole." error={sf["config.service"]}>
                    <Input mono value={c.service ?? ""} onChange={(e) => set("service", e.target.value)} placeholder="my.package.Service" />
                  </Field>
                  <Checkbox label="Use TLS" checked={!!c.tls} onCheckedChange={(v) => set("tls", v)} />
                </>
              )}
              {type === "smtp" && (
                <Field label="Security" error={sf["config.security"]}>
                  <SegmentedControl
                    label="Security"
                    value={c.security ?? "starttls"}
                    onValueChange={(v) => set("security", v as MonitorConfig["security"])}
                    items={[
                      { value: "starttls", label: "STARTTLS" },
                      { value: "tls", label: "TLS (465)" },
                      { value: "none", label: "None" },
                    ]}
                  />
                </Field>
              )}
              {fs.conn && (
                <Field
                  label="Connection string"
                  hint={`Stored encrypted, never shown again${secrets.connectionString ? "; leave empty to keep it" : ""}. e.g. ${CONN_EXAMPLE[type]}`}
                  error={sf["config.connectionString"]}
                >
                  <Input
                    mono
                    type="password"
                    autoComplete="off"
                    value={c.connectionString ?? ""}
                    onChange={(e) => set("connectionString", e.target.value)}
                    placeholder={secrets.connectionString ? "Saved" : CONN_EXAMPLE[type]}
                  />
                </Field>
              )}
              {type === "mysql" && (
                <Checkbox
                  label="Allow insecure authentication: send the password RSA-encrypted with a key the server sends over plaintext (an attacker on the path could read it). Prefer ?tls=true."
                  checked={!!c.allowInsecureAuth}
                  onCheckedChange={(v) => set("allowInsecureAuth", v)}
                />
              )}
              {type === "heartbeat" && (
                <>
                  <SegmentedControl
                    label="Expected"
                    value={schedule}
                    onValueChange={setSchedule}
                    items={[
                      { value: "interval", label: "Every interval" },
                      { value: "cron", label: "Cron schedule" },
                    ]}
                  />
                  {schedule === "interval" ? (
                    <DurationField label="Expected every" hint="e.g. 1h or 1d" error={sf.interval} value={numOrNull(interval)} onValueChange={(v) => setIntervalS(numText(v))} />
                  ) : (
                    <CronSchedule
                      cron={c.cron ?? ""}
                      timezone={c.timezone ?? "UTC"}
                      onCron={(v) => set("cron", v)}
                      onTimezone={(v) => set("timezone", v)}
                      errors={{ cron: sf["config.cron"], timezone: sf["config.timezone"] }}
                    />
                  )}
                  <DurationField
                    label="Grace period"
                    hint="how late a push may be before the monitor is down"
                    error={sf["config.graceSeconds"]}
                    value={c.graceSeconds ?? 0}
                    onValueChange={(v) => set("graceSeconds", v ?? 0)}
                  />
                  <p className="m-0 text-sm text-ink-2">The push URL (Uptime Kuma and Healthchecks.io style) appears on the monitor's page after saving.</p>
                </>
              )}
            </div>
          </Panel>
        )}

        <Accordion
          multiple
          value={sections}
          onValueChange={setSections}
          items={[
            type !== "group" && {
              value: "schedule",
              title:
                type === "heartbeat"
                  ? `Retries and reminders${retries !== "0" ? `: ${retries} retries` : ""}`
                  : `Schedule: every ${fmtDuration(num(interval) || 60)}, timeout ${fmtDuration(num(timeout) || 10)}${num(retries) > 0 ? `, ${retries} retries` : ""}`,
              content: (
                <div className="flex flex-col gap-5">
                  {fs.checks && (
                    <div className="grid gap-4 sm:grid-cols-3">
                      <DurationField label="Interval" hint="20 seconds to 1 day" error={sf.interval} value={numOrNull(interval)} onValueChange={(v) => setIntervalS(numText(v))} />
                      <DurationField label="Timeout" hint="1 to 30 seconds" error={sf.timeout} value={numOrNull(timeout)} onValueChange={(v) => setTimeoutS(numText(v))} />
                      <Field label="Degraded above" hint="ms; empty = off" error={sf["config.maxResponseMs"]}>
                        <NumberInput min={0} value={c.maxResponseMs || null} onValueChange={(v) => set("maxResponseMs", v ?? 0)} />
                      </Field>
                    </div>
                  )}
                  <div className="grid gap-4 sm:grid-cols-3">
                    <Field label="Retries before down" hint="failures in a row tolerated; shown as pending, not counted as down" error={sf.retries}>
                      <NumberInput min={0} value={numOrNull(retries)} onValueChange={(v) => setRetries(numText(v))} />
                    </Field>
                    {fs.checks && (
                      <DurationField
                        label="Retry interval"
                        hint="empty = interval, at most 20 seconds"
                        error={sf.retryInterval}
                        value={numOrNull(retryInterval)}
                        onValueChange={(v) => setRetryInterval(numText(v))}
                      />
                    )}
                    <Field label="Resend alert every" hint="down checks; empty = once" error={sf.resendEvery}>
                      <NumberInput min={0} value={numOrNull(resendEvery)} onValueChange={(v) => setResendEvery(numText(v))} />
                    </Field>
                  </div>
                  {fs.checks && type !== "change" && (
                    <Checkbox
                      label="Upside down: the monitor is up when the check fails (e.g. a port that must stay closed)"
                      checked={upsideDown}
                      onCheckedChange={(v) => setUpsideDown(v)}
                    />
                  )}
                </div>
              ),
            },
            (fs.certs || fs.ipFamily || fs.url) && {
              value: "connection",
              title: `${fs.request ? "Request and connection" : "Connection"}: ${connectionSummary || "defaults"}`,
              content: (
                <div className="flex flex-col gap-5">
                  {fs.certs && (
                    <div className="grid gap-4 sm:grid-cols-2">
                      <Field label="Certificate expiry warning" hint="days left that make it degraded; empty = off" error={sf["config.warnDays"]}>
                        <NumberInput min={0} value={c.warnDays || null} onValueChange={(v) => set("warnDays", v ?? 0)} placeholder={type === "tls" ? "14" : ""} />
                      </Field>
                      <div className="flex items-end pb-2">
                        <Checkbox label="Ignore TLS errors (still reported)" checked={!!c.ignoreTls} onCheckedChange={(v) => set("ignoreTls", v)} />
                      </div>
                    </div>
                  )}
                  {fs.ipFamily && (
                    <Field label="IP version" error={sf["config.ipFamily"]}>
                      <SegmentedControl
                        label="IP version"
                        value={c.ipFamily || "any"}
                        onValueChange={(v) => set("ipFamily", (v === "any" ? "" : v) as MonitorConfig["ipFamily"])}
                        items={[
                          { value: "any", label: "Any" },
                          { value: "4", label: "IPv4" },
                          { value: "6", label: "IPv6" },
                        ]}
                      />
                    </Field>
                  )}
                  {fs.url && (
                    <Field label="User agent" hint="Empty: Pulseward-Uptime/1" error={sf["config.userAgent"]}>
                      <Input value={c.userAgent ?? ""} onChange={(e) => set("userAgent", e.target.value)} />
                    </Field>
                  )}
                  {fs.request && (
                    <>
                      <Checkbox label="Follow redirects" checked={!!c.followRedirects} onCheckedChange={(v) => set("followRedirects", v)} />
                      {c.followRedirects && (
                        <Field label="Max redirects" hint="each hop passes the same address checks" error={sf["config.maxRedirects"]} className="sm:max-w-xs">
                          <NumberInput min={0} value={c.maxRedirects || null} onValueChange={(v) => set("maxRedirects", v ?? 0)} placeholder="10" />
                        </Field>
                      )}
                      <Field label="Authentication" error={sf["config.authMethod"]}>
                        <SegmentedControl
                          label="Authentication"
                          value={c.authMethod || "none"}
                          onValueChange={(v) => set("authMethod", (v === "none" ? "" : v) as MonitorConfig["authMethod"])}
                          items={[
                            { value: "none", label: "None" },
                            { value: "basic", label: "Basic" },
                            { value: "bearer", label: "Bearer" },
                          ]}
                        />
                      </Field>
                      {c.authMethod === "basic" && (
                        <div className="grid gap-4 sm:grid-cols-2">
                          <Field label="User" error={sf["config.basicUser"]}>
                            <Input value={c.basicUser ?? ""} onChange={(e) => set("basicUser", e.target.value)} autoComplete="off" />
                          </Field>
                          <Field label="Password" hint={secretHint("basicPass")} error={sf["config.basicPass"]}>
                            <Input type="password" autoComplete="off" value={c.basicPass ?? ""} onChange={(e) => set("basicPass", e.target.value)} />
                          </Field>
                        </div>
                      )}
                      {c.authMethod === "bearer" && (
                        <Field label="Bearer token" hint={secretHint("bearerToken")} error={sf["config.bearerToken"]}>
                          <Input type="password" mono autoComplete="off" value={c.bearerToken ?? ""} onChange={(e) => set("bearerToken", e.target.value)} />
                        </Field>
                      )}
                      <Section title="Client certificate (mTLS)">
                        <Field label="Certificate (PEM)" error={sf["config.clientCert"]}>
                          <Textarea rows={3} className="font-mono" value={c.clientCert ?? ""} onChange={(e) => set("clientCert", e.target.value)} placeholder="-----BEGIN CERTIFICATE-----" />
                        </Field>
                        {c.clientCert && (
                          <Field label="Private key (PEM)" hint={secretHint("clientKey") || "Stored encrypted, never shown again."} error={sf["config.clientKey"]}>
                            <Textarea
                              rows={3}
                              className="font-mono"
                              value={c.clientKey ?? ""}
                              onChange={(e) => set("clientKey", e.target.value)}
                              placeholder={secrets.clientKey ? "Saved" : "-----BEGIN PRIVATE KEY-----"}
                            />
                          </Field>
                        )}
                      </Section>
                    </>
                  )}
                  {fs.headers && (
                    <Section title="Request headers" hint="Values are stored encrypted and never shown again.">
                      {headers.map((h, i) => (
                        <div key={i} className="grid items-end gap-2 sm:grid-cols-[1fr_1fr_auto]">
                          <Field label={`Header ${i + 1} name`} error={sf[`config.headers.${i}.name`]}>
                            <Input mono value={h.name} onChange={(e) => setHeaders((hs) => hs.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} placeholder="X-Api-Key" />
                          </Field>
                          <Field label="Value" error={sf[`config.headers.${i}.value`]}>
                            <Input
                              mono
                              type="password"
                              autoComplete="off"
                              value={h.value}
                              onChange={(e) => setHeaders((hs) => hs.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))}
                              placeholder={h.set ? "Saved, leave empty to keep" : "abc123"}
                            />
                          </Field>
                          <IconButton label={`Remove header ${i + 1}`} icon={<Trash2 />} variant="ghost" onClick={() => setHeaders((hs) => hs.filter((_, j) => j !== i))} />
                        </div>
                      ))}
                      {sf["config.headers"] && <Alert tone="danger">Headers: {sf["config.headers"]}</Alert>}
                      <div>
                        <Button size="sm" onClick={() => setHeaders((hs) => [...hs, { name: "", value: "" }])} disabled={headers.length >= 20}>
                          <Plus aria-hidden size={16} /> Add header
                        </Button>
                      </div>
                    </Section>
                  )}
                </div>
              ),
            },
            {
              value: "notifications",
              title: `Notifications: ${NOTIFY_LABEL[notifyMode]}`,
              content: (
                <div className="flex flex-col gap-4">
                  <Field label="Channels" hint="Default channels are set for the organization or per project on the Alerts page." error={sf.notifyMode}>
                    <Select
                      value={notifyMode}
                      onValueChange={(v) => setNotifyMode(v as Monitor["notifyMode"])}
                      items={[
                        { value: "default", label: "Use the default channels" },
                        { value: "add", label: "Default channels plus these" },
                        { value: "only", label: "Only these channels" },
                        { value: "none", label: "None (muted)" },
                      ]}
                    />
                  </Field>
                  {(notifyMode === "add" || notifyMode === "only") && (
                    <FieldGroup label="Notification channels" error={sf.channelIds}>
                      <ChannelPicker channels={channels} value={channelIds} onChange={setChannelIds} />
                    </FieldGroup>
                  )}
                  <p className="m-0 text-sm text-ink-2">
                    <Link to={u.href("/alerts")} className={textLink}>
                      Default channels
                    </Link>{" "}
                    ·{" "}
                    <Link to={`/${u.org.slug}/settings/notifications`} className={textLink}>
                      Notification channels
                    </Link>
                  </p>
                </div>
              ),
            },
            {
              value: "details",
              title: `Details: ${detailsSummary || "description, group and tags"}`,
              content: (
                <div className="flex flex-col gap-5">
                  <Field label="Description" hint="Optional; shown on the monitor's page." error={sf.description}>
                    <Textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={2} maxLength={2000} />
                  </Field>
                  <div className="grid gap-4 sm:grid-cols-2">
                    <Field label="Group" hint="The group shows the worst status of its monitors." error={sf.parentId}>
                      <Select
                        value={parentId || "-"}
                        onValueChange={(v) => (v === NEW_GROUP ? setNewGroup(true) : setParentId(v === "-" ? "" : v))}
                        items={[
                          { value: "-", label: "No group" },
                          ...groups.map((g) => ({
                            value: g.id,
                            label: g.name,
                          })),
                          // ponytail: a sentinel item opens the dialog; rax Select has no action slot (add one for a separator or icon)
                          ...(groupProject ? [{ value: NEW_GROUP, label: "+ Add new group" }] : []),
                        ]}
                      />
                    </Field>
                    <Field label="Tags" hint="Enter or comma adds a tag, e.g. prod or team:api." error={sf.tags}>
                      <TagInput value={tags} onValueChange={setTags} max={20} suggestions={knownTags.data?.tags.map((t) => t.name)} placeholder={tags.length ? "" : "prod"} />
                    </Field>
                  </div>
                </div>
              ),
            },
          ].filter((x) => !!x)}
        />

        {newGroup && (
          <NewGroupDialog
            apiBase={u.apiBase}
            project={groupProject}
            onClose={() => setNewGroup(false)}
            onCreated={(g) => {
              setNewGroup(false);
              setAddedGroups((x) => [...x, g]);
              setParentId(g.id);
            }}
          />
        )}
        {test && (
          <Alert tone={test.status === "up" ? "ok" : test.status === "degraded" ? "warn" : "danger"} title="Test result" aria-live="polite">
            <span className="inline-flex flex-wrap items-center gap-2 break-words [overflow-wrap:anywhere]">
              <StatusBadge status={test.status} /> {fmtMs(test.responseMs)} {test.message && `· ${test.message}`}
              {test.tlsInfo && ` · certificate ${test.tlsInfo.valid ? "valid" : "invalid"} until ${new Date(test.tlsInfo.notAfter).toLocaleDateString()}`}
            </span>
            {test.body && (
              <details className="mt-2">
                <summary className="cursor-pointer">Show response body</summary>
                <CodeBlock className="mt-1 max-h-96 overflow-auto" title="Response body" code={test.body} wrap />
              </details>
            )}
          </Alert>
        )}
        {general && <Alert tone="danger">{general}</Alert>}
        {Object.keys(sf).length > 0 && <Alert tone="danger">Some fields need attention; see the messages next to them.</Alert>}
        <div className="flex flex-wrap gap-2">
          <Button variant="primary" type="submit" loading={busy === "save"} disabled={busy === "test"}>
            {monitor ? "Save monitor" : "Create monitor"}
          </Button>
          {fs.checks && (
            <Button onClick={() => void runTest()} loading={busy === "test"} disabled={busy === "save"}>
              <Send aria-hidden size={16} /> Test now
            </Button>
          )}
          <ButtonLink href={back}>Cancel</ButtonLink>
        </div>
      </form>
    </div>
  );
}

function Section({ title, hint, children }: { title: string; hint?: string; children: ReactNode }) {
  return (
    <fieldset className="m-0 flex min-w-0 flex-col gap-4 border-0 border-t border-line p-0 pt-4">
      <legend className="pb-1 font-semibold">{title}</legend>
      {hint && <p className="m-0 -mt-2 text-sm text-ink-2">{hint}</p>}
      {children}
    </fieldset>
  );
}

/** A heartbeat's cron schedule: presets (daily, weekly, monthly) or an expression, its time zone and the next expected pushes. */
function CronSchedule({ cron, timezone, onCron, onTimezone, errors }: {
  cron: string;
  timezone: string;
  onCron: (v: string) => void;
  onTimezone: (v: string) => void;
  errors: { cron?: string; timezone?: string };
}) {
  const u = useUptime();
  const [rule, setRule] = useState(() => fromCron(cron));
  const change = (next: Partial<typeof rule>) => {
    const r = { ...rule, ...next };
    setRule(r);
    if (r.repeat !== "cron") onCron(toCron(r.repeat, r.time, r.days, r.dom, cron));
  };
  // Debounced while typing; useApi aborts the previous request, so the latest wins.
  const [query, setQuery] = useState({ cron, timezone });
  useEffect(() => {
    const t = setTimeout(() => setQuery({ cron, timezone }), 300);
    return () => clearTimeout(t);
  }, [cron, timezone]);
  const preview = useApi<{ next: string[] }>(query.cron.trim() ? u.api("/cron/next", query) : null);
  const fields = preview.error instanceof ApiError ? preview.error.fields : {};
  const previewError = fields.cron ? `Cron ${fields.cron}` : fields.timezone ? `Time zone ${fields.timezone}` : undefined;
  return (
    <div className="flex flex-col gap-4">
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Repeat">
          <Select
            value={rule.repeat}
            onValueChange={(v) => change({ repeat: v as Repeat })}
            items={[
              { value: "daily", label: "Every day" },
              { value: "weekly", label: "Every week" },
              { value: "monthly", label: "Every month" },
              { value: "cron", label: "Cron expression" },
            ]}
          />
        </Field>
        {rule.repeat === "cron" ? (
          <Field label="Cron expression" hint="minute hour day month weekday, e.g. 0 3 * * *" error={errors.cron}>
            <Input mono value={cron} onChange={(e) => onCron(e.target.value)} placeholder="0 3 * * *" />
          </Field>
        ) : (
          <Field label="At" error={errors.cron}>
            <Input type="time" value={rule.time} onChange={(e) => change({ time: e.target.value })} />
          </Field>
        )}
      </div>
      {rule.repeat === "weekly" && (
        <ChipGroup label="Days" value={rule.days} onValueChange={(days) => change({ days })} items={DAYS.map((d, i) => ({ value: String(i), label: d }))} />
      )}
      {rule.repeat === "monthly" && (
        <Field label="Day of the month">
          <NumberInput min={1} max={31} value={numOrNull(rule.dom)} onValueChange={(v) => change({ dom: numText(v) })} />
        </Field>
      )}
      <TimezoneField value={timezone} onChange={onTimezone} error={errors.timezone} />
      <p className="m-0 text-sm text-ink-2" aria-live="polite">
        {previewError
          ? previewError
          : preview.data?.next.length
            ? `Next expected: ${preview.data.next.map((t) => fmtDateTime(t)).join(", ")} (your time)`
            : null}
      </p>
    </div>
  );
}
