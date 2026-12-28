// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { NumberInput } from "@a31labs/rax/number-input";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useAction, useApi } from "@/kernel/data";
import { useReauth } from "./reauth";

/** A module's instance setting (kernel.Setting on the server); `env` names the variable that sets it. */
export type Setting = {
  key: string;
  label: string;
  value: number | boolean;
  default: number | boolean;
  min: number;
  max: number;
  env?: string;
  updatedAt: string | null;
  updatedBy: string | null;
};

const retention = (s: Setting) => s.key.endsWith(".retention_days");
const GROUPS: { title: string; description: string; has: (s: Setting) => boolean; hint?: (s: Setting) => string }[] = [
  {
    title: "Data retention",
    description:
      "How many days data is kept; older data is deleted within about an hour. Observe, Security and Uptime then free their disk space, Errors and the audit log reuse it for new data. Metrics older than Observe's days live on as one value per 5 minutes, which needs far less space (metric history). An organization can keep less (Organizations below).",
    has: retention,
    hint: (s) => `Default ${s.default} days, at most ${s.max.toLocaleString()}${s.min === 0 ? "; 0 keeps everything" : ""}.`,
  },
  {
    title: "Client IP addresses",
    description: "Whether new data keeps the IP address of the client. Off still derives country and network, except in Observe. Security findings and blocks always keep the IP they act on.",
    has: (s) => s.key.endsWith(".store_ip"),
  },
  {
    title: "Ingest limits",
    description: "What one project or issue may send before new data is refused or only counted. Projects may burst up to 10 times the rate.",
    has: (s) => !retention(s) && typeof s.value === "number",
    hint: (s) => `Default ${s.default.toLocaleString()}${s.min === 0 ? "; 0 for no limit" : ""}.`,
  },
];

/** The settings of every product an instance admin can change, one panel per group. */
export function SettingsPanels() {
  const res = useApi<{ settings: Setting[] }>("/api/v1/auth/admin/settings");
  if (res.error) return <Alert tone="danger">{res.error.message}</Alert>;
  if (!res.data) return <Skeleton width="100%" className="h-64" />;
  return GROUPS.map((g) => {
    const settings = res.data!.settings.filter(g.has);
    return (
      settings.length > 0 && (
        <Panel key={g.title} title={g.title} description={g.description}>
          <SettingsForm key={JSON.stringify(settings)} title={g.title} settings={settings} hint={g.hint} onSaved={res.reload} />
        </Panel>
      )
    );
  });
}

function SettingsForm({ title, settings, hint, onSaved }: { title: string; settings: Setting[]; hint?: (s: Setting) => string; onSaved: () => void }) {
  const [draft, setDraft] = useState<Record<string, number | boolean | null>>(() => Object.fromEntries(settings.map((s) => [s.key, s.value])));
  const [confirming, setConfirming] = useState(false);
  const act = useAction();
  const reauth = useReauth();
  const toast = useToast();
  // An empty field is the default.
  const next = (s: Setting) => draft[s.key] ?? s.default;
  const changed = settings.filter((s) => !s.env && next(s) !== s.value);
  const shorter = changed.filter((s) => retention(s) && next(s) !== 0 && (s.value === 0 || next(s) < s.value));
  const last = settings.reduce<Setting | null>((a, s) => (s.updatedAt && (!a?.updatedAt || s.updatedAt > a.updatedAt) ? s : a), null);

  const save = () =>
    void act.run(() =>
      reauth.guard(async () => {
        await api("/api/v1/auth/admin/settings", { method: "PUT", body: { settings: Object.fromEntries(changed.map((s) => [s.key, draft[s.key]])) } });
        toast.show({ title: `${title} saved`, tone: "ok" });
        onSaved();
      }),
    );
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (shorter.length) setConfirming(true);
    else save();
  };

  return (
    <>
      <form onSubmit={submit} className="flex flex-col gap-4" noValidate aria-label={title}>
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        <div className="grid gap-4 sm:grid-cols-2">
          {settings.map((s) => {
            const set = (v: number | boolean | null) => setDraft((d) => ({ ...d, [s.key]: v }));
            const value = draft[s.key];
            const locked = s.env && `Set by ${s.env}. Change it there and restart.`;
            return typeof s.value === "boolean" ? (
              <div key={s.key} className="flex flex-col gap-1">
                <Switch label={s.label} checked={value === true} onCheckedChange={set} disabled={!!s.env} />
                {(act.field(s.key) || locked) && <span className="text-sm text-ink-2">{act.field(s.key) ?? locked}</span>}
              </div>
            ) : (
              <Field key={s.key} label={s.label} hint={locked || hint?.(s)} error={act.field(s.key)}>
                <NumberInput min={s.min} max={s.max} value={value as number | null} onValueChange={set} disabled={!!s.env} />
              </Field>
            );
          })}
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-sm text-ink-2">
            {last?.updatedAt && (
              <>
                Changed <RelativeTime date={last.updatedAt} />
                {last.updatedBy && ` by ${last.updatedBy}`}
              </>
            )}
          </span>
          <Button variant="primary" type="submit" loading={act.busy} disabled={changed.length === 0}>
            Save
          </Button>
        </div>
      </form>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title="Delete older data?"
        description={`${shorter.map((s) => `${s.label}: everything older than ${next(s)} days`).join("; ")}. This applies to every organization and cannot be undone.`}
        confirmLabel="Shorten retention"
        onConfirm={() => {
          setConfirming(false);
          save();
        }}
      />
      {reauth.dialog}
    </>
  );
}
