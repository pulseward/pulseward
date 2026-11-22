import { useState, type FormEvent } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Plus, Radio, Send, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { TagInput } from "@a31labs/rax/tag-input";
import { Textarea } from "@a31labs/rax/textarea";
import { TileGroup } from "@a31labs/rax/tile-group";
import { api, ApiError } from "@/kernel/api";
import { linkButton, StatusBadge, TYPE_LABEL, useApi, useUptime, validId, fmtMs } from "./lib";
import type { CheckResult, Monitor, MonitorConfig, MonitorType } from "./types";

const TYPE_ITEMS: { value: MonitorType; label: string; description: string }[] = [
  { value: "http", label: TYPE_LABEL.http, description: "Status code, keyword, JSON value and response time of a URL." },
  { value: "tcp", label: TYPE_LABEL.tcp, description: "A TCP port accepts connections." },
  { value: "dns", label: TYPE_LABEL.dns, description: "A DNS record resolves, optionally to an expected value." },
  { value: "tls", label: TYPE_LABEL.tls, description: "A certificate is valid and not about to expire." },
  { value: "heartbeat", label: TYPE_LABEL.heartbeat, description: "A cron job or worker pings a URL; a missed ping is an incident." },
];
const METHODS = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"].map((m) => ({ value: m, label: m }));
const RECORDS = ["A", "AAAA", "CNAME", "MX", "TXT", "NS"].map((m) => ({ value: m, label: m }));

/** Create (/monitors/new[?type=heartbeat]) or edit (/monitors/:id/edit) a monitor. */
export function MonitorFormPage() {
  const id = validId(useParams().id);
  const u = useUptime();
  const res = useApi<{ monitor: Monitor }>(id && u.api(`/monitors/${id}`));
  if (id && !res.data)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Radio />} title="Edit monitor" />
        {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      </div>
    );
  return <MonitorForm key={id ?? "new"} monitor={res.data?.monitor ?? null} />;
}

type Header = { name: string; value: string; set?: boolean };
const num = (s: string) => (s.trim() === "" ? 0 : Number(s));

