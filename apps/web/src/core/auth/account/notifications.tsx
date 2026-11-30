// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Panel } from "@a31labs/rax/panel";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Switch } from "@a31labs/rax/switch";
import { NotificationRow, type NotificationItem } from "@/core/shell/notifications";
import { api } from "@/kernel/api";
import { ListSkeleton, LoadError, useAction, useApi, useCursorList } from "@/kernel/data";
import { useParam } from "@/kernel/url-state";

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
      <Preferences />
    </>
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
    <Panel title="What reaches your inbox" description="Switch off a category to stop new notifications of it. You only ever get notifications about projects you can see.">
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
