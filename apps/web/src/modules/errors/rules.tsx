// SPDX-License-Identifier: AGPL-3.0-only

import { useMemo, useState, type FormEvent } from "react";
import { ArrowDown, ArrowUp, ListChecks, Plus, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { TagInput } from "@a31labs/rax/tag-input";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { ListSkeleton, useAction } from "@/kernel/data";
import { LoadError, useApi, useProjectErrors } from "./lib";
import type { AutoResolve, GroupingRule } from "./types";

/** Per-project rules for issues: when inactive ones resolve themselves, and which events belong together. */
export function IssueRulesPage() {
  const e = useProjectErrors();
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader icon={<ListChecks />} title={`Issue rules of ${e.project.name}`} description="How this project's issues are kept in order automatically." />
      <AutoResolvePanel key={`resolve-${e.project.slug}`} path={`${e.projectApi}/auto-resolve`} />
      <GroupingPanel key={`grouping-${e.project.slug}`} path={`${e.projectApi}/grouping`} />
    </div>
  );
}

function AutoResolvePanel({ path }: { path: string }) {
  const res = useApi<AutoResolve>(path);
  const [edit, setEdit] = useState<{ on: boolean; days: string } | null>(null);
  const act = useAction();
  const toast = useToast();
  const { on, days } = edit ?? { on: !!res.data?.days, days: String(res.data?.days || 14) };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    void act.run(async () => {
      await api(path, { method: "PUT", body: { days: on ? Number(days) : 0 } });
      setEdit(null);
      res.reload();
      toast.show({ title: on ? `Issues resolve after ${days} days without events` : "Auto-resolve is off", tone: "ok", duration: 4000 });
    });
  };
  if (res.error) return <LoadError title="Could not load the auto-resolve setting" error={res.error} retry={res.reload} />;
  return (
    <form onSubmit={submit}>
      <Panel
        title="Auto-resolve"
        description="Resolves unresolved issues that had no new event for a while. If one comes back, it is reopened as a regression and your alert rules fire. Ignored issues stay ignored."
        footer={
          <Button variant="primary" type="submit" loading={act.busy} disabled={!res.data}>
            Save
          </Button>
        }
      >
        {!res.data ? (
          <ListSkeleton rows={2} />
        ) : (
          <div className="flex flex-col gap-4">
            {act.message && <Alert tone="danger">{act.message}</Alert>}
            <Switch label="Resolve inactive issues" checked={on} onCheckedChange={(v) => setEdit({ on: v, days })} />
            {on && (
              <Field label="Days without a new event" error={act.field("days")} hint="1 to 365. The first run may resolve many old issues at once.">
                <Input type="number" min={1} max={365} required value={days} onChange={(ev) => setEdit({ on, days: ev.target.value })} className="max-w-32" />
              </Field>
            )}
          </div>
        )}
      </Panel>
    </form>
  );
}

const ATTRIBUTES: { value: GroupingRule["attribute"]; label: string; placeholder: string }[] = [
  { value: "message", label: "Message", placeholder: "*timed out*" },
  { value: "type", label: "Error type", placeholder: "ApiError" },
  { value: "transaction", label: "Transaction", placeholder: "/checkout/*" },
];

/** A rule while editing: `id` keeps its inputs in place when rules move. */
type Draft = GroupingRule & { id: number };

let lastId = 0;
const draft = (r: GroupingRule): Draft => ({ ...r, id: ++lastId });