function MonitorForm({ monitor }: { monitor: Monitor | null }) {
  const u = useUptime();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const c = monitor?.config ?? {};
  const [type, setType] = useState<MonitorType>(monitor?.type ?? (params.get("type") === "heartbeat" ? "heartbeat" : "http"));
  const [project, setProject] = useState(u.project?.slug ?? "");
  const [name, setName] = useState(monitor?.name ?? "");
  const [interval, setIntervalS] = useState(String(monitor?.interval || (type === "heartbeat" ? 3600 : 60)));
  const [timeout, setTimeoutS] = useState(String(monitor?.timeout ?? 10));
  const [retries, setRetries] = useState(String(monitor?.retries ?? 0));
  const [url, setUrl] = useState(c.url ?? "");
  const [method, setMethod] = useState(c.method ?? "GET");
  const [headers, setHeaders] = useState<Header[]>(monitor?.headers.map((h) => ({ name: h.name, value: "", set: true })) ?? []);
  const [body, setBody] = useState(c.body ?? "");
  const [codes, setCodes] = useState<string[]>(c.statusCodes ?? []);
  const [keyword, setKeyword] = useState(c.keyword ?? "");
  const [keywordAbsent, setKeywordAbsent] = useState(!!c.keywordAbsent);
  const [jsonPath, setJsonPath] = useState(c.jsonPath ?? "");
  const [jsonExpected, setJsonExpected] = useState(c.jsonExpected ?? "");
  const [maxMs, setMaxMs] = useState(c.maxResponseMs ? String(c.maxResponseMs) : "");
  const [follow, setFollow] = useState(monitor ? !!c.followRedirects : true);
  const [host, setHost] = useState(c.host ?? "");
  const [port, setPort] = useState(c.port ? String(c.port) : "");
  const [recordType, setRecordType] = useState(c.recordType ?? "A");
  const [expected, setExpected] = useState(c.expected ?? "");
  const [warnDays, setWarnDays] = useState(String(c.warnDays ?? 14));
  const [schedule, setSchedule] = useState(c.cron ? "cron" : "interval");
  const [cron, setCron] = useState(c.cron ?? "");
  const [timezone, setTimezone] = useState(c.timezone ?? Intl.DateTimeFormat().resolvedOptions().timeZone ?? "UTC");
  const [grace, setGrace] = useState(String(c.graceSeconds ?? 300));
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [test, setTest] = useState<CheckResult | null>(null);

  const f = error instanceof ApiError ? error.fields : {};
  const general = error && (!(error instanceof ApiError) || Object.keys(error.fields).length === 0) ? error.message : null;

  const input = () => {
    const config: MonitorConfig = {};
    if (type === "http")
      Object.assign(config, {
        url: url.trim(),
        method,
        headers: headers.filter((h) => h.name.trim()).map((h) => ({ name: h.name.trim(), value: h.value })),
        body: method === "GET" || method === "HEAD" ? "" : body,
        statusCodes: codes,
        keyword,
        keywordAbsent,
        jsonPath,
        jsonExpected,
        maxResponseMs: num(maxMs),
        followRedirects: follow,
      });
    if (type === "tcp" || type === "tls") Object.assign(config, { host: host.trim(), port: num(port), maxResponseMs: num(maxMs) });
    if (type === "tls") config.warnDays = num(warnDays);
    if (type === "dns") Object.assign(config, { host: host.trim(), recordType, expected });
    if (type === "heartbeat") Object.assign(config, { graceSeconds: num(grace), ...(schedule === "cron" && { cron, timezone }) });
    return {
      ...(!monitor && { project }),
      name,
      type,
      config,
      interval: type === "heartbeat" && schedule === "cron" ? 0 : num(interval),
      timeout: num(timeout),
      retries: num(retries),
    };
  };

  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy("save");
    setError(null);
    try {
      const r = await api<{ monitor: Monitor }>(monitor ? `${u.apiBase}/monitors/${monitor.id}` : `${u.apiBase}/monitors`, {
        method: monitor ? "PUT" : "POST",
        body: input(),
      });
      navigate(u.href(`/monitors/${r.monitor.id}`));
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(null);
    }
  };

  const runTest = async () => {
    setBusy("test");
    setError(null);
    setTest(null);
    try {
      const r = await api<{ result: CheckResult }>(`${u.apiBase}/monitors/test`, { method: "POST", body: { ...input(), ...(monitor && { id: monitor.id }) } });
      setTest(r.result);
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(null);
    }
  };

  const title = monitor ? `Edit ${monitor.name}` : type === "heartbeat" ? "New heartbeat" : "New monitor";
  const back = monitor ? u.href(`/monitors/${monitor.id}`) : u.href(type === "heartbeat" ? "/heartbeats" : "");

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader icon={<Radio />} title={title} />
      <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
        <Panel title="What to monitor">
          <div className="flex flex-col gap-5">
            {!monitor && <TileGroup label="Type" value={type} onValueChange={(v) => setType(v as MonitorType)} items={TYPE_ITEMS} columns={3} />}
            {!monitor && !u.project && (
              <Field label="Project" hint="Slug of the project the monitor belongs to." error={f.project}>
                <Input value={project} onChange={(e) => setProject(e.target.value)} mono />
              </Field>
            )}
            {!monitor && u.project && f.project && <Alert tone="danger">Project: {f.project}</Alert>}
            <Field label="Name" error={f.name}>
              <Input value={name} onChange={(e) => setName(e.target.value)} maxLength={100} placeholder={type === "heartbeat" ? "Nightly backup" : "API health"} />
            </Field>
            {type === "http" && (
              <>
                <Field label="URL" hint="Private addresses need PULSEWARD_UPTIME_ALLOW_PRIVATE on this instance." error={f["config.url"]}>
                  <Input type="url" mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://example.com/health" />
                </Field>
                <Field label="Method" error={f["config.method"]}>
                  <Select value={method} onValueChange={(v) => setMethod(v ?? "GET")} items={METHODS} />
                </Field>
              </>
            )}
            {(type === "tcp" || type === "tls" || type === "dns") && (
              <div className="grid gap-4 sm:grid-cols-[1fr_10rem]">
                <Field label={type === "dns" ? "Domain" : "Host"} error={f["config.host"]}>
                  <Input mono value={host} onChange={(e) => setHost(e.target.value)} placeholder="example.com" />
                </Field>
                {type === "dns" ? (
                  <Field label="Record type" error={f["config.recordType"]}>
                    <Select value={recordType} onValueChange={(v) => setRecordType(v ?? "A")} items={RECORDS} />
                  </Field>
                ) : (
                  <Field label="Port" error={f["config.port"]}>
                    <Input type="number" inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value)} placeholder={type === "tls" ? "443" : "5432"} />
                  </Field>
                )}
              </div>
            )}
            {type === "dns" && (
              <Field label="Expected value" hint="A record must contain this text. Leave empty to accept any answer." error={f["config.expected"]}>
                <Input mono value={expected} onChange={(e) => setExpected(e.target.value)} placeholder="93.184.215.14" />
              </Field>
            )}
            {type === "tls" && (
              <Field label="Warn before expiry" hint="days; fewer days left makes the monitor degraded" error={f["config.warnDays"]}>
                <Input type="number" inputMode="numeric" value={warnDays} onChange={(e) => setWarnDays(e.target.value)} />
              </Field>
            )}
          </div>
        </Panel>

        {type === "http" && (
          <Panel title="Assertions" description="All must pass; a failing assertion counts as down, a slow response as degraded.">
            <div className="flex flex-col gap-5">
              <Field label="Accepted status codes" hint="Codes or ranges such as 200-299 or 301. Empty accepts 200-299." error={f["config.statusCodes"]}>
                <TagInput value={codes} onValueChange={setCodes} placeholder="200-299" mono max={10} />
              </Field>
              <Field label="Keyword" hint="Searched in the first 64 KiB of the body." error={f["config.keyword"]}>
                <Input value={keyword} onChange={(e) => setKeyword(e.target.value)} placeholder="ok" />
              </Field>
              {keyword && <Checkbox label="The keyword must NOT appear" checked={keywordAbsent} onCheckedChange={(v) => setKeywordAbsent(v)} />}
              <div className="grid gap-4 sm:grid-cols-2">
                <Field label="JSON path" hint="e.g. status or data.items[0].state" error={f["config.jsonPath"]}>
                  <Input mono value={jsonPath} onChange={(e) => setJsonPath(e.target.value)} />
                </Field>
                <Field label="Expected JSON value" hint="Empty: the path only has to exist." error={f["config.jsonExpected"]}>
                  <Input mono value={jsonExpected} onChange={(e) => setJsonExpected(e.target.value)} />
                </Field>
              </div>
              <Checkbox label="Follow redirects (up to 10, each hop through the same address checks)" checked={follow} onCheckedChange={(v) => setFollow(v)} />
            </div>
          </Panel>
        )}

        {type === "http" && (
          <Panel title="Request" description="Header values are stored encrypted and never shown again.">
            <div className="flex flex-col gap-4">
              {headers.map((h, i) => (
                <div key={i} className="grid items-end gap-2 sm:grid-cols-[1fr_1fr_auto]">
                  <Field label={`Header ${i + 1} name`} error={f[`config.headers.${i}.name`]}>
                    <Input mono value={h.name} onChange={(e) => setHeaders((hs) => hs.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} placeholder="Authorization" />
                  </Field>
                  <Field label="Value" error={f[`config.headers.${i}.value`]}>
                    <Input
                      mono
                      type="password"
                      autoComplete="off"
                      value={h.value}
                      onChange={(e) => setHeaders((hs) => hs.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))}
                      placeholder={h.set ? "Saved, leave empty to keep" : ""}
                    />
                  </Field>
                  <IconButton label={`Remove header ${i + 1}`} icon={<Trash2 />} variant="ghost" onClick={() => setHeaders((hs) => hs.filter((_, j) => j !== i))} />
                </div>
              ))}
              {f["config.headers"] && <Alert tone="danger">Headers: {f["config.headers"]}</Alert>}
              <div>
                <Button size="sm" onClick={() => setHeaders((hs) => [...hs, { name: "", value: "" }])} disabled={headers.length >= 20}>
                  <Plus aria-hidden size={16} /> Add header
                </Button>
              </div>
              {method !== "GET" && method !== "HEAD" && (
                <Field label="Body" error={f["config.body"]}>
                  <Textarea value={body} onChange={(e) => setBody(e.target.value)} rows={4} className="font-mono" />
                </Field>
              )}
            </div>
          </Panel>
        )}

        <Panel title="Schedule">
          <div className="flex flex-col gap-5">
            {type === "heartbeat" ? (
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
                  <Field label="Expected every" hint="seconds (3600 = hourly)" error={f.interval}>
                    <Input type="number" inputMode="numeric" value={interval} onChange={(e) => setIntervalS(e.target.value)} />
                  </Field>
                ) : (
                  <div className="grid gap-4 sm:grid-cols-2">
                    <Field label="Cron expression" hint="minute hour day month weekday, e.g. 0 3 * * *" error={f["config.cron"]}>
                      <Input mono value={cron} onChange={(e) => setCron(e.target.value)} placeholder="0 3 * * *" />
                    </Field>
                    <Field label="Time zone" hint="IANA name" error={f["config.timezone"]}>
                      <Input value={timezone} onChange={(e) => setTimezone(e.target.value)} placeholder="Europe/Vienna" />
                    </Field>
                  </div>
                )}
                <Field label="Grace period" hint="seconds a ping may be late before the heartbeat is down" error={f["config.graceSeconds"]}>
                  <Input type="number" inputMode="numeric" value={grace} onChange={(e) => setGrace(e.target.value)} />
                </Field>
              </>
            ) : (
              <div className="grid gap-4 sm:grid-cols-3">
                <Field label="Interval" hint="seconds (20 to 86400)" error={f.interval}>
                  <Input type="number" inputMode="numeric" value={interval} onChange={(e) => setIntervalS(e.target.value)} />
                </Field>
                <Field label="Timeout" hint="seconds (1 to 30)" error={f.timeout}>
                  <Input type="number" inputMode="numeric" value={timeout} onChange={(e) => setTimeoutS(e.target.value)} />
                </Field>
                {type !== "dns" && (
                  <Field label="Degraded above" hint="ms; empty = off" error={f["config.maxResponseMs"]}>
                    <Input type="number" inputMode="numeric" value={maxMs} onChange={(e) => setMaxMs(e.target.value)} />
                  </Field>
                )}
              </div>
            )}
            <Field label="Retries before down" hint="Failed checks in a row that are tolerated before an incident opens (retried after 20 s)." error={f.retries}>
              <Input type="number" inputMode="numeric" value={retries} onChange={(e) => setRetries(e.target.value)} />
            </Field>
          </div>
        </Panel>

        {test && (
          <Alert tone={test.status === "up" ? "ok" : test.status === "degraded" ? "warn" : "danger"} title="Test result" aria-live="polite">
            <span className="inline-flex flex-wrap items-center gap-2">
              <StatusBadge status={test.status} /> {fmtMs(test.responseMs)} {test.message && `· ${test.message}`}
            </span>
          </Alert>
        )}
        {general && <Alert tone="danger">{general}</Alert>}
        <div className="flex flex-wrap gap-2">
          <Button variant="primary" type="submit" loading={busy === "save"} disabled={busy === "test"}>
            {monitor ? "Save monitor" : "Create monitor"}
          </Button>
          {type !== "heartbeat" && (
            <Button onClick={() => void runTest()} loading={busy === "test"} disabled={busy === "save"}>
              <Send aria-hidden size={16} /> Test now
            </Button>
          )}
          <Link to={back} className={linkButton.secondary}>
            Cancel
          </Link>
        </div>
      </form>
    </div>
  );
}
