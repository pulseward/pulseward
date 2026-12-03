// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type ReactNode } from "react";
import { ArrowLeftRight, ChevronRight, Circle, Compass, Database, Flag, Footprints, Keyboard, MousePointerClick, SquareTerminal } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { MultiSelect } from "@a31labs/rax/select";
import { LEVELS, LevelBadge } from "./lib";
import type { ErrorEvent, Level } from "./types";

type Crumb = NonNullable<ErrorEvent["breadcrumbs"]>[number];

/** Rows shown before "Show N earlier". */
export const RECENT_CRUMBS = 15;
/** Longer messages are cut in the row and shown in full when expanded. */
const LONG_MESSAGE = 140;

export const crumbCategory = (b: Crumb) => b.category || b.type || "default";

function categoryIcon(category: string) {
  const c = category.toLowerCase();
  const props = { "aria-hidden": true, size: 16, className: "shrink-0 text-ink-2" };
  if (c === "navigation") return <Compass {...props} />;
  if (c === "http" || c === "fetch" || c === "xhr") return <ArrowLeftRight {...props} />;
  if (c === "console") return <SquareTerminal {...props} />;
  if (c === "ui.click") return <MousePointerClick {...props} />;
  if (c === "ui.input") return <Keyboard {...props} />;
  if (c === "query" || c.startsWith("db")) return <Database {...props} />;
  return <Circle {...props} />;
}

const longTime = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit", fractionalSecondDigits: 3 });
const shortTime = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" });

function Time({ iso }: { iso: string }) {
  const d = new Date(iso);
  return (
    <time dateTime={iso} title={d.toISOString()} className="whitespace-nowrap tabular-nums text-ink-2">
      <span className="sm:hidden">{shortTime.format(d)}</span>
      <span className="hidden sm:inline">{longTime.format(d)}</span>
    </time>
  );
}

/** Nested values as JSON, strings as they are. */
const dataItems = (data: Record<string, unknown>) =>
  Object.entries(data).map(([key, value]) => ({ key, value: typeof value === "string" ? value : JSON.stringify(value), mono: true }));

/** What the event itself was: the raised exception (the last one), else its message. */
function eventSummary(event: ErrorEvent) {
  const ex = event.exceptions?.at(-1);
  if (ex) return ex.value ? `${ex.type}: ${ex.value}` : ex.type;
  return event.message ?? "";
}

/** A table row: a breadcrumb, or the event itself as the last row. */
type Row = { kind: "crumb"; b: Crumb; index: number } | { kind: "event" };

function CrumbMessage({ b }: { b: Crumb }) {
  const [open, setOpen] = useState(false);
  const hasData = !!b.data && Object.keys(b.data).length > 0;
  const long = (b.message?.length ?? 0) > LONG_MESSAGE;
  return (
    <div className="min-w-0">
      <span className="flex items-start gap-2">
        <span className="min-w-0 flex-1 break-words whitespace-pre-wrap">
          {b.message ? (long && !open ? `${b.message.slice(0, LONG_MESSAGE - 1)}…` : b.message) : hasData ? <span className="text-ink-2">{Object.keys(b.data!).join(", ")}</span> : null}
        </span>
        {(hasData || long) && (
          <IconButton
            size="sm"
            variant="ghost"
            label={open ? "Hide details" : "Show details"}
            aria-expanded={open}
            icon={<ChevronRight aria-hidden size={16} className={open ? "rotate-90" : ""} />}
            onClick={() => setOpen(!open)}
          />
        )}
      </span>
      {open && hasData && (
        <div className="mt-2 rounded-ctl bg-surface-2 p-3">
          <KeyValueList items={dataItems(b.data!)} />
        </div>
      )}
    </div>
  );
}

const levelRank = (l: string | undefined) => (l ? LEVELS.indexOf(l as Level) : null);

function columns(event: ErrorEvent): Column<Row>[] {
  return [
    {
      id: "time",
      header: "Time",
      main: false,
      cell: (r) => <Time iso={r.kind === "event" ? event.timestamp : r.b.timestamp} />,
      sortValue: (r) => Date.parse(r.kind === "event" ? event.timestamp : r.b.timestamp),
    },
    {
      id: "level",
      header: "Level",
      hideable: true,
      hideBelow: "sm",
      cell: (r) => (r.kind === "event" ? <LevelBadge level={event.level} /> : r.b.level && <LevelBadge level={r.b.level as Level} />),
      sortValue: (r) => levelRank(r.kind === "event" ? event.level : r.b.level),
    },
    {
      id: "category",
      header: "Category",
      hideable: true,
      cell: (r) =>
        r.kind === "event" ? (
          <span className="flex items-center gap-2 font-medium">
            <Flag aria-hidden size={16} className="shrink-0" />
            This event
          </span>
        ) : (
          <span className="flex min-w-0 items-center gap-2">
            {categoryIcon(crumbCategory(r.b))}
            <span className="truncate font-mono text-sm">{crumbCategory(r.b)}</span>
          </span>
        ),
      sortValue: (r) => (r.kind === "event" ? null : crumbCategory(r.b)),
    },
    {
      id: "message",
      header: "Message",
      hideable: true,
      wrap: true,
      cell: (r) => (r.kind === "event" ? <span className="font-medium break-words">{eventSummary(event)}</span> : <CrumbMessage b={r.b} />),
      sortValue: (r) => (r.kind === "event" ? eventSummary(event) : (r.b.message ?? "")),
    },
  ];
}

/** The breadcrumbs as a table, oldest first, ending with the event itself. */
export function BreadcrumbsPanel({ event }: { event: ErrorEvent }) {
  const crumbs = [...(event.breadcrumbs ?? [])].sort((a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp));
  const categories = [...new Set(crumbs.map(crumbCategory))].sort();
  const [selected, setSelected] = useState<string[]>([]);
  const [showAll, setShowAll] = useState(false);
  const filtered = selected.length ? crumbs.filter((b) => selected.includes(crumbCategory(b))) : crumbs;
  const hidden = showAll ? 0 : Math.max(0, filtered.length - RECENT_CRUMBS);
  const rows: Row[] = [...filtered.slice(hidden).map((b): Row => ({ kind: "crumb", b, index: crumbs.indexOf(b) })), { kind: "event" }];
  const filter: ReactNode = categories.length > 1 && (
    <MultiSelect
      aria-label="Categories"
      className="w-full sm:w-48"
      placeholder="All categories"
      value={selected}
      onValueChange={setSelected}
      items={categories.map((c) => ({ value: c, label: c }))}
    />
  );
  return (
    <DataTable
      icon={<Footprints />}
      title="Breadcrumbs"
      description="Oldest first, up to the event."
      actions={filter || undefined}
      label="Breadcrumbs"
      // ponytail: arbitrary variant, rax has no per-row highlight prop
      className="[&_tr[aria-current]]:bg-accent-soft"
      rows={rows}
      columns={columns(event)}
      getRowId={(r) => (r.kind === "event" ? "event" : String(r.index))}
      getRowAttrs={(r) => (r.kind === "event" ? { "aria-current": true } : {})}
      pageSize={1000}
      resizable
      storageKey="errors.breadcrumbs"
      toolbar={
        hidden > 0 && (
          <Button size="sm" variant="ghost" onClick={() => setShowAll(true)}>
            Show {hidden} earlier
          </Button>
        )
      }
    />
  );
}
