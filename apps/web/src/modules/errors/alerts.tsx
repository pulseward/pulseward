// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent, type ReactNode } from "react";
import { textLink } from "@/kernel/entity-link";
import { Link } from "react-router";
import { BellRing, BellOff, FlaskConical, Plus, Trash2 } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { NumberInput } from "@a31labs/rax/number-input";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field, FieldError } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { TileGroup } from "@a31labs/rax/tile-group";
import { useUnsaved } from "@/kernel/unsaved";
import { api, ApiError, orgPath } from "@/kernel/api";
import { numOrNull, numText } from "@/kernel/format";
import { ChannelPicker, NoChannels, SilenceHint, useChannels, type Channels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";
import { useTenant } from "@/kernel/context";
import { capitalize, LEVELS, useApi, useErrors, useParam } from "./lib";
import type { Level } from "./types";

// Mirrors apps/server/modules/errors/alert_api.go.
export type TriggerType = "new_issue" | "regression" | "escalating" | "new_release" | "frequency" | "users" | "volume" | "spike" | "reminder" | "feedback";
export type Trigger = { type: TriggerType; count?: number; minutes?: number; factor?: number; hours?: number };
export type AlertFilters = {
  environment: string;
  minLevel: Level | "";
  /** Exact version, "latest" or "" (any). */
  release: string;
  tags: { key: string; value: string }[];
  contains: string;
  issueType: string;
  assigned: "" | "assigned" | "unassigned";
};
export type AlertRule = {
  id: string;
  name: string;
  enabled: boolean;
  /** Project slugs; empty = every project. */
  projects: string[];
  triggers: Trigger[];
  filters: AlertFilters;
  /** Notification channel IDs (core/notify). */
  channels: string[];
  assignTo: string | null;
  cooldownMinutes: number;
  issueCooldownMinutes: number;
  mutedUntil: string | null;
  lastFiredAt: string | null;
  legacyTargets: number;
  createdAt: string;
  updatedAt: string;
};
type DryRunResult = { type: TriggerType; fires: number; note?: string };
/** The part of core/notify's channel this page needs. */

export const MANAGE = "errors.settings.manage";

/** Trigger types with their label and parameters, in the server's evaluation order. */
export const TRIGGERS: { type: TriggerType; label: string; params: ("count" | "minutes" | "factor" | "hours")[]; defaults: Omit<Trigger, "type"> }[] = [
  { type: "new_issue", label: "A new issue is created", params: [], defaults: {} },
  { type: "regression", label: "A resolved or ignored issue comes back (regression)", params: [], defaults: {} },
  { type: "escalating", label: "An ignored or regressed issue escalates", params: ["count", "minutes"], defaults: { count: 100, minutes: 60 } },
  { type: "new_release", label: "An issue appears in a release for the first time", params: [], defaults: {} },
  { type: "frequency", label: "An issue gets many events", params: ["count", "minutes"], defaults: { count: 100, minutes: 60 } },
  { type: "users", label: "An issue affects many users", params: ["count", "minutes"], defaults: { count: 10, minutes: 60 } },
  { type: "volume", label: "Total events of matching issues are high", params: ["count", "minutes"], defaults: { count: 1000, minutes: 60 } },
  { type: "spike", label: "Events spike compared to the previous window", params: ["factor", "minutes", "count"], defaults: { factor: 3, minutes: 60, count: 50 } },
  { type: "reminder", label: "An issue stays unresolved with ongoing events (reminder)", params: ["hours"], defaults: { hours: 24 } },
  { type: "feedback", label: "A user sends feedback (only on its own, without filters)", params: [], defaults: {} },
];

/** Starting points for a new rule: triggers plus the few settings that belong to them. */
export const TEMPLATES: { value: string; label: string; description: string; name: string; triggers: Trigger[]; minLevel?: Level; cooldownMinutes?: number }[] = [
  { value: "new_issues", label: "New issues", description: "When an issue is seen for the first time.", name: "New issues", triggers: [{ type: "new_issue" }] },
  { value: "regressions", label: "Regressions", description: "When a resolved or ignored issue comes back.", name: "Regressions", triggers: [{ type: "regression" }] },
  {
    value: "spike",
    label: "Error spike",
    description: "Errors triple compared to the previous hour (at least 50 events).",
    name: "Error spike",
    triggers: [{ type: "spike", factor: 3, minutes: 60, count: 50 }],
    minLevel: "error",
  },
  {
    value: "volume",
    label: "High volume",
    description: "More than 1000 events in an hour, at most hourly.",
    name: "High volume",
    triggers: [{ type: "volume", count: 1000, minutes: 60 }],
    cooldownMinutes: 60,
  },
  {
    value: "escalating",
    label: "Escalating",
    description: "An ignored or regressed issue gets more than 100 events in an hour.",
    name: "Escalating issues",
    triggers: [{ type: "escalating", count: 100, minutes: 60 }],
  },
  {
    value: "feedback",
    label: "User feedback",
    description: "Each report from the feedback widget or crash report dialog.",
    name: "User feedback",
    triggers: [{ type: "feedback" }],
  },
  {
    value: "custom",
    label: "Custom",
    description: "New issues and regressions to start with; pick any triggers and filters.",
    name: "",
    triggers: [{ type: "new_issue" }, { type: "regression" }],
  },
];

/** One short phrase per trigger. */
export function triggerText(t: Trigger) {
  switch (t.type) {
    case "new_issue":
      return "New issue";
    case "regression":
      return "Regression";
    case "escalating":
      return `Escalating: > ${t.count} events in ${t.minutes} min`;
    case "new_release":
      return "New in a release";
    case "frequency":
      return `> ${t.count} events in ${t.minutes} min`;
    case "users":
      return `> ${t.count} users in ${t.minutes} min`;
    case "volume":
      return `Volume > ${t.count} in ${t.minutes} min`;
    case "spike":
      return `Spike ${t.factor}x in ${t.minutes} min (min ${t.count})`;
    case "reminder":
      return `Unresolved > ${t.hours} h`;
    case "feedback":
      return "User feedback";
  }
}

/** One line describing a rule's filters ("" = none). */
export function filterText(f: AlertFilters) {
  return [
    f.environment && `env ${f.environment}`,
    f.minLevel && `${f.minLevel} or worse`,
    f.release && (f.release === "latest" ? "latest release" : `release ${f.release}`),
    ...f.tags.map((t) => (t.value ? `${t.key}:${t.value}` : `has ${t.key}`)),
    f.contains && `contains "${f.contains}"`,
    f.issueType && `type ${f.issueType}`,
    f.assigned,
  ]
    .filter(Boolean)
    .join(", ");
}

const muted = (r: AlertRule) => !!r.mutedUntil && new Date(r.mutedUntil) > new Date();

function RuleStatus({ r }: { r: AlertRule }) {
  if (!r.enabled) return <Badge tone="idle">Disabled</Badge>;
  if (muted(r)) return <Badge tone="warn">Muted</Badge>;
  return <Badge tone="ok">Active</Badge>;
}

/** Org-wide alert rules. The open rule lives in `?rule=<id|new>`, so an edit link can be shared. */
export function AlertsPage() {
  const e = useErrors();
  const { params, set } = useParam();
  const can = e.can(MANAGE);
  const rules = useApi<{ rules: AlertRule[]; issueHourlyCap: number }>(can ? e.api("/alerts/rules") : null);
  const channels = useChannels();
  const open = params.get("rule");
  const editing = open === "new" ? null : rules.data?.rules.find((r) => r.id === open);
  const setOpen = (id: string | null) => set({ rule: id });
  const settings = `/${e.org.slug}/settings/notifications`;

  if (!can)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<BellRing />} title="Alerts" />
        <Panel>
          <EmptyState title="No access to alerts" description="Ask an admin to set up alerts or to grant you access." />
        </Panel>
      </div>
    );

  const columns: Column<AlertRule>[] = [
    {
      id: "name",
      header: "Rule",
      sortValue: (r) => r.name,
      cell: (r) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={r.name}>
            {r.name}
          </span>
          <span className="truncate text-sm font-normal text-ink-2" title={r.triggers.map(triggerText).join(" · ")}>{r.triggers.map(triggerText).join(" · ")}</span>
        </span>
      ),
    },
    { id: "status", header: "Status", cell: (r) => <RuleStatus r={r} />, sortValue: (r) => (!r.enabled ? "Disabled" : muted(r) ? "Muted" : "Active"), hideable: true },
    {
      id: "scope",
      header: "Projects and filters",
      sortValue: (r) => (r.projects.length ? r.projects.join(", ") : "All projects"),
      hideable: true,
      cell: (r) => (
        <span className="flex max-w-56 flex-col text-sm">
          <span className="truncate" title={r.projects.length ? r.projects.join(", ") : undefined}>{r.projects.length ? r.projects.join(", ") : "All projects"}</span>
          {filterText(r.filters) && <span className="truncate text-ink-2" title={filterText(r.filters)}>{filterText(r.filters)}</span>}
        </span>
      ),
    },
    {
      id: "channels",
      header: "Notifies",
      sortValue: (r) => r.channels.map(channels.name).join(", "),
      hideable: true,
      cell: (r) => (
        <span className="flex max-w-48 flex-col text-sm" onClick={(ev) => ev.stopPropagation()}>
          {r.channels.map((id) => (
            <Link key={id} to={`${settings}?channel=${id}#deliveries`} className={`truncate ${textLink}`} title={channels.name(id)}>
              {channels.name(id)}
            </Link>
          ))}
          {r.legacyTargets > 0 && <span className="text-danger-ink">{r.legacyTargets} old webhook(s) not migrated</span>}
        </span>
      ),
    },
    { id: "fired", header: "Last fired", sortValue: (r) => r.lastFiredAt, firstSort: "desc", hideable: true, cell: (r) => (r.lastFiredAt ? <RelativeTime date={r.lastFiredAt} /> : <span className="text-ink-2">Never</span>) },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<BellRing />}
        title="Alerts"
        actions={
          <Button variant="primary" onClick={() => setOpen("new")}>
            <Plus aria-hidden /> New alert rule
          </Button>
        }
      />
      <SilenceHint source="errors" />
      <NoChannels channels={channels} />
      <DataTable
        title="Rules"
        description={
          e.project
            ? `Rules that cover ${e.project.name}. Deliveries are in the notification log.`
            : "Rules cover every project or the projects they list. Deliveries are in the notification log."
        }
        actions={
          <ButtonLink href={`${settings}#deliveries`} size="sm">
            Delivery log
          </ButtonLink>
        }
        label="Alert rules"
        rows={rules.data?.rules ?? []}
        columns={columns}
        getRowId={(r) => r.id}
        state={rules.state}
        error={rules.error?.message}
        onRetry={rules.reload}
        pageSize={1000}
        rowHref={(r) => `?rule=${r.id}`}
        onRowNavigate={(h) => setOpen(new URLSearchParams(h.slice(1)).get("rule"))}
        empty={{
          title: "No alert rules",
          description: "Create a rule to get notified about new issues, regressions and spikes.",
          action: (
            <Button variant="primary" onClick={() => setOpen("new")}>
              New rule
            </Button>
          ),
        }}
      />
      {(open === "new" || editing) && (
        <RuleDrawer
          key={open}
          rule={editing ?? null}
          channels={channels}
          issueHourlyCap={rules.data?.issueHourlyCap ?? 0}
          onClose={() => setOpen(null)}
          onSaved={(id) => {
            rules.reload();
            setOpen(id);
          }}
          onDeleted={() => {
            rules.reload();
            setOpen(null);
          }}
        />
      )}
    </div>
  );
}

