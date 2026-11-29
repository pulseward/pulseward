// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type ReactNode } from "react";
import { ArrowLeftRight, ChevronRight, Circle, Compass, Database, Flag, Footprints, Keyboard, MousePointerClick, SquareTerminal } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { IconButton } from "@a31labs/rax/icon-button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { MultiSelect } from "@a31labs/rax/select";
import { LevelBadge } from "./lib";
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

const cell = "px-3 py-2 align-top";

function CrumbRows({ b, index }: { b: Crumb; index: number }) {
  const [open, setOpen] = useState(false);
  const hasData = !!b.data && Object.keys(b.data).length > 0;
  const long = (b.message?.length ?? 0) > LONG_MESSAGE;
  const expandable = hasData || long;
  const category = crumbCategory(b);
  const detailsId = `crumb-${index}-details`;
  return (
    <>
      <tr className="border-t border-line">
        <td className={cell}>
          <Time iso={b.timestamp} />
        </td>
        <td className={`${cell} hidden sm:table-cell`}>{b.level && <LevelBadge level={b.level as Level} />}</td>
        <td className={cell}>
          <span className="flex min-w-0 items-center gap-2">
            {categoryIcon(category)}
            <span className="font-mono text-sm break-all">{category}</span>
          </span>
          {b.level && (
            <span className="mt-1 block sm:hidden">
              <LevelBadge level={b.level as Level} />
            </span>
          )}
        </td>
        <td className={`${cell} w-full`}>
          <span className="flex items-start gap-2">
            <span className="min-w-0 flex-1 break-words whitespace-pre-wrap">
              {b.message ? (long && !open ? `${b.message.slice(0, LONG_MESSAGE - 1)}…` : b.message) : hasData ? <span className="text-ink-2">{Object.keys(b.data!).join(", ")}</span> : null}
            </span>
            {expandable && (
              <IconButton
                size="sm"
                variant="ghost"
                label={open ? "Hide details" : "Show details"}
                aria-expanded={open}
                aria-controls={detailsId}
                icon={<ChevronRight aria-hidden size={16} className={open ? "rotate-90" : ""} />}
                onClick={() => setOpen(!open)}
              />
            )}
          </span>
        </td>
      </tr>
      {open && hasData && (
        <tr id={detailsId}>
          <td colSpan={4} className="px-3 pb-3">
            <div className="rounded-ctl bg-surface-2 p-3">
              <KeyValueList items={dataItems(b.data!)} />
            </div>
          </td>
        </tr>
      )}
    </>
  );
}

/** The breadcrumbs as a table, oldest first, ending with the event itself. */
export function BreadcrumbsPanel({ event }: { event: ErrorEvent }) {
  const crumbs = [...(event.breadcrumbs ?? [])].sort((a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp));
  const categories = [...new Set(crumbs.map(crumbCategory))].sort();
  const [selected, setSelected] = useState<string[]>([]);
  const [showAll, setShowAll] = useState(false);
  const filtered = selected.length ? crumbs.filter((b) => selected.includes(crumbCategory(b))) : crumbs;
  const hidden = showAll ? 0 : Math.max(0, filtered.length - RECENT_CRUMBS);
  const rows = filtered.slice(hidden);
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
    <Panel icon={<Footprints />} title="Breadcrumbs" description="Oldest first, up to the event." actions={filter || undefined}>
      {hidden > 0 && (
        <div className="mb-2">
          <Button size="sm" variant="ghost" onClick={() => setShowAll(true)}>
            Show {hidden} earlier
          </Button>
        </div>
      )}
      <div className="-mx-3 overflow-x-auto">
        <table className="w-full border-collapse text-left">
          <thead className="text-sm text-ink-2">
            <tr>
              <th className={`${cell} font-semibold`}>Time</th>
              <th className={`${cell} hidden font-semibold sm:table-cell`}>Level</th>
              <th className={`${cell} font-semibold`}>Category</th>
              <th className={`${cell} font-semibold`}>Message</th>
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 && (
              <tr className="border-t border-line">
                <td colSpan={4} className={`${cell} text-ink-2`}>
                  No breadcrumbs in the selected categories.
                </td>
              </tr>
            )}
            {rows.map((b) => {
              const index = crumbs.indexOf(b);
              return <CrumbRows key={index} b={b} index={index} />;
            })}
            <tr className="border-t border-line bg-accent-soft font-medium" aria-current="true">
              <td className={cell}>
                <Time iso={event.timestamp} />
              </td>
              <td className={`${cell} hidden sm:table-cell`}>
                <LevelBadge level={event.level} />
              </td>
              <td className={cell}>
                <span className="flex items-center gap-2">
                  <Flag aria-hidden size={16} className="shrink-0" />
                  This event
                </span>
              </td>
              <td className={`${cell} break-words`}>{eventSummary(event)}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </Panel>
  );
}
