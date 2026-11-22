import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { BellRing, Send } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Combobox } from "@a31labs/rax/combobox";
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

/** The project's alert rule (nav `project`: the shell asks for a project first). */
export function AlertsPage() {
  const u = useUptime();
  const can = u.can(MANAGE_ALERTS);
  const rule = useApi<{ rule: AlertRule }>(can && u.projectApi ? `${u.projectApi}/alerts` : null);
  if (!can)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<BellRing />} title="Alerts" />
        <Panel>
          <EmptyState title="No access to alerts" description="Ask an admin of this project to set up alerts or to grant you access." />
        </Panel>
      </div>
    );
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader icon={<BellRing />} title="Alerts" />
      {rule.error && <Alert tone="danger">{rule.error.message}</Alert>}
      {rule.data && <RuleForm key={rule.data.rule.updatedAt ?? "new"} rule={rule.data.rule} onSaved={rule.reload} />}
    </div>
  );
}

function RuleForm({ rule, onSaved }: { rule: AlertRule; onSaved: () => void }) {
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
      await api(`${u.projectApi}/alerts`, { method: "PUT", body: { channelIds: ids, onDegraded, onRecovery, remindMinutes: Number(remind || 0) } });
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
      await api(`${u.projectApi}/alerts/test`, { method: "POST", body: { channelIds: ids } });
      setNotice("Test alert queued. It arrives in the chosen channels within a few seconds.");
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(null);
    }
  };

  return (
    <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
      <Panel
        title="Notify"
        description="Every monitor and heartbeat of this project alerts these channels when it goes down, and again when it recovers."
      >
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
        <Button onClick={() => void test()} loading={busy === "test"} disabled={busy === "save" || ids.length === 0}>
          <Send aria-hidden size={16} /> Send test
        </Button>
      </div>
    </form>
  );
}