const numberInput = (value: string, onChange: (v: string) => void, props: { min?: number; max?: number; step?: number } = {}) => (
  <NumberInput value={numOrNull(value)} onValueChange={(v) => onChange(numText(v))} {...props} />
);

const PARAM_LABEL = { count: "More than", minutes: "Within (minutes)", factor: "Factor (x previous)", hours: "Unresolved for (hours)" } as const;

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <fieldset className="m-0 flex flex-col gap-3 border-0 p-0">
      <legend className="mb-2 p-0 font-semibold">{title}</legend>
      {children}
    </fieldset>
  );
}

/** Per-issue triggers count stored events, of which an issue gets at most `cap` per hour (0 = no cap). */
export function capHint(type: TriggerType, d: { count: string; minutes: string }, cap: number): string | undefined {
  if (!cap || !["frequency", "users", "escalating"].includes(type)) return undefined;
  if (Number(d.count) < cap * Math.max(1, Number(d.minutes) / 60)) return undefined;
  return `This may never fire: at most ${cap.toLocaleString("en")} events per issue are stored each hour (PULSEWARD_ERRORS_ISSUE_HOURLY_CAP).`;
}

type TriggerDraft = Record<TriggerType, { on: boolean; count: string; minutes: string; factor: string; hours: string }>;

