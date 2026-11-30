// SPDX-License-Identifier: AGPL-3.0-only

// Stack traces of an event: exceptions and threads, grouped library frames, raw text.
import { useState, type ReactNode } from "react";
import { Copy, ExternalLink } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { Switch } from "@a31labs/rax/switch";
import { Copyable, useCopy } from "@/kernel/copy";
import { textLink } from "@/kernel/entity-link";
import type { ErrorEvent, Frame, SourceLinks, Stacktrace } from "./types";

export type FrameMode = "app" | "full" | "raw";
export type FrameOrder = "newest" | "oldest";
/** `links`: the frames' files in the project's repository (event API sourceLinks). */
export type StackView = { mode: FrameMode; order: FrameOrder; showRaw: boolean; links?: SourceLinks | null };

/** A frame's file and line in the repository, when the project has one and the frame is in app. */
export function frameUrl(links: SourceLinks | null | undefined, f: Frame): string | undefined {
  if (!links || !f.inApp) return undefined;
  const url = (f.filename && links.files[f.filename]) || (f.absPath && links.files[f.absPath]);
  return url ? (f.lineno ? `${url}${links.lineAnchor}${f.lineno}` : url) : undefined;
}

type Indexed = { frame: Frame; index: number };
/** One row of a stack: a frame, or a run of library frames folded into one row (App mode). */
export type FrameRow = ({ kind: "frame" } & Indexed) | { kind: "library"; frames: Indexed[]; packages: string[] };

/** Rows shown before "Show N more frames"; a stack only a little longer is shown whole. */
export const FRAME_LIMIT = 20;
const ORDER_KEY = "pulseward:errors.frameOrder";

