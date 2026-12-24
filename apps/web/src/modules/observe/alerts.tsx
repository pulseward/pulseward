// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { BellRing, Plus, Trash2 } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Combobox } from "@a31labs/rax/combobox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { FilterChips } from "@a31labs/rax/chip-group";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { TileGroup } from "@a31labs/rax/tile-group";
import { useToast } from "@a31labs/rax/toast";
import { useUnsaved } from "@/kernel/unsaved";
import { api, ApiError, projectPath } from "@/kernel/api";
import { ChannelPicker, NoChannels, SilenceHint, useChannels, type Channels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";
import { useDefaultProject } from "@/kernel/project-field";
import { useTenant } from "@/kernel/context";
import { LoadMore, REQUEST_KINDS, useApi, useCursorList, useObserve, useParam, useQueryParam, withProject } from "./lib";
import { clip, fmtDateTime } from "@/kernel/format";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { mcpTarget } from "@/kernel/mcp";
import { alertHistoryMarkdown, alertsMarkdown, groupName } from "./ai";
import type { AlertGroup, AlertHistoryEntry, AlertRule, MetricInfo } from "./types";

export const MANAGE = "observe.alerts.manage";
const SIGNALS = [
  { value: "logs", label: "Logs" },
  { value: "spans", label: "Spans" },
  { value: "metrics", label: "Metric" },
] as const;
const SPAN_AGGS = [
  { value: "count", label: "Span count" },
  { value: "errors", label: "Error spans" },
  { value: "error_rate", label: "Error rate (0..1)" },
  { value: "p95", label: "p95 duration (ms)" },
];
const METRIC_AGGS = ["avg", "sum", "min", "max", "rate", "increase", "count", "p50", "p95", "p99"].map((v) => ({ value: v, label: v }));
const OPS = [">", ">=", "<", "<="].map((v) => ({ value: v, label: v }));
const NO_DATA = [
  { value: "keep", label: "Keep the current state" },
  { value: "alert", label: "Alert: no data" },
  { value: "ok", label: "Treat as OK (resolves)" },
];
/** Counts are never without data; aggregations that can be keep their state by default (as the server does). */
const canLackData = (signal: string, agg: string) => signal === "metrics" || agg === "error_rate" || agg === "p95";

type Draft = {
  id?: string;
  project: string;
  name: string;
  enabled: boolean;
  signal: AlertRule["signal"];
  filters: string;
  metric: string;
  agg: string;
  op: string;
  /** The warning level ("" = none). */
  threshold: string;
  /** The critical level ("" = none). */
  critical: string;
  windowMinutes: string;
  cooldownMinutes: string;
  /** The condition must hold this long before the rule fires ("0" = at once). */
  forMinutes: string;
  /** "" = the server's default for the aggregation. */
  noData: string;
  channels: string[];
  /** "" = one alert for the rule, else the key whose values alert separately. */
  groupBy: string;
  /** Filters of the list page a "Create alert" link could not carry over (Traces: traceAlertFilters). */
  dropped?: string[];
  /** Opened from the Traces page's "Create alert" (the drawer then says a span rule counts spans). */
  fromTraces?: boolean;
};

/** A notification channel of the organization (core/notify). */

const page = { logs: "logs", spans: "traces", metrics: "metrics" } as const;

/** What each signal's filters match (the hint under the rule's filters). */
const FILTER_HINTS: Record<AlertRule["signal"], string> = {
  logs: "The Logs page's query string, e.g. severity=error&service=api&q=timeout&attr=http.route%3D/cart",
  spans: `Each span on its own: service, status=error|ok, minDuration (ms), q (span name contains), spanName, spanKind (${REQUEST_KINDS} = requests, as on Services), root=true (root spans: one per trace) and attr, e.g. service=api&spanKind=${REQUEST_KINDS}`,
  metrics: "service and attr (key=value or key!=value), e.g. service=api&attr=http.route%3D/cart",
};

/** Why traceAlertFilters drops a filter: the list matches it on another span than the rule counts. */
const DROPPED_WHY =
  "On the Traces page they match a different span of the trace (q and minDuration the root span, service, status and attr any span) than the one this rule counts; add them as conditions of that span if you mean it.";

const STATES = [
  { value: "", label: "All states" },
  { value: "firing", label: "Firing" },
  { value: "no_data", label: "No data" },
  { value: "error", label: "Query error" },
  { value: "ok", label: "OK" },
  { value: "disabled", label: "Disabled" },
];

/** The rule's state for the filter: disabled rules are "disabled" whatever they last evaluated to. */
const stateOf = (r: AlertRule) => (r.enabled ? r.state : "disabled");

/** Starting points for a new rule; each only sets the condition, "custom" keeps the blank rule. */
export const TEMPLATES: { value: string; label: string; description: string; draft: Partial<Draft> }[] = [
  { value: "error_logs", label: "Error logs", description: "More than 10 error logs in 5 minutes.", draft: { name: "Error logs", signal: "logs", agg: "count", filters: "severity=error", threshold: "10" } },
  { value: "error_rate", label: "Request error rate", description: "More than 5% of requests (server and consumer spans, as on Services) fail in 5 minutes.", draft: { name: "Request error rate", signal: "spans", agg: "error_rate", filters: `spanKind=${REQUEST_KINDS}`, threshold: "0.05" } },
  { value: "slow", label: "Slow requests", description: "p95 duration of requests (server and consumer spans) above 1 s over 5 minutes.", draft: { name: "Slow requests", signal: "spans", agg: "p95", filters: `spanKind=${REQUEST_KINDS}`, threshold: "1000" } },
  { value: "no_logs", label: "Logs stop", description: "No logs arrive for 15 minutes.", draft: { name: "No logs", signal: "logs", agg: "count", op: "<", threshold: "1", windowMinutes: "15" } },
  { value: "metric", label: "Metric threshold", description: "A metric's average crosses a value.", draft: { signal: "metrics", agg: "avg" } },
  { value: "custom", label: "Custom", description: "Start from an empty rule.", draft: {} },
];

/** One-line condition, e.g. "count of logs (severity=error) >= 10 warning, >= 50 critical in 5 min per service.name". */
export function condition(r: Pick<AlertRule, "signal" | "agg" | "metric" | "filters" | "op" | "threshold" | "critical" | "windowMinutes"> & { groupBy?: string; forMinutes?: number }) {
  const what = r.signal === "metrics" ? `${r.agg} of ${r.metric}` : `${r.agg.replace("_", " ")} of ${r.signal}`;
  const levels = [r.threshold !== null && `${r.op} ${r.threshold} warning`, r.critical !== null && `${r.op} ${r.critical} critical`].filter(Boolean).join(", ");
  return `${what}${r.filters ? ` (${r.filters})` : ""} ${levels} in ${r.windowMinutes} min${r.groupBy ? ` per ${r.groupBy}` : ""}${r.forMinutes ? ` for ${r.forMinutes} min` : ""}`;
}

/** The groups a groupBy rule is alerting for: the first three (most severe first), then a count. */
function FiringGroups({ rule }: { rule: AlertRule }) {
  const shown = rule.groups.slice(0, 3);
  const more = rule.groups.length - shown.length;
  const title = rule.groups.map((g: AlertGroup) => `${groupName(rule.groupBy, g.group)}: ${g.state === "no_data" ? "no data" : g.level}`).join("\n");
  return (
    <span className="line-clamp-2 max-w-64 text-sm text-ink-2" title={title}>
      {shown.map((g) => groupName(rule.groupBy, g.group)).join(", ")}
      {more > 0 && ` and ${more} more`}
      {rule.groupsOver > 0 && ` (${rule.groupsOver} groups over the limit of 50 not evaluated)`}
    </span>
  );
}

/** The list page of the rule's signal with its filters, optionally over [from, to]. */
const listHref = (o: ReturnType<typeof useObserve>, r: AlertRule, extra: Record<string, string | null> = {}) => {
  const filters = new URLSearchParams(r.filters); // `attr` may repeat
  return o.href(`/${page[r.signal]}`, {
    ...Object.fromEntries([...new Set(filters.keys())].map((k) => [k, filters.getAll(k)])),
    project: r.project,
    ...(r.signal === "metrics" ? { name: r.metric, agg: r.agg } : {}),
    ...extra,
  });
};

const fmtNum = (v: number | null) => (v === null ? "–" : v.toLocaleString(undefined, { maximumFractionDigits: 3 }));

/** Alert rules on log, span and metric queries across the organization; admins of a project create and edit its rules. */
export function AlertsPage() {
  const o = useObserve();
  const t = useTenant();
  const [params] = useSearchParams();
  const list = useApi<{ rules: AlertRule[] }>(o.api("/alerts", { from: null, to: null }));
  // Filters in the URL (`?rule=` from the Inbox, `?state=firing`); the list is loaded whole and filtered here.
  const { params: urlParams, set: setParam } = useParam();
  const [text, setText, search] = useQueryParam("q");
  const stateFilter = urlParams.get("state") ?? "";
  const typeFilter = urlParams.get("type") ?? "";
  const ruleFilter = urlParams.get("rule") ?? "";
  const all = list.data?.rules ?? [];
  const rows = all.filter(
    (r) =>
      (!ruleFilter || r.id === ruleFilter) &&
      (!stateFilter || stateOf(r) === stateFilter) &&
      (!typeFilter || r.signal === typeFilter) &&
      (!search || `${r.name} ${condition(r)}`.toLowerCase().includes(search.toLowerCase())),
  );
  const ruleName = all.find((r) => r.id === ruleFilter)?.name;
  // Rules belong to a project: the picker offers those where the user may manage alerts.
  const manageable = t.projectsWith(MANAGE);
  const canCreate = manageable.length > 0;
  const channels = useChannels();
  const channelName = channels.name;
  // "Create alert" links from the list pages bring signal, filters and the project along.
  const fromLink = params.get("signal") as AlertRule["signal"] | null;
  const defaultProject = useDefaultProject(MANAGE, params.get("project"));
  const blank = (): Draft => ({
    project: defaultProject,
    name: "",
    enabled: true,
    signal: fromLink && SIGNALS.some((s) => s.value === fromLink) ? fromLink : "logs",
    filters: params.get("filters") ?? "",
    metric: params.get("metric") ?? "",
    agg: params.get("agg") ?? (fromLink === "metrics" ? "avg" : "count"),
    op: ">",
    threshold: "0",
    critical: "",
    windowMinutes: "5",
    cooldownMinutes: "30",
    forMinutes: "0",
    noData: "",
    channels: [],
    groupBy: "",
    dropped: fromLink === "spans" ? (params.get("dropped") ?? "").split(",").filter(Boolean) : [],
    fromTraces: fromLink === "spans" && params.get("origin") === "traces",
  });
  // A new rule starts with a template, unless a list page's link already says what to watch.
  const [open, setOpen] = useState<{ draft: Draft; template: boolean } | null>(fromLink && canCreate ? { draft: blank(), template: false } : null);
  const toast = useToast();
  const [deleting, setDeleting] = useState<AlertRule | null>(null);
  const [history, setHistory] = useState<AlertRule | null>(null);

  const edit = (r: AlertRule) =>
    setOpen({
      template: false,
      draft: {
        id: r.id,
        project: r.project,
        name: r.name,
        enabled: r.enabled,
        signal: r.signal,
        filters: r.filters,
        metric: r.metric,
        agg: r.agg,
        op: r.op,
        threshold: r.threshold === null ? "" : String(r.threshold),
        critical: r.critical === null ? "" : String(r.critical),
        windowMinutes: String(r.windowMinutes),
        cooldownMinutes: String(r.cooldownMinutes),
        forMinutes: String(r.forMinutes ?? 0),
        noData: r.noData,
        channels: r.channels,
        groupBy: r.groupBy,
      },
    });
  const base = (project: string) => `${projectPath(o.org.slug, project)}/observe/alerts`;
  const test = async (r: AlertRule) => {
    try {
      await api(`${base(r.project)}/${r.id}/test`, { method: "POST" });
      toast.show({ title: "Test alert sent", description: "It arrives in the rule's channels within a few seconds.", tone: "ok" });
    } catch (e) {
      toast.show({ title: "Could not send the test alert", description: (e as Error).message, tone: "danger" });
    }
    list.reload();
  };

  const columns: Column<AlertRule>[] = withProject(o, [
    { id: "name", header: "Rule", sortValue: (r) => r.name, cell: (r) => <span className="block max-w-56 truncate" title={r.name}>{r.name}</span> },
    {
      id: "state",
      header: "State",
      hideable: true,
      wrap: true,
      sortValue: (r) => (!r.enabled ? -1 : r.state === "firing" ? (r.level === "critical" ? 4 : 3) : r.state === "no_data" ? 2 : r.state === "error" ? 1 : 0),
      firstSort: "desc",
      cell: (r) =>
        !r.enabled ? (
          <Badge tone="idle">Disabled</Badge>
        ) : r.state === "firing" || r.state === "no_data" ? (
          <span className="flex flex-col items-start gap-1">
            {r.state === "no_data" ? <Badge tone="warn">No data</Badge> : r.level === "critical" ? <Badge tone="danger">Critical</Badge> : <Badge tone="warn">Warning</Badge>}
            {r.groupBy && r.groups.length > 0 && <FiringGroups rule={r} />}
          </span>
        ) : r.state === "error" ? (
          <span className="flex flex-col items-start gap-1">
            <Badge tone="warn">Query error</Badge>
            {r.lastError && <span className="line-clamp-3 max-w-64 text-sm text-ink-2" title={r.lastError}>{r.lastError}</span>}
          </span>
        ) : (
          <span className="flex flex-col items-start gap-1">
            <Badge tone="ok">OK</Badge>
            {r.pendingSince && <span className="text-sm text-ink-2">Condition holds since <RelativeTime date={r.pendingSince} />, fires after {r.forMinutes} min</span>}
          </span>
        ),
    },
    {
      id: "condition",
      header: "Condition",
      hideBelow: "md",
      hideable: true,
      sortValue: (r) => condition(r),
      cell: (r) => (
        <Link
          to={listHref(o, r)}
          className="block max-w-80 truncate font-mono text-sm text-accent-text hover:underline"
          title={condition(r)}
        >
          {condition(r)}
        </Link>
      ),
    },
    { id: "channels", header: "Channels", hideBelow: "lg", hideable: true, sortValue: (r) => r.channels.map(channelName).join(", "), cell: (r) => <span className="block max-w-48 truncate" title={r.channels.map(channelName).join(", ")}>{r.channels.map(channelName).join(", ")}</span> },
    { id: "value", header: "Last value", hideBelow: "lg", numeric: true, hideable: true, sortValue: (r) => r.lastValue, firstSort: "desc", cell: (r) => (r.lastValue === null ? (r.lastEvalAt ? <span className="text-ink-2">No data</span> : "–") : r.lastValue.toLocaleString(undefined, { maximumFractionDigits: 3 })) },
    { id: "fired", header: "Last fired", hideBelow: "md", hideable: true, sortValue: (r) => r.lastFiredAt, firstSort: "desc", cell: (r) => (r.lastFiredAt ? <RelativeTime date={r.lastFiredAt} /> : <span className="text-ink-2">Never</span>) },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (r) => (
        <span className="flex gap-1">
          <Button size="sm" variant="ghost" onClick={() => setHistory(r)}>
            History
          </Button>
          {o.canIn(r.project, MANAGE) && (
            <>
              <Button size="sm" variant="ghost" onClick={() => edit(r)}>
                Edit
              </Button>
              <Button size="sm" variant="ghost" onClick={() => void test(r)}>
                Test
              </Button>
              <IconButton label={`Delete ${r.name}`} icon={<Trash2 aria-hidden />} onClick={() => setDeleting(r)} />
            </>
          )}
        </span>
      ),
    },
  ]);

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<BellRing />}
        title="Alerts"
        actions={
          <>
            <AiActions org={o.org.slug} prompt="analyze" />
            {list.data && (
              <CopyForAI
                getText={() =>
                  alertsMarkdown(rows, condition, [o.project ? `project ${o.project.slug}` : "all projects", stateFilter && `state ${stateFilter}`, typeFilter && `signal ${typeFilter}`, ruleName && `rule ${ruleName}`, search && `search "${search}"`].filter(Boolean).join(", "))
                }
              />
            )}
            {canCreate && (
              <Button variant="primary" onClick={() => setOpen({ draft: blank(), template: true })}>
                <Plus aria-hidden /> New alert rule
              </Button>
            )}
          </>
        }
      />
      <SilenceHint source="observe" />
      {canCreate && <NoChannels channels={channels} />}
      <FilterBar query={text} onQueryChange={setText} placeholder="Search rules" active={[stateFilter, typeFilter].filter(Boolean).length}>
        <Select aria-label="State" className="w-full sm:w-36" value={stateFilter} onValueChange={(v) => setParam({ state: v || null })} items={STATES} />
        <Select aria-label="Signal" className="w-full sm:w-36" value={typeFilter} onValueChange={(v) => setParam({ type: v || null })} items={[{ value: "", label: "All signals" }, ...SIGNALS]} />
        <FilterChips items={ruleFilter ? [{ value: "rule", label: clip(`Rule: ${ruleName ?? ruleFilter}`) }] : []} onRemove={() => setParam({ rule: null })} />
      </FilterBar>
      <DataTable
        label="Alert rules"
        rows={rows}
        columns={columns}
        getRowId={(r) => r.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={100}
        empty={all.length ? { title: "No matching alert rules", description: "Change or clear the filters." } : {
          title: "No alert rules",
          description: canCreate
            ? "Create one with New alert rule, or with “Create alert” on the logs, traces or metrics page."
            : "Admins of a project create alert rules for it.",
        }}
      />
      {open && (
        <RuleDrawer
          key={open.draft.id ?? "new"}
          initial={open.draft}
          template={open.template}
          projects={manageable}
          channels={channels}
          base={base}
          onClose={() => setOpen(null)}
          onSaved={() => {
            setOpen(null);
            list.reload();
          }}
        />
      )}
      {history && <HistoryDrawer rule={history} onClose={() => setHistory(null)} />}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(v) => !v && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "rule"}?`}
        description="The rule stops alerting at once; its delivery history is kept for a week."
        confirmLabel="Delete rule"
        onConfirm={async () => {
          if (!deleting) return;
          await api(`${base(deleting.project)}/${deleting.id}`, { method: "DELETE" });
          setDeleting(null);
          list.reload();
        }}
      />
    </div>
  );
}

/** Creates or edits one rule: a new rule starts with a template, then the condition and channels; the cooldown is under Advanced. */
function RuleDrawer({
  initial,
  template,
  projects,
  channels,
  base,
  onClose,
  onSaved,
}: {
  initial: Draft;
  template: boolean;
  projects: { slug: string; name: string }[];
  channels: Channels;
  base: (project: string) => string;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [draft, setDraft] = useState(initial);
  const [picking, setPicking] = useState(template);
  const dirty = useUnsaved(draft, picking ? "template" : "form") && !picking;
  const act = useAction();
  const errors = act.fields;
  const [sections, setSections] = useState<string[]>([]);
  const set = (p: Partial<Draft>) => setDraft((d) => ({ ...d, ...p }));
  // The metric catalog of the rule's project (like the Metrics page), so a typo is less likely.
  const o = useObserve();
  const catalog = useApi<{ metrics: MetricInfo[] }>(draft.signal === "metrics" ? o.api("/metrics", { from: null, to: null, project: draft.project || null }) : null);
  const names = (catalog.data?.metrics ?? []).map((m) => m.name);
  // "Alert per": service.name, the metric's attributes, or any attribute key typed in.
  const keys = ["service.name", ...(catalog.data?.metrics.find((m) => m.name === draft.metric)?.attributeKeys ?? [])];
  const groupItems = [
    { value: "", label: "One alert for the whole rule" },
    ...(draft.groupBy && !keys.includes(draft.groupBy) ? [draft.groupBy, ...keys] : keys).map((k) => ({ value: k, label: k })),
  ];
  const metricItems = (draft.metric && !names.includes(draft.metric) ? [draft.metric, ...names] : names).map((n) => ({ value: n, label: n }));
  const lacks = canLackData(draft.signal, draft.agg);
  const noData = draft.noData || "keep";
  const noDataLabel = NO_DATA.find((x) => x.value === noData)?.label ?? noData;

  const save = () =>
    act.run(async () => {
      if (!draft.project) throw new ApiError(422, "invalid", "Some fields are invalid.", { project: "Choose the project this rule belongs to." });
      const level = (s: string) => (s.trim() === "" ? null : Number(s));
      const nan = Object.entries({ threshold: draft.threshold, critical: draft.critical }).filter(([, s]) => Number.isNaN(level(s)));
      if (nan.length) throw new ApiError(422, "invalid", "Some fields are invalid.", Object.fromEntries(nan.map(([k]) => [k, "Enter a number."])));
      const body = {
        name: draft.name,
        enabled: draft.enabled,
        signal: draft.signal,
        filters: draft.filters,
        metric: draft.signal === "metrics" ? draft.metric : "",
        agg: draft.signal === "logs" ? "count" : draft.agg,
        op: draft.op,
        threshold: level(draft.threshold),
        critical: level(draft.critical),
        windowMinutes: Number(draft.windowMinutes),
        cooldownMinutes: Number(draft.cooldownMinutes),
        forMinutes: Number(draft.forMinutes),
        noData: canLackData(draft.signal, draft.agg) ? draft.noData : "",
        channels: draft.channels,
        groupBy: draft.groupBy,
      };
      try {
        await api(draft.id ? `${base(draft.project)}/${draft.id}` : base(draft.project), { method: draft.id ? "PUT" : "POST", body });
      } catch (e) {
        // The cooldown sits in the collapsed Advanced section: open it on its error.
        if (e instanceof ApiError && (e.fields.cooldownMinutes || e.fields.noData)) setSections((s) => (s.includes("advanced") ? s : [...s, "advanced"]));
        throw e;
      }
      onSaved();
    });

  return (
    <Drawer
      size="lg"
      open
      dirty={dirty}
      onOpenChange={(v) => !v && onClose()}
      title={draft.id ? `Edit ${initial.name}` : "New alert rule"}
      description={
        picking
          ? "Start from a template; every setting can be changed next."
          : "Evaluated every minute over the window; notifies when the condition starts to hold, again after the cooldown, and when it ends."
      }
      footer={
        picking ? (
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
        ) : (
          <div className="flex w-full flex-wrap items-center gap-2">
            {!draft.id && (
              <Button variant="ghost" onClick={() => setPicking(true)}>
                Templates
              </Button>
            )}
            <Button variant="primary" type="submit" form="observe-alert-form" loading={act.busy} className="ml-auto">
              {draft.id ? "Save rule" : "Create rule"}
            </Button>
          </div>
        )
      }
    >
      {picking ? (
        <TileGroup
          label="Template"
          value={null}
          columns={2}
          items={TEMPLATES.map(({ value, label, description }) => ({ value, label, description }))}
          onValueChange={(v) => {
            const tpl = TEMPLATES.find((x) => x.value === v)!;
            // A template replaces the condition but keeps the project and the picked channels.
            setDraft({ ...initial, project: draft.project, channels: draft.channels, ...tpl.draft });
            setPicking(false);
          }}
        />
      ) : (
        <form
          id="observe-alert-form"
          className="flex flex-col gap-5"
          noValidate
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <Field label="Name" error={errors.name}>
            <Input value={draft.name} onChange={(e) => set({ name: e.target.value })} maxLength={100} />
          </Field>
          <Field label="Project" hint={draft.id ? "A rule stays in its project." : undefined} error={errors.project}>
            <Select value={draft.project} placeholder="Choose a project" onValueChange={(v) => set({ project: v })} items={projects.map((p) => ({ value: p.slug, label: p.name }))} disabled={!!draft.id} />
          </Field>
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <Field label="Signal" error={errors.signal}>
              <Select value={draft.signal} onValueChange={(v) => set({ signal: v, agg: v === "metrics" ? "avg" : "count" })} items={[...SIGNALS]} />
            </Field>
            {draft.signal === "metrics" && (
              <Field label="Metric name" error={errors.metric} hint="A metric this project sends, or type any name.">
                <Combobox
                  value={draft.metric}
                  onValueChange={(v) => set({ metric: v })}
                  onCreate={(v) => set({ metric: v.trim() })}
                  items={metricItems}
                  placeholder="e.g. http.server.request.duration"
                  emptyText="No matching metric"
                />
              </Field>
            )}
            {draft.signal !== "logs" && (
              <Field label="Aggregation" error={errors.agg}>
                <Select value={draft.agg} onValueChange={(v) => set({ agg: v })} items={draft.signal === "spans" ? SPAN_AGGS : METRIC_AGGS} />
              </Field>
            )}
          </div>
          <Field label="Filters (query string of the list page)" error={errors.filters} hint={FILTER_HINTS[draft.signal]}>
            <Input value={draft.filters} onChange={(e) => set({ filters: e.target.value })} mono />
          </Field>
          {draft.signal === "spans" && !!draft.dropped?.length && (
            <Alert tone="warn">
              Not carried over from the Traces page: {draft.dropped.join(", ")}. {DROPPED_WHY}
            </Alert>
          )}
          {draft.signal === "spans" && draft.fromTraces && /(^|&)span(Name|Kind)=/.test(draft.filters) && (
            <Alert tone="info">This rule counts matching spans, not traces: a trace with several matching spans counts each of them.</Alert>
          )}
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-[6rem_1fr_1fr]">
            <Field label="Operator" error={errors.op}>
              <Select value={draft.op} onValueChange={(v) => set({ op: v })} items={OPS} />
            </Field>
            <Field label="Warning at" error={errors.threshold}>
              <Input value={draft.threshold} onChange={(e) => set({ threshold: e.target.value })} inputMode="decimal" placeholder="None" />
            </Field>
            <Field label="Critical at" error={errors.critical}>
              <Input value={draft.critical} onChange={(e) => set({ critical: e.target.value })} inputMode="decimal" placeholder="None" />
            </Field>
            <Field label="Window (minutes)" error={errors.windowMinutes}>
              <Input value={draft.windowMinutes} onChange={(e) => set({ windowMinutes: e.target.value })} inputMode="numeric" />
            </Field>
            <Field label="For (minutes)" hint="Fires only once the condition has held this long; 0 = at once." error={errors.forMinutes} className="sm:col-span-2">
              <Input value={draft.forMinutes} onChange={(e) => set({ forMinutes: e.target.value })} inputMode="numeric" />
            </Field>
          </div>
          <p className="m-0 text-sm text-ink-2">Set one level or both. Rising from warning to critical notifies again at once; falling back does not.</p>
          <Field
            label="Alert per"
            error={errors.groupBy}
            hint={
              draft.signal === "metrics"
                ? "Each value of this key (a service or an attribute of the metric) fires, notifies and resolves on its own; at most 50 values are evaluated."
                : "Each value of this key (service.name or an attribute key, e.g. http.route) fires, notifies and resolves on its own; at most 50 values are evaluated."
            }
          >
            <Combobox
              value={draft.groupBy}
              onValueChange={(v) => set({ groupBy: v })}
              onCreate={(v) => set({ groupBy: v.trim() })}
              items={groupItems}
              placeholder="One alert for the whole rule"
              emptyText="Type an attribute key"
            />
          </Field>
          <FieldGroup label="Notify" error={errors.channels}>
            <ChannelPicker channels={channels} value={draft.channels} onChange={(ids) => set({ channels: ids })} />
          </FieldGroup>
          <Checkbox label="Enabled" checked={draft.enabled} onCheckedChange={(v) => set({ enabled: v === true })} />
          <Accordion
            multiple
            value={sections}
            onValueChange={setSections}
            items={[
              {
                value: "advanced",
                title: `Advanced: notify again after ${draft.cooldownMinutes || "?"} min${lacks ? `, without data: ${noDataLabel.toLowerCase()}` : ""}`,
                content: (
                  <div className="flex flex-col gap-4">
                    <Field label="Cooldown (minutes)" hint="While the condition holds, notify again at most this often." error={errors.cooldownMinutes}>
                      <Input value={draft.cooldownMinutes} onChange={(e) => set({ cooldownMinutes: e.target.value })} inputMode="numeric" />
                    </Field>
                    {lacks && (
                      <Field
                        label="When there is no data"
                        hint="E.g. the metric stopped reporting or no spans arrived in the window. Keep: a firing rule stays firing; Alert: notifies “No data”; OK: resolves."
                        error={errors.noData}
                      >
                        <Select value={noData} onValueChange={(v) => set({ noData: v })} items={NO_DATA} />
                      </Field>
                    )}
                  </div>
                ),
              },
            ]}
          />
          {act.message && <Alert tone="danger">{act.message}</Alert>}
        </form>
      )}
    </Drawer>
  );
}

const KINDS: Record<AlertHistoryEntry["kind"], string> = {
  firing: "Firing",
  escalated: "Escalated",
  deescalated: "Back to warning",
  no_data: "No data",
  resolved: "Resolved",
};

/** The rule's state transitions, newest first, each linking to the list page over the window it was evaluated on. */
function HistoryDrawer({ rule, onClose }: { rule: AlertRule; onClose: () => void }) {
  const o = useObserve();
  const list = useCursorList<AlertHistoryEntry>(o.api(`/alerts/${rule.id}/history`, { from: null, to: null }), "entries");
  const windowOf = (h: AlertHistoryEntry) => ({
    from: new Date(Date.parse(h.at) - rule.windowMinutes * 60e3).toISOString(),
    to: h.at,
    range: null,
    project: rule.project,
  });
  const columns: Column<AlertHistoryEntry>[] = [
    { id: "at", header: "Time", sortValue: (h) => h.at, firstSort: "desc", cell: (h) => <Link to={listHref(o, rule, windowOf(h))} className="text-accent-text hover:underline">{fmtDateTime(h.at)}</Link> },
    ...(rule.groupBy
      ? [{ id: "group", header: "Group", hideable: true, sortValue: (h: AlertHistoryEntry) => h.group, cell: (h: AlertHistoryEntry) => <span className="block max-w-48 truncate font-mono text-sm" title={groupName(rule.groupBy, h.group)}>{groupName(rule.groupBy, h.group)}</span> }]
      : []),
    {
      id: "kind",
      header: "Event",
      hideable: true,
      sortValue: (h) => h.kind,
      cell: (h) => (
        <Badge tone={h.kind === "resolved" ? "ok" : h.kind === "no_data" || h.level === "warning" ? "warn" : "danger"}>
          {KINDS[h.kind]}
          {h.level && h.kind === "firing" ? `: ${h.level}` : ""}
        </Badge>
      ),
    },
    { id: "value", header: "Value", numeric: true, hideable: true, sortValue: (h) => h.value, cell: (h) => fmtNum(h.value) },
    { id: "threshold", header: "Threshold", numeric: true, hideable: true, hideBelow: "sm", sortValue: (h) => h.threshold, cell: (h) => (h.threshold === null ? "–" : `${rule.op} ${fmtNum(h.threshold)}`) },
  ];
  return (
    <Drawer size="lg" open onOpenChange={(v) => !v && onClose()} title={`History of ${rule.name}`} description={`${condition(rule)}. Kept 90 days, at most 500 entries.`}>
      <div className="flex flex-col gap-3">
        <DataTable
          label="Alert history"
          rows={list.rows}
          columns={columns}
          getRowId={(h) => h.id}
          state={list.state}
          error={list.error?.message}
          onRetry={list.reload}
          pageSize={100}
          toolbar={
            <div className="flex flex-wrap gap-2">
              <AiActions org={o.org.slug} prompt="analyze" target={mcpTarget(`${window.location.origin}/${o.org.slug}/observe/alerts?rule=${rule.id}`)} size="sm" />
              <CopyForAI size="sm" getText={() => alertHistoryMarkdown(rule, condition(rule), list.rows)} />
            </div>
          }
          empty={{ title: "No transitions yet", description: "Entries appear when the rule fires, escalates, reports no data or resolves." }}
        />
        <LoadMore list={list} />
      </div>
    </Drawer>
  );
}