/** The form's trigger state for the given triggers (the rest off, with their defaults). */
function triggerDraft(on: Trigger[]): TriggerDraft {
  const d = {} as TriggerDraft;
  for (const t of TRIGGERS) {
    const cur = on.find((x) => x.type === t.type);
    const v = { ...t.defaults, ...cur };
    d[t.type] = { on: !!cur, count: String(v.count ?? ""), minutes: String(v.minutes ?? ""), factor: String(v.factor ?? ""), hours: String(v.hours ?? "") };
  }
  return d;
}

const NO_FILTERS: AlertFilters = { environment: "", minLevel: "", release: "", tags: [], contains: "", issueType: "", assigned: "" };

const ADVANCED_FIELDS = ["assignTo", "issueCooldownMinutes", "cooldownMinutes"];

function RuleDrawer({
  rule,
  channels,
  issueHourlyCap,
  onClose,
  onSaved,
  onDeleted,
}: {
  rule: AlertRule | null;
  channels: Channels;
  issueHourlyCap: number;
  onClose: () => void;
  onSaved: (id: string) => void;
  onDeleted: () => void;
}) {
  const e = useErrors();
  // Writes go without the view's project filter: the rule names its projects itself.
  const base = `${orgPath(e.org.slug)}/errors/alerts`;
  const manageable = useTenant().projectsWith(MANAGE);
  const members = useApi<{ members: { userId: string; name: string; email: string }[] }>(
    e.can("tenancy.members.view") ? `${orgPath(e.org.slug)}/members` : null,
  );
  const [name, setName] = useState(rule?.name ?? "");
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [scope, setScope] = useState<string[]>(rule?.projects ?? (e.project ? [e.project.slug] : []));
  // Separate from `scope`: an empty explicit selection must not read as "all projects".
  const [allProjects, setAllProjects] = useState(scope.length === 0);
  const [triggers, setTriggers] = useState<TriggerDraft>(() => triggerDraft(rule?.triggers ?? TEMPLATES.find((t) => t.value === "custom")!.triggers));
  // A new rule starts with a template; filters and advanced options stay collapsed until needed.
  const [picking, setPicking] = useState(!rule);
  const [sections, setSections] = useState<string[]>([]);
  const [filters, setFilters] = useState<AlertFilters>(
    rule?.filters ?? { ...NO_FILTERS, environment: e.environment ?? "" },
  );
  const [picked, setPicked] = useState<string[]>(rule?.channels ?? []);
  const [assignTo, setAssignTo] = useState(rule?.assignTo ?? "");
  const [issueCooldown, setIssueCooldown] = useState(String(rule?.issueCooldownMinutes ?? 30));
  const [ruleCooldown, setRuleCooldown] = useState(String(rule?.cooldownMinutes ?? 0));
  const act = useAction();
  const busy = act.running;
  const [dry, setDry] = useState<DryRunResult[] | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [mutedUntil, setMutedUntil] = useState(rule?.mutedUntil ?? null);

  const fields = act.fields;
  const setTrigger = (t: TriggerType, patch: Partial<TriggerDraft[TriggerType]>) => setTriggers((d) => ({ ...d, [t]: { ...d[t], ...patch } }));
  const setFilter = (patch: Partial<AlertFilters>) => setFilters((f) => ({ ...f, ...patch }));
  // Field errors are keyed by the index in the sent triggers array.
  const sentTypes = TRIGGERS.filter((t) => triggers[t.type].on).map((t) => t.type);

  // Thrown inside save and dry run (body() also renders summaries, so it must not throw).
  const checkProjects = () => {
    if (!allProjects && scope.length === 0) throw new ApiError(422, "invalid", "Some fields are invalid.", { projects: "pick at least one project" });
  };
  // Filters and "assign to" do not apply to user feedback, so they are not sent with it.
  const feedback = triggers.feedback.on;
  const body = () => ({
    name,
    enabled,
    projects: allProjects ? [] : scope,
    triggers: TRIGGERS.filter((t) => triggers[t.type].on).map((t) => {
      const out: Trigger = { type: t.type };
      for (const p of t.params) out[p] = Number(triggers[t.type][p]);
      return out;
    }),
    filters: feedback ? NO_FILTERS : { ...filters, tags: filters.tags.filter((t) => t.key.trim() || t.value.trim()) },
    channels: picked,
    assignTo: feedback ? null : assignTo || null,
    issueCooldownMinutes: Number(issueCooldown),
    cooldownMinutes: Number(ruleCooldown),
  });

  const run = (kind: "save" | "dry" | "mute", fn: () => Promise<void>) =>
    act.run(async () => {
      try {
        await fn();
      } catch (err) {
        // Open the collapsed sections that hold a field error.
        const keys = err instanceof ApiError ? Object.keys(err.fields) : [];
        const open = [keys.some((k) => k.startsWith("filters.")) && "filters", keys.some((k) => ADVANCED_FIELDS.includes(k)) && "advanced"].filter(
          (x): x is string => !!x,
        );
        if (open.length) setSections((s) => [...new Set([...s, ...open])]);
        throw err;
      }
    }, kind);
  const save = (ev?: FormEvent) => {
    ev?.preventDefault();
    void run("save", async () => {
      checkProjects();
      const res = await api<{ rule: AlertRule }>(`${base}/rules${rule ? `/${rule.id}` : ""}`, { method: rule ? "PUT" : "POST", body: body() });
      onSaved(res.rule.id);
    });
  };
  const dryRun = () =>
    void run("dry", async () => {
      setDry(null);
      checkProjects();
      setDry((await api<{ results: DryRunResult[] }>(`${base}/dry-run`, { method: "POST", body: body() })).results);
    });
  const mute = (minutes: number) =>
    void run("mute", async () => {
      const res = await api<{ rule: AlertRule }>(`${base}/rules/${rule!.id}/mute`, { method: "POST", body: { minutes } });
      setMutedUntil(res.rule.mutedUntil);
    });

  const generalError = act.message;
  const triggerError = (t: TriggerType, p: string): string | undefined =>
    sentTypes.includes(t) ? fields[`triggers.${sentTypes.indexOf(t)}.${p}`] : undefined;
  const isMuted = !!mutedUntil && new Date(mutedUntil) > new Date();
  const applyTemplate = (value: string) => {
    const t = TEMPLATES.find((x) => x.value === value)!;
    setName(t.name);
    setTriggers(triggerDraft(t.triggers));
    setFilter({ minLevel: t.minLevel ?? "" });
    setRuleCooldown(String(t.cooldownMinutes ?? 0));
    setPicking(false);
  };
  const activeFilters = filterText(body().filters);
  const dirty = useUnsaved(body(), picking ? "template" : "form") && !picking;

  const mutePanel = rule && (
    <div className="flex flex-wrap items-center gap-2" aria-live="polite">
      {isMuted ? (
        <>
          <Badge tone="warn">
            <BellOff aria-hidden className="size-4" /> Muted
          </Badge>
          <span className="text-sm text-ink-2">
            until <RelativeTime date={mutedUntil!} />
          </span>
          <Button size="sm" onClick={() => mute(0)} loading={busy === "mute"}>
            Unmute
          </Button>
        </>
      ) : (
        <>
          <span className="text-sm text-ink-2">Mute for</span>
          {[
            [60, "1 h"],
            [480, "8 h"],
            [1440, "1 day"],
            [10080, "1 week"],
          ].map(([m, l]) => (
            <Button key={m} size="sm" onClick={() => mute(m as number)} disabled={busy === "mute"}>
              {l}
            </Button>
          ))}
        </>
      )}
    </div>
  );

  return (
    <Drawer
      size="lg"
      open
      dirty={dirty}
      onOpenChange={(o) => !o && onClose()}
      title={rule ? "Edit alert rule" : "New alert rule"}
      description={picking ? "Start from a template; every setting can be changed next." : "Triggers are alternatives; filters must all match."}
      footer={
        picking ? (
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
        ) : (
          <div className="flex w-full flex-wrap items-center gap-2">
            {rule && <IconButton label="Delete rule" icon={<Trash2 />} variant="ghost" onClick={() => setConfirmDelete(true)} />}
            {!rule && (
              <Button variant="ghost" onClick={() => setPicking(true)}>
                Templates
              </Button>
            )}
            <Button onClick={dryRun} loading={busy === "dry"} disabled={busy !== null && busy !== "dry"} className="mr-auto">
              <FlaskConical aria-hidden /> Dry run
            </Button>
            <Button variant="primary" type="submit" form="alert-rule-form" loading={busy === "save"} disabled={busy !== null && busy !== "save"}>
              Save rule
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
          onValueChange={applyTemplate}
        />
      ) : (
        <form id="alert-rule-form" onSubmit={save} className="flex flex-col gap-6" noValidate>
          <Field label="Name" error={fields.name}>
            <Input value={name} onChange={(ev) => setName(ev.target.value)} maxLength={100} placeholder="Production errors" autoFocus />
          </Field>
          <Checkbox label="Enabled" checked={enabled} onCheckedChange={(c) => setEnabled(c)} />
          {isMuted && mutePanel}

          <Section title="Send a notification when">
            {TRIGGERS.map((t) => (
              <div key={t.type} className="flex flex-col gap-3">
                <Checkbox label={t.label} checked={triggers[t.type].on} onCheckedChange={(c) => setTrigger(t.type, { on: c })} />
                {triggers[t.type].on && t.params.length > 0 && (
                  <div className="grid grid-cols-1 gap-3 pl-7 sm:grid-cols-2">
                    {t.params.map((p) => (
                      <Field
                        key={p}
                        label={t.type === "spike" && p === "count" ? "At least (events)" : PARAM_LABEL[p]}
                        hint={p === "count" ? capHint(t.type, triggers[t.type], issueHourlyCap) : undefined}
                        error={triggerError(t.type, p)}
                      >
                        {numberInput(triggers[t.type][p], (v) => setTrigger(t.type, { [p]: v }), p === "factor" ? { min: 1.1, step: 0.1 } : { min: 1 })}
                      </Field>
                    ))}
                  </div>
                )}
                {triggerError(t.type, "type") && <Alert tone="danger">{capitalize(triggerError(t.type, "type") ?? "")}.</Alert>}
              </div>
            ))}
            {fields.triggers && <Alert tone="danger">{capitalize(fields.triggers)}.</Alert>}
          </Section>

          <Section title="Projects">
            <Checkbox label="All projects (also ones added later)" checked={allProjects} onCheckedChange={setAllProjects} />
            {!allProjects && (
              <div className="flex flex-col gap-2 pl-7">
                {manageable.map((p) => (
                  <Checkbox
                    key={p.slug}
                    label={p.name}
                    checked={scope.includes(p.slug)}
                    onCheckedChange={(c) => setScope((s) => (c ? [...s, p.slug] : s.filter((x) => x !== p.slug)))}
                  />
                ))}
              </div>
            )}
            {fields.projects && <Alert tone="danger">{capitalize(fields.projects)}.</Alert>}
          </Section>

          <Section title="Notify">
            <ChannelPicker channels={channels} value={picked} onChange={setPicked} />
            <FieldError>{fields.channels && `${capitalize(fields.channels)}.`}</FieldError>
          </Section>

          <Accordion
            multiple
            value={sections}
            onValueChange={setSections}
            items={[
              ...(feedback
                ? []
                : [
                  {
                    value: "filters",
                    title: activeFilters ? `Filters: ${activeFilters}` : "Filters: all events",
                    content: (
                      <div className="flex flex-col gap-4">
                        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                          <Field label="Environment" hint="Empty: any." error={fields["filters.environment"]}>
                            <Input value={filters.environment} onChange={(ev) => setFilter({ environment: ev.target.value })} placeholder="production" />
                          </Field>
                          <Field label="Level" error={fields["filters.minLevel"]}>
                            <Select
                              value={filters.minLevel}
                              onValueChange={(v) => setFilter({ minLevel: v as Level })}
                              items={[{ value: "", label: "Any level" }, ...LEVELS.map((l) => ({ value: l, label: `${capitalize(l)} or worse` }))]}
                            />
                          </Field>
                          <Field label="Release" hint={'A version, or "latest" for each project\'s newest.'} error={fields["filters.release"]}>
                            <Input mono value={filters.release} onChange={(ev) => setFilter({ release: ev.target.value })} placeholder="latest" />
                          </Field>
                          <Field label="Issue type" hint="Exception type." error={fields["filters.issueType"]}>
                            <Input mono value={filters.issueType} onChange={(ev) => setFilter({ issueType: ev.target.value })} placeholder="TypeError" />
                          </Field>
                          <Field label="Title or message contains" error={fields["filters.contains"]}>
                            <Input value={filters.contains} onChange={(ev) => setFilter({ contains: ev.target.value })} placeholder="payment" />
                          </Field>
                          <Field label="Assignment" error={fields["filters.assigned"]}>
                            <Select
                              value={filters.assigned}
                              onValueChange={(v) => setFilter({ assigned: v as AlertFilters["assigned"] })}
                              items={[
                                { value: "", label: "Assigned or not" },
                                { value: "unassigned", label: "Unassigned" },
                                { value: "assigned", label: "Assigned" },
                              ]}
                            />
                          </Field>
                        </div>
                        <div className="flex flex-col gap-3">
                          <span className="text-sm text-ink-2">Tags (incl. browser, os, country, url, user). An empty value matches any value.</span>
                          {filters.tags.map((t, i) => (
                            <div key={i} className="flex items-start gap-2">
                              <div className="grid min-w-0 flex-1 grid-cols-1 gap-2 sm:grid-cols-2">
                              <Field label={`Tag ${i + 1} key`} error={fields[`filters.tags.${i}.key`]} className="min-w-0">
                                <Input mono placeholder="e.g. browser" value={t.key} onChange={(ev) => setFilter({ tags: filters.tags.map((x, j) => (j === i ? { ...x, key: ev.target.value } : x)) })} />
                              </Field>
                              <Field label="Value" error={fields[`filters.tags.${i}.value`]} className="min-w-0">
                                <Input mono placeholder="e.g. Chrome" value={t.value} onChange={(ev) => setFilter({ tags: filters.tags.map((x, j) => (j === i ? { ...x, value: ev.target.value } : x)) })} />
                              </Field>
                              </div>
                              <IconButton
                                label={`Remove tag ${i + 1}`}
                                icon={<Trash2 />}
                                variant="ghost"
                                className="mt-7"
                                onClick={() => setFilter({ tags: filters.tags.filter((_, j) => j !== i) })}
                              />
                            </div>
                          ))}
                          {filters.tags.length < 10 && (
                            <div>
                              <Button size="sm" onClick={() => setFilter({ tags: [...filters.tags, { key: "", value: "" }] })}>
                                <Plus aria-hidden /> Add tag
                              </Button>
                            </div>
                          )}
                        </div>
                      </div>
                    ),
                  },
                  ]),
              {
                value: "advanced",
                title: feedback ? (rule ? "Advanced: limits, mute" : "Advanced: limits") : rule ? "Advanced: assignment, limits, mute" : "Advanced: assignment, limits",
                content: (
                  <div className="flex flex-col gap-4">
                    {!feedback && (
                      <Field label="Also assign the issue to" hint="Only unassigned issues; issue triggers only." error={fields.assignTo}>
                        <Select
                          value={assignTo}
                          onValueChange={setAssignTo}
                          items={[
                            { value: "", label: "Nobody" },
                            ...(members.data?.members ?? []).map((m) => ({ value: m.userId, label: m.name || m.email })),
                            ...(assignTo && !members.data?.members.some((m) => m.userId === assignTo) ? [{ value: assignTo, label: "Current assignee" }] : []),
                          ]}
                        />
                      </Field>
                    )}
                    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                      {!feedback && (
                        <Field label="Per issue at most every" hint="minutes" error={fields.issueCooldownMinutes}>
                          {numberInput(issueCooldown, setIssueCooldown, { min: 1, max: 10080 })}
                        </Field>
                      )}
                      <Field label="Whole rule at most every" hint="minutes, 0 = no limit" error={fields.cooldownMinutes}>
                        {numberInput(ruleCooldown, setRuleCooldown, { min: 0, max: 10080 })}
                      </Field>
                    </div>
                    {rule && !isMuted && mutePanel}
                  </div>
                ),
              },
            ]}
          />

          {dry && (
            <Alert tone="info" title="In the last 24 hours this rule would have notified">
              <ul className="m-0 flex list-none flex-col gap-1 p-0">
                {dry.map((d) => (
                  <li key={d.type}>
                    {triggerText(body().triggers.find((t) => t.type === d.type) ?? { type: d.type })}:{" "}
                    <strong>{d.fires}×</strong>
                    {d.note && <span className="text-ink-2"> ({d.note})</span>}
                  </li>
                ))}
              </ul>
            </Alert>
          )}
          {generalError && <Alert tone="danger">{generalError}</Alert>}
        </form>
      )}
      {rule && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={`Delete "${rule.name}"?`}
          description="The rule stops sending notifications."
          confirmLabel="Delete rule"
          onConfirm={async () => {
            await api(`${base}/rules/${rule.id}`, { method: "DELETE" });
            onDeleted();
          }}
        />
      )}
    </Drawer>
  );
}
