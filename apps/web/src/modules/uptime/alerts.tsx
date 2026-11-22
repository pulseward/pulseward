import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { BellRing, Send } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Combobox } from "@a31labs/rax/combobox";
import { CopyField } from "@a31labs/rax/copy-field";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { TagInput } from "@a31labs/rax/tag-input";
import { api, ApiError, orgPath } from "@/kernel/api";
import { textLink, useApi, useUptime } from "./lib";
import type { AlertRule } from "./types";

/** A channel of the org (core/notify, GET /api/v1/orgs/{org}/notify/channels). */
type NotifyChannel = { id: string; name: string; type: string };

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
  const create = async () => {
    const r = await api<{ secret: string }>(`${u.projectApi}/metrics-token`, { method: "POST" });
    setSecret(r.secret);
    tok.reload();
  };
  const url = `${window.location.origin}/api/v1/uptime/metrics`;
  return (
    <Panel title="Prometheus metrics" description="A read-only token for this project's monitor metrics (Uptime Kuma metric names). Push and ingest keys cannot read metrics.">
      <div className="flex flex-col gap-4">
        <CopyField label="Scrape URL" value={url} />
        {secret && <CopyField label="Token (shown once)" value={secret} />}
        <p className="m-0 text-sm text-ink-2">
          {tok.data?.token ? `Token ${tok.data.token.prefix}… created ${new Date(tok.data.token.createdAt).toLocaleString()}.` : "No token yet."} Use it as{" "}
          <span className="font-mono">authorization: credentials</span> (Bearer) in the scrape config.
        </p>
        <div className="flex flex-wrap gap-2">
          <Button onClick={() => void create()}>{tok.data?.token ? "Rotate token" : "Create token"}</Button>
          {tok.data?.token && (
            <Button
              variant="danger"
              onClick={async () => {
                await api(`${u.projectApi}/metrics-token`, { method: "DELETE" });
                setSecret(null);
                tok.reload();
              }}
            >
              Revoke
            </Button>
          )}
        </div>
      </div>
    </Panel>
  );
}

function RuleForm({ title, description, rule, path, onSaved, canReset }: { title: string; description: string; rule: AlertRule; path: string; onSaved: () => void; canReset?: boolean }) {
  const u = useUptime();
  // core/notify may not exist yet: without the channel list, IDs are typed in.
  const channels = useApi<{ channels: NotifyChannel[] }>(`${orgPath(u.org.slug)}/notify/channels`);
  const [ids, setIds] = useState<string[]>(rule.channelIds);
  const [onDegraded, setOnDegraded] = useState(rule.onDegraded);
  const [onRecovery, setOnRecovery] = useState(rule.onRecovery);
  const [remind, setRemind] = useState(String(rule.remindMinutes || ""));
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const f = error instanceof ApiError ? error.fields : {};

  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy("save");
    setError(null);
    setNotice(null);
    try {
      await api(path, { method: "PUT", body: { channelIds: ids, onDegraded, onRecovery, remindMinutes: Number(remind || 0) } });
      setNotice("Saved.");
      onSaved();
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(null);
    }
  };
  const test = async () => {
    setBusy("test");
    setError(null);
    setNotice(null);
    try {
      await api(`${orgPath(u.org.slug)}/projects/${u.project?.slug ?? ""}/uptime/alerts/test`, { method: "POST", body: { channelIds: ids } });
      setNotice("Test alert queued. It arrives in the chosen channels within a few seconds.");
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(null);
    }
  };

  return (
    <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
      <Panel title={title} description={description}>
        <div className="flex flex-col gap-5">
          <Field
            label="Notification channels"
            hint={channels.data ? "Channels are set up once for the organization." : "Channel IDs from Organization settings > Notifications."}
            error={f.channelIds}
          >
            {channels.data ? (
              <Combobox
                multiple
                value={ids}
                onValueChange={(v) => setIds(v as string[])}
                items={channels.data.channels.map((c) => ({ value: c.id, label: `${c.name} (${c.type})` }))}
                placeholder="Choose channels"
                emptyText="No channels yet"
              />
            ) : (
              <TagInput value={ids} onValueChange={setIds} mono placeholder="Channel ID" max={20} />
            )}
          </Field>
          <p className="m-0 text-sm text-ink-2">
            Manage channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn) in{" "}
            <Link to={`/${u.org.slug}/settings/notifications`} className={textLink}>
              Organization settings &gt; Notifications
            </Link>
            .
          </p>
          <Checkbox label="Also alert when a monitor is degraded (slow, certificate expiring)" checked={onDegraded} onCheckedChange={(v) => setOnDegraded(v)} />
          <Checkbox label="Send a recovery notice when an alerted incident ends" checked={onRecovery} onCheckedChange={(v) => setOnRecovery(v)} />
          <Field label="Remind every" hint="minutes while a monitor stays down; empty = no reminders" error={f.remindMinutes}>
            <Input type="number" inputMode="numeric" min={0} max={1440} value={remind} onChange={(e) => setRemind(e.target.value)} />
          </Field>
          <p className="m-0 text-sm text-ink-2">Monitors in a maintenance window send no alerts; their incidents are still recorded.</p>
        </div>
      </Panel>
      {notice && <Alert tone="ok">{notice}</Alert>}
      {error && Object.keys(f).length === 0 && <Alert tone="danger">{error.message}</Alert>}
      <div className="flex flex-wrap gap-2">
        <Button variant="primary" type="submit" loading={busy === "save"} disabled={busy === "test"}>
          Save alerts
        </Button>
        {u.project && (
          <Button onClick={() => void test()} loading={busy === "test"} disabled={busy === "save" || ids.length === 0}>
            <Send aria-hidden size={16} /> Send test
          </Button>
        )}
        {canReset && (
          <Button
            onClick={async () => {
              await api(path, { method: "DELETE" });
              onSaved();
            }}
          >
            Use organization defaults
          </Button>
        )}
      </div>
    </form>
  );
}
