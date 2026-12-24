// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { BellRing, Send } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { NumberInput } from "@a31labs/rax/number-input";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { useToast } from "@a31labs/rax/toast";
import { api, orgPath } from "@/kernel/api";
import { numOrNull, numText } from "@/kernel/format";
import { ChannelPicker, SilenceHint, useChannels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";
import { useApi, useUptime } from "./lib";
import type { AlertRule } from "./types";

export const MANAGE_ALERTS = "uptime.settings.manage";

/**
 * Default alert channels: the organization's defaults and, with a project selected, the project's
 * own rule (which replaces the defaults for that project), plus the project's metrics token.
 */
export function AlertsPage() {
  const u = useUptime();
  const canOrg = u.can("uptime.defaults.manage");
  const canProject = u.can(MANAGE_ALERTS) && !!u.projectApi;
  const orgRule = useApi<{ rule: AlertRule }>(canOrg ? `${orgPath(u.org.slug)}/uptime/alerts/default` : null);
  const rule = useApi<{ rule: AlertRule }>(canProject ? `${u.projectApi}/alerts` : null);
  if (!canOrg && !u.can(MANAGE_ALERTS))
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<BellRing />} title="Alerts" />
        <Panel>
          <EmptyState title="No access to alerts" description="Ask an admin to set up alerts or to grant you access." />
        </Panel>
      </div>
    );
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader icon={<BellRing />} title="Alerts" />
      <SilenceHint source="uptime" />
      <p className="m-0 text-ink-2">
        Default channels get the alerts of every monitor set to "use the default channels" (a monitor can add channels, use only its own, or be muted in its
        settings). A project's own rule replaces the organization defaults for its monitors.
      </p>
      {canOrg && (
        <section className="flex flex-col gap-3" aria-label="Organization defaults">
          {orgRule.error && <Alert tone="danger">{orgRule.error.message}</Alert>}
          {orgRule.data && (
            <RuleForm
              key={orgRule.data.rule.updatedAt ?? "new"}
              title="Organization defaults"
              description="For every project without its own rule."
              rule={orgRule.data.rule}
              path={`${orgPath(u.org.slug)}/uptime/alerts/default`}
              onSaved={orgRule.reload}
            />
          )}
        </section>
      )}
      {u.can(MANAGE_ALERTS) && !u.project && <Alert tone="info">Select a project in the top bar to give it its own rule or a metrics token.</Alert>}
      {canProject && rule.error && <Alert tone="danger">{rule.error.message}</Alert>}
      {canProject && rule.data && (
        <RuleForm
          key={`p-${rule.data.rule.updatedAt ?? "new"}`}
          title={`Project ${u.project!.name}`}
          description={rule.data.rule.updatedAt ? "This project's own rule (replaces the organization defaults)." : "Not set: the organization defaults apply. Saving creates the project's own rule."}
          rule={rule.data.rule}
          path={`${u.projectApi}/alerts`}
          onSaved={rule.reload}
          canReset={!!rule.data.rule.updatedAt}
        />
      )}
      {canProject && <MetricsToken />}
    </div>
  );
}

function MetricsToken() {
  const u = useUptime();
  const tok = useApi<{ token: { prefix: string; createdAt: string } | null }>(`${u.projectApi}/metrics-token`);
  const [secret, setSecret] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<"rotate" | "revoke" | null>(null);
  const act = useAction();
  const run = (fn: () => Promise<void>) =>
    act.run(async () => {
      try {
        await fn();
      } finally {
        tok.reload();
      }
    });
  const create = () =>
    run(async () => {
      const r = await api<{ secret: string }>(`${u.projectApi}/metrics-token`, { method: "POST" });
      setSecret(r.secret);
    });
  const revoke = () =>
    run(async () => {
      await api(`${u.projectApi}/metrics-token`, { method: "DELETE" });
      setSecret(null);
    });
  const url = `${window.location.origin}/api/v1/uptime/metrics`;
  return (
    <Panel title="Prometheus metrics" description="A read-only token for this project's monitor metrics (Uptime Kuma metric names). Push and ingest keys cannot read metrics.">
      <div className="flex flex-col gap-4">
        <CopyField showLabel label="Scrape URL" value={url} />
        {secret && <CopyField showLabel label="Token (shown once)" value={secret} />}
        <p className="m-0 text-sm text-ink-2">
          {!tok.data ? "" : tok.data.token ? `Token ${tok.data.token.prefix}… created ${new Date(tok.data.token.createdAt).toLocaleString()}.` : "No token yet."} Use it as{" "}
          <span className="font-mono">authorization: credentials</span> (Bearer) in the scrape config.
        </p>
        <CodeBlock
          title="prometheus.yml"
          language="yaml"
          code={`scrape_configs:
  - job_name: pulseward-uptime
    scheme: ${new URL(url).protocol.replace(":", "")}
    metrics_path: /api/v1/uptime/metrics
    authorization:
      credentials: ${secret ?? "<metrics token>"}
    static_configs:
      - targets: ["${new URL(url).host}"]`}
        />
        {(act.error ?? tok.error) && <Alert tone="danger">{(act.error ?? tok.error)!.message}</Alert>}
        <div className="flex flex-wrap gap-2">
          <Button disabled={!tok.data} onClick={() => (tok.data?.token ? setConfirm("rotate") : void create())}>{tok.data?.token ? "Rotate token" : "Create token"}</Button>
          {tok.data?.token && (
            <Button variant="danger" onClick={() => setConfirm("revoke")}>
              Revoke
            </Button>
          )}
        </div>
      </div>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(o) => !o && setConfirm(null)}
        title={confirm === "rotate" ? "Rotate the metrics token?" : "Revoke the metrics token?"}
        description={
          confirm === "rotate"
            ? "A new token replaces the current one. Scrapers using the old token stop working until you update them."
            : "Scrapers using this token stop working. You can create a new token later."
        }
        confirmLabel={confirm === "rotate" ? "Rotate token" : "Revoke token"}
        onConfirm={() => (confirm === "rotate" ? create() : revoke())}
      />
    </Panel>
  );
}

