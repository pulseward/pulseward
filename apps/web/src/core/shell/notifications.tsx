// SPDX-License-Identifier: AGPL-3.0-only

import { createElement, useContext, useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { Bell, KeyRound, type LucideIcon } from "lucide-react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { Indicator } from "@a31labs/rax/indicator";
import { Popover } from "@a31labs/rax/popover";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { TenantCtx } from "@/kernel/context";
import { ListSkeleton, LoadError, useApi } from "@/kernel/data";
import { personName, type Person } from "@/kernel/format";
import { modules } from "@/modules";

/** One personal notification (core/notifications `item`). */
export type NotificationItem = {
  id: string;
  source: string;
  event: string;
  severity: string;
  title: string;
  body: string;
  path: string;
  count: number;
  updatedAt: string;
  read: boolean;
  org: { slug: string; name: string } | null;
  project: { slug: string; name: string } | null;
  /** Who caused it (org items only); `former` once they left the org. */
  actor: Person | null;
};

const POLL_MS = 60_000;

/** The source's icon: the product's, a key for account notifications. */
export const sourceIcon = (source: string): LucideIcon => modules.find((m) => m.id === source)?.icon ?? (source === "auth" ? KeyRound : Bell);

/** Unread count of the inbox: polled every minute while the tab is visible, and when it becomes visible again. */
function useUnread() {
  const [count, setCount] = useState(0);
  const busy = useRef(false);
  const load = useRef(() => {});
  useEffect(() => {
    const ac = new AbortController();
    load.current = () => {
      if (document.hidden || busy.current) return;
      busy.current = true;
      api<{ count: number }>("/api/v1/notifications/unread", { signal: ac.signal })
        .then((r) => setCount(r.count), () => {})
        .finally(() => (busy.current = false));
    };
    const onVisible = () => !document.hidden && load.current();
    load.current();
    const timer = window.setInterval(() => load.current(), POLL_MS);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      ac.abort();
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, []);
  return { count, setCount, reload: () => load.current() };
}

/** The bell in the top bar: unread count, the latest notifications in a popover, and a link to all of them. */
export function NotificationBell() {
  const tenant = useContext(TenantCtx);
  const navigate = useNavigate();
  const unread = useUnread();
  const [open, setOpen] = useState(false);
  const list = useApi<{ items: NotificationItem[]; unread: number }>(open ? "/api/v1/notifications?limit=10" : null);
  const all = tenant ? `/${tenant.org.slug}/settings/account/notifications` : "/account/notifications";
  const label = unread.count ? `Notifications, ${unread.count} unread` : "Notifications";

  const select = (it: NotificationItem) => {
    if (!it.read) {
      void api("/api/v1/notifications/read", { method: "POST", body: { ids: [it.id] } }).then(unread.reload, () => {});
    }
    setOpen(false);
    if (it.path) navigate(it.path);
  };
  const readAll = async () => {
    await api("/api/v1/notifications/read", { method: "POST", body: { all: true } }).then(() => unread.setCount(0), () => {});
    list.reload();
  };

  return (
    <Indicator label={unread.count} max={999} disabled={!unread.count}>
      <Popover
        open={open}
        onOpenChange={(o) => {
          setOpen(o);
          if (o) unread.reload();
        }}
        aria-label="Notifications"
        className="w-[min(24rem,calc(100vw-2rem))]"
        trigger={<IconButton variant="ghost" label={label} icon={<Bell />} />}
      >
        <div className="flex flex-col gap-2">
          {list.error && !list.data && <LoadError title="Notifications could not be loaded" error={list.error} retry={list.reload} />}
          {!list.data && !list.error && <ListSkeleton rows={3} />}
          {list.data && list.data.items.length === 0 && <p className="py-4 text-center text-sm text-ink-2">No notifications yet.</p>}
          {list.data && list.data.items.length > 0 && (
            <ul className="-mx-2 flex max-h-96 flex-col overflow-y-auto">
              {list.data.items.map((it) => (
                <li key={it.id}>
                  <NotificationRow item={it} onSelect={() => select(it)} />
                </li>
              ))}
            </ul>
          )}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-2">
            <Button size="sm" variant="ghost" disabled={!list.data?.unread} onClick={() => void readAll()}>
              Mark all read
            </Button>
            <ButtonLink size="sm" href={all} onClick={() => setOpen(false)}>
              All notifications
            </ButtonLink>
          </div>
        </div>
      </Popover>
    </Indicator>
  );
}

/** A notification as a button row: source icon, title (bold while unread), body, who, project and time. */
export function NotificationRow({ item: it, onSelect }: { item: NotificationItem; onSelect: () => void }) {
  const where = [it.actor && `by ${personName(it.actor)}`, it.project?.name, it.org?.name].filter(Boolean).join(" · ");
  return (
    <button type="button" onClick={onSelect} className="flex w-full cursor-pointer gap-3 rounded-md px-2 py-2 text-left hover:bg-surface-2">
      {createElement(sourceIcon(it.source), { "aria-hidden": true, className: "mt-0.5 size-4 shrink-0 text-ink-2" })}
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className={`text-sm ${it.read ? "text-ink-2" : "font-semibold"}`}>
          {it.title}
          {it.count > 1 && <span className="font-normal text-ink-2"> ({it.count}×)</span>}
        </span>
        {it.body && <span className="line-clamp-2 text-sm break-words text-ink-2">{it.body}</span>}
        <span className="text-xs text-ink-2">
          {where && `${where} · `}
          <RelativeTime date={it.updatedAt} />
        </span>
      </span>
      {!it.read && (
        <>
          <span aria-hidden className="mt-1.5 size-2 shrink-0 rounded-full bg-accent" />
          <span className="sr-only">Unread</span>
        </>
      )}
    </button>
  );
}
