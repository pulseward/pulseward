// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { ListChecks } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { ListSkeleton, useAction } from "@/kernel/data";
import { LoadError, useApi, useProjectErrors } from "./lib";
import type { AutoResolve } from "./types";

/** Per-project rules for issues: when inactive ones resolve themselves. */
export function IssueRulesPage() {
  const e = useProjectErrors();
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader icon={<ListChecks />} title={`Issue rules of ${e.project.name}`} description="How this project's issues are kept in order automatically." />
      <AutoResolvePanel key={`resolve-${e.project.slug}`} path={`${e.projectApi}/auto-resolve`} />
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