function RuleForm({ title, description, rule, path, onSaved, canReset }: { title: string; description: string; rule: AlertRule; path: string; onSaved: () => void; canReset?: boolean }) {
  const u = useUptime();
  const channels = useChannels();
  const [ids, setIds] = useState<string[]>(rule.channelIds);
  const [onDegraded, setOnDegraded] = useState(rule.onDegraded);
  const [onRecovery, setOnRecovery] = useState(rule.onRecovery);
  const [remind, setRemind] = useState(String(rule.remindMinutes || ""));
  const act = useAction();
  const busy = act.running;
  const toast = useToast();
  const [confirmReset, setConfirmReset] = useState(false);
  const f = act.fields;

  const save = (ev: FormEvent) => {
    ev.preventDefault();
    void act.run(async () => {
      await api(path, { method: "PUT", body: { channelIds: ids, onDegraded, onRecovery, remindMinutes: Number(remind || 0) } });
      toast.show({ title: "Alerts saved", tone: "ok", duration: 4000 });
      onSaved();
    }, "save");
  };
  const test = () =>
    act.run(async () => {
      await api(`${orgPath(u.org.slug)}/projects/${u.project?.slug ?? ""}/uptime/alerts/test`, { method: "POST", body: { channelIds: ids } });
      toast.show({ title: "Test alert queued", description: "It arrives in the chosen channels within a few seconds.", tone: "ok" });
    }, "test");

  return (
    <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
      <Panel
        title={title}
        description={description}
        footer={
          <div className="flex w-full flex-wrap gap-2">
            {u.project && (
              <Button onClick={() => void test()} loading={busy === "test"} disabled={busy !== null || ids.length === 0}>
                <Send aria-hidden size={16} /> Send test
              </Button>
            )}
            {u.project && ids.length === 0 && <span className="self-center text-sm text-ink-2">Pick a channel to send a test.</span>}
            {canReset && (
              <Button onClick={() => setConfirmReset(true)} disabled={busy !== null}>
                Use organization defaults
              </Button>
            )}
            <Button variant="primary" type="submit" loading={busy === "save"} disabled={busy !== null && busy !== "save"} className="ml-auto">
              Save alerts
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-5">
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          <FieldGroup label="Notification channels" error={f.channelIds}>
            <ChannelPicker channels={channels} value={ids} onChange={setIds} />
          </FieldGroup>
          <Checkbox label="Also alert when a monitor is degraded (slow, certificate expiring)" checked={onDegraded} onCheckedChange={(v) => setOnDegraded(v)} />
          <Checkbox label="Send a recovery notice when an alerted incident ends" checked={onRecovery} onCheckedChange={(v) => setOnRecovery(v)} />
          <Field label="Remind every" hint="minutes while a monitor stays down; empty = no reminders" error={f.remindMinutes}>
            <NumberInput min={0} max={1440} value={numOrNull(remind)} onValueChange={(v) => setRemind(numText(v))} />
          </Field>
          <p className="m-0 text-sm text-ink-2">Monitors in a maintenance window send no alerts; their incidents are still recorded.</p>
        </div>
      </Panel>
      <ConfirmDialog
        open={confirmReset}
        onOpenChange={setConfirmReset}
        title="Use the organization defaults?"
        description="This project's own rule is deleted; its monitors then alert the organization's default channels."
        confirmLabel="Delete project rule"
        onConfirm={async () => {
          setConfirmReset(false);
          await act.run(async () => {
            await api(path, { method: "DELETE" });
            onSaved();
          }, "reset");
        }}
      />
    </form>
  );
}
