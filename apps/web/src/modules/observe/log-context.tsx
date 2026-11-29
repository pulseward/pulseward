// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link } from "react-router";
import { Button } from "@a31labs/rax/button";
import { api } from "@/kernel/api";
import { ListSkeleton } from "@/kernel/data";
import { LoadError, SeverityBadge, timeFmt, useApi, useObserve } from "./lib";
import type { LogContext, LogRecord } from "./types";

type Observe = ReturnType<typeof useObserve>;

/** Time range around a linked record, so the list behind it shows its neighbourhood. */
const LINK_SPAN = 15 * 60e3;

/** Permalink of a log record: the logs page opens it by key (`log`, `at`) within 15 minutes around it. */
export function logHref(o: Observe, l: Pick<LogRecord, "id" | "timestamp">) {
  const t = Date.parse(l.timestamp);
  return o.href("/logs", {
    log: l.id,
    at: l.timestamp,
    range: null,
    from: new Date(t - LINK_SPAN).toISOString(),
    to: new Date(t + LINK_SPAN).toISOString(),
  });
}

/** API path of a record's context; filters do not apply (the server ignores them), the project filter does. */
export const contextPath = (o: Observe, l: Pick<LogRecord, "id" | "timestamp">, before: number, after: number) =>
  o.api("/logs/context", { id: l.id, at: l.timestamp, before: String(before), after: String(after), from: null, to: null, env: null });

const PAGE = 25;

/** The instance a source is told apart by (like the server: service.instance.id, else host and container). */
function instanceOf(l: LogRecord) {
  const r = l.resource ?? {};
  const s = (k: string) => (typeof r[k] === "string" && r[k] ? (r[k] as string) : "");
  return s("service.instance.id") || [s("host.name"), s("container.name")].filter(Boolean).join(" / ");
}

/** The lines of the same source before and after a record, the record highlighted; each line opens its record. */
export function LogContextView({ log }: { log: LogRecord }) {
  const o = useObserve();
  const first = useApi<LogContext>(contextPath(o, log, PAGE, PAGE));
  const [earlier, setEarlier] = useState<{ rows: LogRecord[]; more: boolean } | null>(null);
  const [later, setLater] = useState<{ rows: LogRecord[]; more: boolean } | null>(null);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState<Error | null>(null);
  if (first.error) return <LoadError title="Could not load the context" error={first.error} retry={first.reload} />;
  if (!first.data) return <ListSkeleton rows={4} />;
  const before = [...(earlier?.rows ?? []), ...first.data.before];
  const after = [...first.data.after, ...(later?.rows ?? [])];
  const moreBefore = earlier ? earlier.more : first.data.moreBefore;
  const moreAfter = later ? later.more : first.data.moreAfter;
  const hours = first.data.window / 3600;
  const within = `within ${hours === 1 ? "an hour" : `${hours} hours`}`;

  const load = async (side: "before" | "after") => {
    setBusy(side);
    setError(null);
    try {
      const edge = side === "before" ? before[0]! : after[after.length - 1]!;
      const c = await api<LogContext>(contextPath(o, edge, side === "before" ? PAGE : 0, side === "after" ? PAGE : 0));
      if (side === "before") setEarlier({ rows: [...c.before, ...(earlier?.rows ?? [])], more: c.moreBefore });
      else setLater({ rows: [...(later?.rows ?? []), ...c.after], more: c.moreAfter });
    } catch (e) {
      setError(e as Error);
    }
    setBusy("");
  };

  const instance = instanceOf(log);
  const line = (l: LogRecord, current: boolean) => {
    const content = (
      <>
        <time dateTime={l.timestamp} className="shrink-0 whitespace-nowrap text-ink-2 tabular-nums">
          {timeFmt.format(new Date(l.timestamp))}
        </time>
        <SeverityBadge n={l.severityNumber} text={l.severityText} />
        <span className="min-w-0 truncate font-mono">{l.body}</span>
      </>
    );
    const cls = "flex items-center gap-3 px-3 py-1.5 text-sm";
    return (
      <li key={l.id}>
        {current ? (
          <div className={`${cls} border-l-2 border-accent bg-accent-soft font-medium`} aria-current="true">
            {content}
          </div>
        ) : (
          <Link to={logHref(o, l)} className={`${cls} border-l-2 border-transparent text-ink hover:bg-surface-3`} title="Open this record">
            {content}
          </Link>
        )}
      </li>
    );
  };
  const edgeNote = (more: boolean, side: "before" | "after") =>
    more ? (
      <Button size="sm" variant="ghost" className="self-start" loading={busy === side} onClick={() => void load(side)}>
        {side === "before" ? "Load earlier" : "Load later"}
      </Button>
    ) : (
      <p className="m-0 px-3 text-sm text-ink-2">
        No {side === "before" ? "earlier" : "later"} lines from this source {within} of this record.
      </p>
    );

  return (
    <section className="flex flex-col gap-2" aria-label="Context">
      <h3 className="m-0 text-sm font-semibold text-ink-2">Context</h3>
      <p className="m-0 text-sm text-ink-2">
        Lines of {log.service}
        {instance && ` on ${instance}`} in project {log.project}, read {within} around this record.
      </p>
      {error && <LoadError title="Could not load more lines" error={error} retry={() => setError(null)} />}
      {edgeNote(moreBefore, "before")}
      <ul className="m-0 list-none rounded border border-line bg-surface p-0" aria-label="Surrounding lines">
        {before.map((l) => line(l, false))}
        {line(first.data.log, true)}
        {after.map((l) => line(l, false))}
      </ul>
      {edgeNote(moreAfter, "after")}
    </section>
  );
}