function GroupingPanel({ path }: { path: string }) {
  const res = useApi<{ rules: GroupingRule[] }>(path);
  const [edit, setEdit] = useState<Draft[] | null>(null);
  const act = useAction();
  const toast = useToast();
  const saved = useMemo(() => res.data?.rules.map(draft), [res.data]);
  const rules = edit ?? saved ?? [];
  const set = (i: number, change: Partial<GroupingRule>) => setEdit(rules.map((r, j) => (j === i ? { ...r, ...change } : r)));
  const move = (i: number, to: number) => {
    const next = [...rules];
    next.splice(to, 0, ...next.splice(i, 1));
    setEdit(next);
  };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    void act.run(async () => {
      await api(path, { method: "PUT", body: { rules: rules.map(({ attribute, pattern, fingerprint }) => ({ attribute, pattern, fingerprint })) } });
      setEdit(null);
      res.reload();
      toast.show({ title: "Grouping rules saved", tone: "ok", duration: 4000 });
    });
  };
  if (res.error) return <LoadError title="Could not load the grouping rules" error={res.error} retry={res.reload} />;
  return (
    <form onSubmit={submit}>
      <Panel
        title="Grouping"
        description="Decides which events form one issue when the default grouping (error type and stack trace) splits or mixes them. The first matching rule wins, also over a fingerprint set in the SDK. Applies to new events only: stored events stay in their issue, so a matching error may open a new one."
        footer={
          <Button variant="primary" type="submit" loading={act.busy} disabled={!res.data || !edit}>
            Save
          </Button>
        }
      >
        {!res.data ? (
          <ListSkeleton rows={3} />
        ) : (
          <div className="flex flex-col gap-4">
            {act.message && <Alert tone="danger">{act.message}</Alert>}
            {rules.length === 0 && <p className="m-0 text-ink-2">No rules: events are grouped by error type and stack trace, or by the fingerprint the SDK sends.</p>}
            {rules.length > 0 && (
              <ol className="m-0 flex list-none flex-col gap-6 p-0">
                {rules.map((r, i) => (
                  <li key={r.id} aria-label={`Rule ${i + 1}`} className="flex min-w-0 flex-col gap-3">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-sm font-semibold">Rule {i + 1}</span>
                      <span className="flex gap-1">
                        <IconButton variant="ghost" size="sm" icon={<ArrowUp aria-hidden />} label={`Move rule ${i + 1} up`} disabled={i === 0} onClick={() => move(i, i - 1)} />
                        <IconButton variant="ghost" size="sm" icon={<ArrowDown aria-hidden />} label={`Move rule ${i + 1} down`} disabled={i === rules.length - 1} onClick={() => move(i, i + 1)} />
                        <IconButton variant="ghost" size="sm" icon={<Trash2 aria-hidden />} label={`Remove rule ${i + 1}`} onClick={() => setEdit(rules.filter((x) => x !== r))} />
                      </span>
                    </div>
                    <div className="grid gap-3 sm:grid-cols-[12rem_1fr]">
                      <Field label="When the" error={act.field(`rules.${i}.attribute`)}>
                        <Select items={ATTRIBUTES.map(({ value, label }) => ({ value, label }))} value={r.attribute} onValueChange={(v) => set(i, { attribute: v as GroupingRule["attribute"] })} />
                      </Field>
                      <Field label="matches" error={act.field(`rules.${i}.pattern`)} hint="Any case; * matches any text.">
                        <Input mono value={r.pattern} placeholder={ATTRIBUTES.find((a) => a.value === r.attribute)?.placeholder} onChange={(ev) => set(i, { pattern: ev.target.value })} />
                      </Field>
                    </div>
                    <Field
                      label="group by"
                      error={act.field(`rules.${i}.fingerprint`)}
                      hint="A name of your own puts all matching events into one issue. {{ default }} with {{ transaction }}, {{ type }} or {{ message }} splits an issue by it."
                    >
                      <TagInput mono value={r.fingerprint} placeholder="timeouts, or {{ default }}" onValueChange={(fingerprint) => set(i, { fingerprint })} />
                    </Field>
                  </li>
                ))}
              </ol>
            )}
            <div>
              <Button type="button" disabled={rules.length >= 50} onClick={() => setEdit([...rules, draft({ attribute: "message", pattern: "", fingerprint: [] })])}>
                <Plus aria-hidden size={16} /> Add rule
              </Button>
            </div>
          </div>
        )}
      </Panel>
    </form>
  );
}
