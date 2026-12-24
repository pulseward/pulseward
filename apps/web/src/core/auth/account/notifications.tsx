// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { useNavigate } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { NotificationRow, type NotificationItem } from "@/core/shell/notifications";
import { api } from "@/kernel/api";
import { ListSkeleton, LoadError, useAction, useApi, useCursorList } from "@/kernel/data";
import { disablePush, enablePush, pushShown, pushUnsupported } from "@/kernel/push";
import { useParam } from "@/kernel/url-state";

type Device = { id: string; label: string; hideDetails: boolean; createdAt: string; lastSentAt: string | null; current: boolean };
type Category = { key: string; label: string; description: string; enabled: boolean };

/** Account > Notifications: the personal inbox (newest first) and which categories reach it. */
export function NotificationsPage() {
  const navigate = useNavigate();
  const { params, set } = useParam();
  const unreadOnly = params.get("show") === "unread";
  const list = useCursorList<NotificationItem>(`/api/v1/notifications${unreadOnly ? "?unread=1" : ""}`, "items", { next: "nextCursor", param: "before" });
  const unread = (list.data?.unread as number | undefined) ?? 0;
  const act = useAction();

  const open = (it: NotificationItem) =>
    void act.run(async () => {
      if (!it.read) await api("/api/v1/notifications/read", { method: "POST", body: { ids: [it.id] } });
      if (it.path) navigate(it.path);
      else list.reload();
    }, it.id);
  const readAll = () =>
    void act.run(async () => {
      await api("/api/v1/notifications/read", { method: "POST", body: { all: true } });
      list.reload();
    }, "all");

  return (
    <>
      <Panel
        title="Notifications"
        description="Assignments, comments and mentions from your organizations, and security changes of your account. Items of projects you can no longer see are hidden; they are kept 90 days."
        actions={
          <Button size="sm" disabled={!unread} loading={act.running === "all"} onClick={readAll}>
            Mark all read
          </Button>
        }
      >
        <div className="flex flex-col gap-3">
          <SegmentedControl
            label="Show"
            value={unreadOnly ? "unread" : "all"}
            onValueChange={(v) => set({ show: v === "unread" ? "unread" : null })}
            items={[
              { value: "all", label: "All" },
              { value: "unread", label: `Unread${unread ? ` (${unread})` : ""}` },
            ]}
          />
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          {list.error && <LoadError title="Notifications could not be loaded" error={list.error} retry={list.reload} />}
          {!list.data && !list.error && <ListSkeleton />}
          {list.data && list.rows.length === 0 && (
            <EmptyState title={unreadOnly ? "Nothing unread" : "No notifications yet"} description="When someone assigns you an issue, incident or finding, comments on your issue or mentions you, it shows up here." />
          )}
          {list.rows.length > 0 && (
            <ul className="-mx-2 flex flex-col">
              {list.rows.map((it) => (
                <li key={it.id}>
                  <NotificationRow item={it} onSelect={() => open(it)} />
                </li>
              ))}
            </ul>
          )}
          {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
          {list.next && (
            <div>
              <Button onClick={() => void list.loadMore()} loading={list.loadingMore}>
                Load more
              </Button>
            </div>
          )}
        </div>
      </Panel>
      <PushDevices />
      <Preferences />
    </>
  );
}

const PUSH = "/api/v1/notifications/push";

/** The devices that get push notifications; turns them on for this one. */
function PushDevices() {
  const res = useApi<{ publicKey: string; devices: Device[] }>(PUSH);
  const act = useAction();
  const toast = useToast();
  const [arrived, setArrived] = useState<boolean | null>(null); // the test sent to this device
  const unsupported = pushUnsupported();
  const devices = res.data?.devices ?? [];
  const run = (key: string, fn: () => Promise<unknown>) =>
    void act.run(async () => {
      await fn();
      res.reload();
    }, key);
  const test = (d: Device) =>
    run(`test:${d.id}`, async () => {
      setArrived(null);
      const shown = d.current && !unsupported ? pushShown() : null;
      const r = await api<{ ok: boolean; error?: string }>(`${PUSH}/${d.id}/test`, { method: "POST" });
      if (!r.ok) throw new Error(`Test failed: ${r.error}`);
      if (shown) setArrived(await shown);
      else toast.show({ title: `Test accepted by the push service, on its way to ${d.label}`, tone: "ok", duration: 6000 });
    });
  const remove = (d: Device) =>
    run(`remove:${d.id}`, async () => {
      await api(`${PUSH}/${d.id}`, { method: "DELETE" });
      if (d.current) await disablePush();
    });

  return (
    <Panel
      title="Push notifications"
      description="Your notifications on this phone or computer, even while Pulseward is closed. Alerts arrive too once an organization's Push channel includes you."
    >
      <div className="flex flex-col gap-4">
        {res.error && <LoadError title="Devices could not be loaded" error={res.error} retry={res.reload} />}
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        {!res.data && !res.error && <ListSkeleton rows={1} />}
        {res.data && !res.data.publicKey && <Alert tone="info">Push notifications are not available: this instance has no PULSEWARD_SECRET_KEY.</Alert>}
        {res.data?.publicKey && !devices.some((d) => d.current) && (
          <div>
            {unsupported ? (
              <Alert tone="info">{unsupported}</Alert>
            ) : (
              <Button variant="primary" loading={act.running === "enable"} onClick={() => run("enable", () => enablePush(res.data!.publicKey))}>
                Turn on for this device
              </Button>
            )}
          </div>
        )}
        {devices.length > 0 && (
          <ul className="flex flex-col gap-5" aria-label="Devices">
            {devices.map((d) => (
              <li key={d.id} className="flex flex-col gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-semibold">{d.label}</span>
                  {d.current && <Badge tone="accent">This device</Badge>}
                  <span className="text-sm text-ink-2">
                    {d.lastSentAt ? "Last notification " : "Turned on "}
                    <RelativeTime date={d.lastSentAt ?? d.createdAt} />
                  </span>
                </div>
                <Switch
                  label="Hide details on the lock screen"
                  checked={d.hideDetails}
                  disabled={act.running === `hide:${d.id}`}
                  onCheckedChange={(hideDetails) => run(`hide:${d.id}`, () => api(`${PUSH}/${d.id}`, { method: "PUT", body: { hideDetails } }))}
                />
                <div className="flex flex-wrap gap-2">
                  <Button size="sm" loading={act.running === `test:${d.id}`} onClick={() => test(d)}>
                    Send test
                  </Button>
                  <Button size="sm" variant="ghost" loading={act.running === `remove:${d.id}`} onClick={() => remove(d)}>
                    Turn off
                  </Button>
                </div>
                {d.current && arrived && (
                  <Alert tone="ok" title="The test arrived on this device">
                    You see no notification? Then the system hides it: turn off Do Not Disturb or focus mode, and allow notifications in the system settings for your browser and for the installed Pulseward app.
                  </Alert>
                )}
                {d.current && arrived === false && (
                  <Alert tone="warn" title="The test has not arrived yet">
                    The push service accepted it, but this device did not get it within 15 seconds. Check the connection and the battery saver (allow your browser to run in the background), or turn push off and on again.
                  </Alert>
                )}
              </li>
            ))}
          </ul>
        )}
        <p className="m-0 text-sm text-ink-2">
          Push ends when a device is signed out: by you, after 7 days without opening Pulseward there, or 30 days after signing in. Signing in there again turns it back on.
        </p>
      </div>
    </Panel>
  );
}

function Preferences() {
  const res = useApi<{ categories: Category[] }>("/api/v1/notifications/preferences");
  const act = useAction();
  const set = (key: string, enabled: boolean) =>
    void act.run(async () => {
      await api("/api/v1/notifications/preferences", { method: "PUT", body: { categories: { [key]: enabled } } });
      res.reload();
    }, key);
  return (
    <Panel title="What reaches you" description="Switch off a category to stop new notifications of it, in the inbox and as push. You only ever get notifications about projects you can see.">
      {res.error && <LoadError title="Settings could not be loaded" error={res.error} retry={res.reload} />}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      {!res.data && !res.error && <ListSkeleton rows={4} />}
      <ul className="flex flex-col gap-4">
        {res.data?.categories.map((c) => (
          <li key={c.key} className="flex flex-col gap-1">
            <Switch label={c.label} checked={c.enabled} disabled={act.running === c.key} onCheckedChange={(v) => set(c.key, v)} />
            <span className="text-sm text-ink-2">{c.description}</span>
          </li>
        ))}
      </ul>
    </Panel>
  );
}
