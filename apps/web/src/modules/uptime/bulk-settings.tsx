// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { NumberInput } from "@a31labs/rax/number-input";
import { TagInput } from "@a31labs/rax/tag-input";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { DurationField } from "@/kernel/duration-field";

type Settings = { interval: number | null; timeout: number | null; retries: number | null; retryInterval: number | null; resendEvery: number | null };
const EMPTY: Settings = { interval: null, timeout: null, retries: null, retryInterval: null, resendEvery: null };

/**
 * Sets schedule fields and adds or removes tags on the selected monitors (`POST /monitors/bulk`,
 * action `edit`). Empty fields stay as they are per monitor; monitors a value does not fit (groups
 * for schedule fields, heartbeats for timeout and retry interval, a timeout over the interval, more
 * than 20 tags) or that nothing changes are skipped and counted.
 */
export function BulkSettingsDialog({ ids, apiBase, tags, onClose, onDone }: { ids: string[]; apiBase: string; tags: string[]; onClose: () => void; onDone: () => void }) {
  const [s, setS] = useState<Settings>(EMPTY);
  const [addTags, setAddTags] = useState<string[]>([]);
  const [removeTags, setRemoveTags] = useState<string[]>([]);
  const [result, setResult] = useState<{ affected: number; skipped: number } | null>(null);
  const act = useAction();
  const set = (k: keyof Settings) => (v: number | null) => setS((cur) => ({ ...cur, [k]: v }));
  const settings = {
    ...Object.fromEntries(Object.entries(s).filter(([, v]) => v !== null)),
    ...(addTags.length > 0 && { addTags }),
    ...(removeTags.length > 0 && { removeTags }),
  };
  const submit = () =>
    act.run(async () => {
      setResult(await api<{ affected: number; skipped: number }>(`${apiBase}/monitors/bulk`, { method: "POST", body: { ids, action: "edit", settings } }));
      onDone();
    });
  const err = (k: keyof Settings | "addTags" | "removeTags") => act.field(`settings.${k}`);
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Edit ${ids.length} monitors`}
      footer={
        result ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant="primary" onClick={() => void submit()} loading={act.busy} disabled={Object.keys(settings).length === 0}>
              Apply
            </Button>
          </>
        )
      }
    >
      {result ? (
        <Alert tone={result.affected > 0 ? "ok" : "info"}>
          {result.affected} monitors changed.
          {result.skipped > 0 && ` ${result.skipped} skipped: nothing to change (groups and heartbeats lack some settings), a timeout longer than the interval, or more than 20 tags.`}
        </Alert>
      ) : (
        <div className="flex flex-col gap-4">
          <p className="m-0 text-sm text-ink-2">Only the fields you fill in change; empty fields keep each monitor's value.</p>
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          {act.field("settings") && <Alert tone="danger">{act.field("settings")}</Alert>}
          <div className="grid gap-4 sm:grid-cols-2">
            <DurationField label="Interval" hint="20 seconds to 1 day (heartbeats: 1 minute to 30 days)" error={err("interval")} value={s.interval} onValueChange={set("interval")} />
            <DurationField label="Timeout" hint="1 to 30 seconds" error={err("timeout")} value={s.timeout} onValueChange={set("timeout")} />
            <Field label="Retries before down" hint="0 to 10" error={err("retries")}>
              <NumberInput min={0} max={10} value={s.retries} onValueChange={set("retries")} />
            </Field>
            <DurationField label="Retry interval" hint="0 = automatic (the interval, at most 20 seconds)" error={err("retryInterval")} value={s.retryInterval} onValueChange={set("retryInterval")} />
            <Field label="Resend alert every" hint="down checks; 0 = once" error={err("resendEvery")}>
              <NumberInput min={0} value={s.resendEvery} onValueChange={set("resendEvery")} />
            </Field>
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Add tags" hint="Enter or comma adds a tag" error={err("addTags")}>
              <TagInput value={addTags} onValueChange={setAddTags} max={20} suggestions={tags} />
            </Field>
            <Field label="Remove tags" error={err("removeTags")}>
              <TagInput value={removeTags} onValueChange={setRemoveTags} max={20} suggestions={tags} />
            </Field>
          </div>
        </div>
      )}
    </Dialog>
  );
}
