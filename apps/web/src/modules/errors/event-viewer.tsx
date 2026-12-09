// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { ChevronDown, ChevronLeft, ChevronRight, ChevronsRight, Ellipsis, FileText } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { Menu } from "@a31labs/rax/menu";
import { Panel } from "@a31labs/rax/panel";
import { Popover } from "@a31labs/rax/popover";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ApiError } from "@/kernel/api";
import { useCopy } from "@/kernel/copy";
import { AiActions } from "@/kernel/ai-actions";
import { mcpTarget } from "@/kernel/mcp";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { eventOnlyMarkdown } from "./ai";
import { EventFacts } from "./client";
import { EventSections } from "./event";
import { fmt, useApi, useCursorList, useErrors, useParam } from "./lib";
import type { EventDetail, EventSummary } from "./types";

/** ?event= value: a 32 hex event ID, latest or oldest (null = not a valid value); it goes into an API path. */
export const validEvent = (s: string | null) => (s === null ? "latest" : /^([0-9a-f]{32}|latest|oldest)$/.test(s) ? s : null);

const short = (id: string) => id.slice(0, 8);
const where = (env?: string, release?: string) => [env, release].filter(Boolean).join(" · ");

/** True when a key press belongs to a text field (or comes with a modifier), so `[`/`]` must not navigate. */
const typing = (ev: KeyboardEvent) => {
  const t = ev.target as HTMLElement | null;
  return ev.ctrlKey || ev.metaKey || ev.altKey || !!t?.closest?.("input, textarea, select, [contenteditable=''], [contenteditable='true']") || !!t?.isContentEditable;
};

/** One event of the issue, chosen by ?event=<id> (default: the latest), with a switcher, older/newer navigation and its facts. */
/** The shown event (?event=, default latest) of an issue; called by the issue page next to the issue's own request, so both load at once. */
export function useEventDetail(issueId: string | null) {
  const e = useErrors();
  const [params] = useSearchParams();
  const selected = validEvent(params.get("event"));
  return useApi<EventDetail>(issueId && selected && e.issueApi(issueId, `/events/${selected}`));
}