const str = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));
const kv = (o: Record<string, unknown>) => Object.entries(o).map(([key, value]) => ({ key, value: str(value), mono: true }));
const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`;

/** "file:line:col", or just the file. */
const fileLocation = (file: string, line?: number, col?: number) => [file, line, col].filter((x) => x !== undefined).join(":");

/** Where a frame points: the minified location with `showRaw` (when a source map rewrote it), else the source. */
export function frameLocation(f: Frame, showRaw = false): string {
  if (showRaw && f.rawFilename) return fileLocation(f.rawFilename, f.rawLineno, f.rawColno);
  const file = f.filename || f.absPath || f.module;
  return file ? fileLocation(file, f.lineno, f.colno) : "";
}

/** A short package name for a library frame: the npm or Python package, else the module's first two parts. */
export function packageOf(f: Frame): string {
  const path = f.filename || f.absPath || "";
  const node = path.match(/node_modules\/((?:@[^/]+\/)?[^/]+)/);
  if (node) return node[1]!;
  const py = path.match(/(?:site|dist)-packages\/([^/]+)/);
  if (py) return py[1]!;
  return f.module ? f.module.split(".").slice(0, 2).join(".") : "";
}

/** Frames with their index in Sentry's order (oldest call first), listed in `order`. */
export function orderedFrames(trace: Stacktrace | undefined, order: FrameOrder): Indexed[] {
  const frames = (trace?.frames ?? []).map((frame, index) => ({ frame, index }));
  return order === "newest" ? frames.reverse() : frames;
}

/** With `appOnly` (and some in-app frames), each run of library frames becomes one row; else every frame is a row. */
export function groupFrames(frames: Indexed[], appOnly: boolean): FrameRow[] {
  const fold = appOnly && frames.some((f) => f.frame.inApp);
  const rows: FrameRow[] = [];
  for (const f of frames) {
    const last = rows.at(-1);
    if (!fold || f.frame.inApp) rows.push({ kind: "frame", ...f });
    else if (last?.kind === "library") last.frames.push(f);
    else rows.push({ kind: "library", frames: [f], packages: [] });
  }
  for (const r of rows) if (r.kind === "library") r.packages = [...new Set(r.frames.map((f) => packageOf(f.frame)).filter(Boolean))];
  return rows;
}

/**
 * The first `limit` rows from the crash end: the top with newest first, the bottom with oldest first
 * (then the hidden rows sit `above`). `hidden` counts frames, a library row counting all of its own.
 */
export function truncateRows(rows: FrameRow[], newestFirst: boolean, limit = FRAME_LIMIT): { shown: FrameRow[]; hidden: number; above: boolean } {
  if (rows.length <= limit + 2) return { shown: rows, hidden: 0, above: false };
  const [shown, rest] = newestFirst ? [rows.slice(0, limit), rows.slice(limit)] : [rows.slice(-limit), rows.slice(0, -limit)];
  return { shown, hidden: rest.reduce((n, r) => n + (r.kind === "library" ? r.frames.length : 1), 0), above: !newestFirst };
}

/** One "    at fn (file:line:col)" line per frame, in `order`. */
function traceLines(trace: Stacktrace | undefined, order: FrameOrder, showRaw: boolean): string[] {
  return orderedFrames(trace, order).map(({ frame }) => `    at ${frame.function || "<anonymous>"} (${frameLocation(frame, showRaw) || "?"})`);
}

const exceptionHeader = (ex: NonNullable<ErrorEvent["exceptions"]>[number]) => `${ex.type}${ex.value ? `: ${ex.value}` : ""}`;

/** The exception chain as plain text: the raised exception first, then each "Caused by". */
export function rawExceptions(event: ErrorEvent, order: FrameOrder, showRaw = false): string {
  return [...(event.exceptions ?? [])]
    .reverse()
    .map((ex, i) => [`${i > 0 ? "Caused by: " : ""}${exceptionHeader(ex)}`, ...traceLines(ex.stacktrace, order, showRaw)].join("\n"))
    .join("\n\n");
}

/** Every thread with frames as plain text. */
export function rawThreads(event: ErrorEvent, order: FrameOrder, showRaw = false): string {
  return withFrames(event.threads)
    .map((t, i) => [`Thread ${t.name || t.id || i + 1}${t.crashed ? " (crashed)" : ""}`, ...traceLines(t.stacktrace, order, showRaw)].join("\n"))
    .join("\n\n");
}

const withFrames = (threads: ErrorEvent["threads"]) => (threads ?? []).filter((t) => t.stacktrace?.frames.length);

function loadOrder(): FrameOrder {
  try {
    return localStorage.getItem(ORDER_KEY) === "oldest" ? "oldest" : "newest";
  } catch {
    return "newest";
  }
}

/** The stack trace settings of the event page and their controls for the panel actions. */
export function useStackView(event: ErrorEvent, links?: SourceLinks | null): { view: StackView; actions: ReactNode; description: string } {
  const traces = [...(event.exceptions ?? []).map((e) => e.stacktrace), ...(event.threads ?? []).map((t) => t.stacktrace)];
  // App and Full differ only when a stack mixes app and library frames.
  const mixed = traces.some((t) => t?.frames.some((f) => f.inApp) && t.frames.some((f) => !f.inApp));
  const anyRaw = traces.some((t) => t?.frames.some((f) => f.rawFilename));
  const [picked, setMode] = useState<FrameMode>(mixed ? "app" : "full");
  const [order, setOrder] = useState<FrameOrder>(loadOrder);
  const [showRaw, setShowRaw] = useState(false);
  const copy = useCopy();
  const mode = picked === "app" && !mixed ? "full" : picked;

  const changeOrder = (o: FrameOrder) => {
    setOrder(o);
    try {
      localStorage.setItem(ORDER_KEY, o);
    } catch {
      // ponytail: a remembered order is a convenience; blocked storage keeps the default.
    }
  };
  const text = () => (event.exceptions?.length ? rawExceptions(event, order, showRaw) : rawThreads(event, order, showRaw));

  const actions = (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
      <SegmentedControl
        label="Frames"
        value={mode}
        onValueChange={setMode}
        items={[
          ...(mixed ? [{ value: "app" as const, label: "App", title: "In-app frames, library frames grouped" }] : []),
          { value: "full", label: "Full", title: "Every frame" },
          { value: "raw", label: "Raw", title: "The trace as plain text" },
        ]}
      />
      <Select
        aria-label="Frame order"
        className="w-full sm:w-48"
        value={order}
        onValueChange={changeOrder}
        items={[
          { value: "newest", label: "Newest call first" },
          { value: "oldest", label: "Oldest call first" },
        ]}
      />
      {anyRaw && <Switch label="Minified locations" checked={showRaw} onCheckedChange={setShowRaw} />}
      <Button size="sm" onClick={() => void copy(text(), "Trace copied")}>
        <Copy aria-hidden /> Copy trace
      </Button>
    </div>
  );
  return { view: { mode, order, showRaw, links }, actions, description: `The raised exception first, frames ${order} call first.` };
}

function FrameTitle({ f, showRaw }: { f: Frame; showRaw: boolean }) {
  const loc = frameLocation(f);
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-left">
      <span className="font-mono break-all">{f.function || "<anonymous>"}</span>
      {loc && <span className="font-mono text-sm font-normal break-all text-ink-2">{loc}</span>}
      {f.inApp && <Badge tone="accent">In app</Badge>}
      {showRaw && f.rawFilename && (
        <span className="w-full font-mono text-sm font-normal break-all text-ink-2">Minified: {frameLocation(f, true)}</span>
      )}
    </span>
  );
}

function FrameBody({ f, links }: { f: Frame; links?: SourceLinks | null }) {
  const pre = f.preContext ?? [];
  const hasContext = f.contextLine !== undefined;
  const first = (f.lineno ?? pre.length + 1) - pre.length;
  const lines = hasContext ? [...pre, f.contextLine!, ...(f.postContext ?? [])] : [];
  const vars = f.vars && Object.keys(f.vars).length > 0 ? f.vars : null;
  const loc = frameLocation(f);
  const repo = frameUrl(links, f);
  return (
    <div className="flex flex-col gap-4">
      {(loc || repo) && (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          {loc && <Copyable value={loc} what="file location" mono />}
          {repo && (
            <a href={repo} target="_blank" rel="noopener noreferrer" className={`inline-flex items-center gap-1 ${textLink}`} title={`Open in the repository at ${links!.commit ? `commit ${links!.ref.slice(0, 12)}` : `branch ${links!.ref}`}`}>
              View in repository <ExternalLink aria-hidden className="size-3.5" />
            </a>
          )}
        </div>
      )}
      {!hasContext && !vars && <p className="m-0 text-ink-2">No source context or variables for this frame.</p>}
      {hasContext && (
        <div className="overflow-x-auto rounded-ctl border border-line bg-surface-2 py-2 font-mono text-sm" tabIndex={0} aria-label="Source context">
          {lines.map((line, i) => {
            const current = i === pre.length;
            return (
              <div key={i} className={`flex min-w-max border-l-2 px-3 ${current ? "border-accent bg-accent-soft font-medium" : "border-transparent"}`} aria-current={current || undefined}>
                <span className="w-12 shrink-0 pr-3 text-right text-ink-2 select-none">{first + i}</span>
                <span className="whitespace-pre">{line || " "}</span>
              </div>
            );
          })}
        </div>
      )}
      {vars && (
        <div className="flex flex-col gap-2">
          <h4 className="m-0 font-semibold">Variables</h4>
          <KeyValueList items={kv(vars)} />
        </div>
      )}
    </div>
  );
}

const MAX_PACKAGES = 3;
const rowValue = (r: FrameRow) => (r.kind === "frame" ? `frame-${r.index}` : `lib-${r.frames[0]!.index}`);
const frameItem = (f: Indexed, view: StackView) => ({ value: `frame-${f.index}`, title: <FrameTitle f={f.frame} showRaw={view.showRaw} />, content: <FrameBody f={f.frame} links={view.links} /> });

function rowItem(r: FrameRow, view: StackView) {
  if (r.kind === "frame") return frameItem(r, view);
  const extra = r.packages.length - MAX_PACKAGES;
  return {
    value: rowValue(r),
    title: (
      <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-left">
        <span>{plural(r.frames.length, "library frame")}</span>
        {r.packages.length > 0 && (
          <span className="font-mono text-sm font-normal break-all text-ink-2">
            {r.packages.slice(0, MAX_PACKAGES).join(", ")}
            {extra > 0 && ` and ${extra} more`}
          </span>
        )}
      </span>
    ),
    content: <Accordion multiple items={r.frames.map((f) => frameItem(f, view))} />,
  };
}

export function StackFrames({ trace, view }: { trace: Stacktrace | undefined; view: StackView }) {
  const [showAll, setShowAll] = useState(false);
  const rows = groupFrames(orderedFrames(trace, view.order), view.mode === "app");
  if (!rows.length) return <p className="m-0 text-ink-2">No stack trace.</p>;
  const newestFirst = view.order === "newest";
  const { shown, hidden, above } = showAll ? { shown: rows, hidden: 0, above: false } : truncateRows(rows, newestFirst);
  // The frame nearest the crash starts open.
  const frames = shown.filter((r) => r.kind === "frame");
  const crash = newestFirst ? frames[0] : frames.at(-1);
  const more = hidden > 0 && (
    <Button variant="ghost" size="sm" className="self-start" onClick={() => setShowAll(true)}>
      Show {plural(hidden, "more frame")}
    </Button>
  );
  return (
    <div className="flex flex-col gap-2">
      {above && more}
      <Accordion key={view.mode} multiple defaultValue={crash ? [rowValue(crash)] : []} items={shown.map((r) => rowItem(r, view))} />
      {!above && more}
    </div>
  );
}

type Exception = NonNullable<ErrorEvent["exceptions"]>[number];

function ExceptionBadges({ ex }: { ex: Exception }) {
  return (
    <>
      {ex.mechanism?.handled === false && <Badge tone="danger">Unhandled</Badge>}
      {ex.mechanism && <Badge>{ex.mechanism.type}</Badge>}
    </>
  );
}

/** The frame a collapsed exception names: the newest in-app frame, else the newest. */
function topFrame(trace: Stacktrace | undefined): Frame | undefined {
  const frames = orderedFrames(trace, "newest").map((f) => f.frame);
  return frames.find((f) => f.inApp) ?? frames[0];
}

function ExceptionTitle({ ex, cause, open }: { ex: Exception; cause: boolean; open: boolean }) {
  const top = open ? undefined : topFrame(ex.stacktrace);
  return (
    <span className="flex min-w-0 flex-col gap-1 text-left">
      <span className="flex min-w-0 flex-wrap items-center gap-2">
        {cause && <span className="text-sm text-ink-2">Caused by</span>}
        <span className="font-mono break-all">{ex.type}</span>
        <ExceptionBadges ex={ex} />
      </span>
      {ex.value && <span className={`font-normal break-words ${open ? "whitespace-pre-wrap" : "line-clamp-2"}`}>{ex.value}</span>}
      {top && (
        <span className="font-mono text-sm font-normal break-all text-ink-2">
          {top.function || "<anonymous>"} {frameLocation(top)}
        </span>
      )}
    </span>
  );
}

/** The raised exception first, then what caused it (Sentry sends the causes first). */
export function Exceptions({ event, view }: { event: ErrorEvent; view: StackView }) {
  const chain = [...(event.exceptions ?? [])].reverse();
  const [open, setOpen] = useState(["ex-0"]);
  if (view.mode === "raw") return <CodeBlock title="Trace" code={rawExceptions(event, view.order, view.showRaw)} />;
  if (chain.length === 1) {
    const ex = chain[0]!;
    return (
      <section className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="m-0 font-mono text-base font-semibold break-all">{ex.type}</h3>
          <ExceptionBadges ex={ex} />
        </div>
        {ex.value && <p className="m-0 break-words whitespace-pre-wrap">{ex.value}</p>}
        <StackFrames trace={ex.stacktrace} view={view} />
      </section>
    );
  }
  return (
    <Accordion
      multiple
      value={open}
      onValueChange={setOpen}
      items={chain.map((ex, i) => ({
        value: `ex-${i}`,
        title: <ExceptionTitle ex={ex} cause={i > 0} open={open.includes(`ex-${i}`)} />,
        content: <StackFrames trace={ex.stacktrace} view={view} />,
      }))}
    />
  );
}

export function Threads({ event, view }: { event: ErrorEvent; view: StackView }) {
  const threads = withFrames(event.threads);
  if (view.mode === "raw") return <CodeBlock title="Threads" code={rawThreads(event, view.order, view.showRaw)} />;
  return (
    <div className="flex flex-col gap-6">
      {threads.map((t, i) => (
        <section key={t.id ?? i} className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="m-0 text-base font-semibold break-all">{t.name || `Thread ${t.id ?? i + 1}`}</h3>
            {t.crashed && <Badge tone="danger">Crashed</Badge>}
            {t.current && <Badge>Current</Badge>}
          </div>
          <StackFrames trace={t.stacktrace} view={view} />
        </section>
      ))}
    </div>
  );
}