export function EventViewer({ issueId: number, shortId, title, event: res }: { issueId: string; shortId: string; title: string; event: ReturnType<typeof useEventDetail> }) {
  const e = useErrors();
  const copy = useCopy();
  const { params, set } = useParam();
  const selected = validEvent(params.get("event"));
  const go = (id: string) => set({ event: id === "latest" ? null : id });
  const d = res.data;
  const ev = d?.event;
  // The navigation stays (on the previous event, buttons disabled) while the next event loads.
  const nav = selected && !res.error ? (d ?? res.stale) : undefined;
  const project = shortId.slice(0, shortId.lastIndexOf("-")).toLowerCase();
  const eventHref = (id: string) => e.href(`/issues/${shortId}`, { event: id });

  // `[` older, `]` newer, like the arrow buttons.
  useEffect(() => {
    const onKey = (k: KeyboardEvent) => {
      if ((k.key !== "[" && k.key !== "]") || typing(k)) return;
      const to = k.key === "[" ? d?.prevEventId : d?.nextEventId;
      if (!to) return;
      k.preventDefault();
      go(to);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }); // ponytail: re-subscribes each render so the handler sees the current event

  const actions = ev && (
    <div className="flex flex-wrap gap-2">
      <AiActions org={e.org.slug} prompt="fix" target={mcpTarget(`${window.location.origin}${eventHref(ev.eventId)}`)} alternate size="sm" />
      <CopyForAI size="sm" label="Copy event for AI" getText={() => eventOnlyMarkdown(project, shortId, title, ev)} />
      <Menu
        align="end"
        trigger={<IconButton size="sm" icon={<Ellipsis aria-hidden size={16} />} label="More event actions" />}
        items={[
          { label: "Copy event link", onSelect: () => void copy(`${window.location.origin}${eventHref(ev.eventId)}`, "Copied event link") },
          { label: "Copy event ID", onSelect: () => void copy(ev.eventId, "Copied event ID") },
          // A GET with the session cookie: the API's own JSON of the event.
          { label: "Raw JSON", onSelect: () => window.open(e.issueApi(number, `/events/${ev.eventId}`), "_blank", "noopener") },
        ]}
      />
    </div>
  );

  return (
    <>
      <Panel icon={<FileText />} title="This event" actions={actions || undefined}>
        <div className="flex flex-col gap-4">
          {nav && (
            <nav aria-label="Events" className="flex flex-wrap items-center gap-2">
              <EventSwitcher number={number} detail={nav} hrefOf={eventHref} />
              <div className="flex items-center gap-1">
                <IconButton size="sm" variant="ghost" icon={<ChevronLeft aria-hidden size={16} />} label="Older event" title="Older event ([)" disabled={!d?.prevEventId} onClick={() => go(d!.prevEventId!)} />
                <span className="text-sm text-ink-2 tabular-nums">
                  {/* oldest = 1, so the number grows to the right like the arrows */}
                  {fmt(nav.eventCount - nav.position + 1)} of {fmt(nav.eventCount)}
                </span>
                <IconButton size="sm" variant="ghost" icon={<ChevronRight aria-hidden size={16} />} label="Newer event" title="Newer event (])" disabled={!d?.nextEventId} onClick={() => go(d!.nextEventId!)} />
              </div>
              {nav.nextEventId && (
                <Button size="sm" onClick={() => go("latest")}>
                  Latest <ChevronsRight aria-hidden size={16} />
                </Button>
              )}
            </nav>
          )}
          {!selected || res.error ? (
            <Alert tone="danger" title={!selected || (res.error instanceof ApiError && res.error.status === 404) ? "Event not found" : "Could not load the event"}>
              {res.error?.message}{" "}
              <Button size="sm" onClick={() => go("latest")}>
                Show the latest event
              </Button>
            </Alert>
          ) : !ev ? (
            <Skeleton width="60%" />
          ) : (
            <EventFacts key={ev.eventId} event={ev} project={project} />
          )}
        </div>
      </Panel>
      {ev && <EventSections key={ev.eventId} event={ev} links={d?.sourceLinks} />}
    </>
  );
}

/** The current event as a dropdown listing the issue's recent events (newest first, loaded when opened). */
function EventSwitcher({ number, detail, hrefOf }: { number: string; detail: EventDetail; hrefOf: (id: string) => string }) {
  const e = useErrors();
  const [open, setOpen] = useState(false);
  const list = useCursorList<EventSummary>(open ? e.issueApi(number, "/events") : null, "events");
  const ev = detail.event;
  const latest = detail.position === 1;
  return (
    <Popover
      open={open}
      onOpenChange={setOpen}
      aria-label="Events of this issue"
      className="max-h-96 w-80 max-w-[calc(100vw-2rem)] overflow-y-auto"
      trigger={
        <Button size="sm" variant="outline" aria-label={`${latest ? "Latest event" : "Event"} ${short(ev.eventId)}, choose another event`}>
          <span className="font-semibold">
            {latest ? "Latest event" : "Event"} <span className="font-mono">{short(ev.eventId)}</span>
          </span>
          <RelativeTime date={ev.timestamp} className="text-ink-2" />
          {where(ev.environment, ev.release) && <span className="max-w-48 truncate text-ink-2">{where(ev.environment, ev.release)}</span>}
          <ChevronDown aria-hidden size={16} />
        </Button>
      }
    >
      <div className="flex flex-col gap-2">
        {list.error && <Alert tone="danger">{list.error.message}</Alert>}
        {!list.data && !list.error && <Skeleton width="80%" />}
        <ul className="m-0 flex list-none flex-col p-0">
          {list.rows.map((s, i) => {
            const current = s.eventId === ev.eventId;
            return (
              <li key={s.eventId}>
                <Link
                  to={hrefOf(s.eventId)}
                  onClick={() => setOpen(false)}
                  aria-current={current || undefined}
                  className={`flex flex-col gap-0.5 rounded-ctl px-2 py-1.5 text-ink no-underline hover:bg-surface-2 ${current ? "bg-surface-2" : ""}`}
                >
                  <span className="flex flex-wrap items-center gap-2 text-sm">
                    <span className="font-mono">{short(s.eventId)}</span>
                    <RelativeTime date={s.timestamp} className="text-ink-2" />
                    {i === 0 && <Badge tone="accent">Latest</Badge>}
                    {current && <Badge>Current</Badge>}
                  </span>
                  {where(s.environment, s.release) && <span className="truncate text-sm text-ink-2">{where(s.environment, s.release)}</span>}
                </Link>
              </li>
            );
          })}
        </ul>
        {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
        {list.next && (
          <Button size="sm" variant="ghost" onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Show more
          </Button>
        )}
      </div>
    </Popover>
  );
}
