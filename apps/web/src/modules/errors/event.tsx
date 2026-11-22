import { useState, type ReactNode } from "react";
import { Braces, Bug, Footprints, Globe, ListTree, Monitor, MessageSquare, Package, Tag, User } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Badge } from "@a31labs/rax/badge";
import { CodeBlock } from "@a31labs/rax/code-block";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { Switch } from "@a31labs/rax/switch";
import { Timeline } from "@a31labs/rax/timeline";
import type { ErrorEvent, Frame, Stacktrace } from "./types";

const str = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));
const kv = (o: Record<string, unknown> | [string, string][]) =>
  (Array.isArray(o) ? o : Object.entries(o)).map(([key, value]) => ({ key, value: str(value), mono: true }));

const frameValue = (i: number) => `frame-${i}`;

/** Frames newest call first; with `inAppOnly`, only in-app frames (unless the stack has none). */
export function visibleFrames(trace: Stacktrace | undefined, inAppOnly: boolean): Frame[] {
  const frames = [...(trace?.frames ?? [])].reverse();
  return inAppOnly && frames.some((f) => f.inApp) ? frames.filter((f) => f.inApp) : frames;
}

/** "file:line:col", or just the file. */
const fileLocation = (file: string, line?: number, col?: number) => [file, line, col].filter((x) => x !== undefined).join(":");

function FrameTitle({ f, showRaw }: { f: Frame; showRaw: boolean }) {
  const file = f.filename || f.absPath || f.module;
  const pos = [f.lineno, f.colno].filter((n) => n !== undefined).join(":");
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-left">
      <span className="font-mono break-all">{f.function || "<anonymous>"}</span>
      {file && (
        <span className="font-mono text-sm font-normal break-all text-ink-2">
          {file}
          {pos && `:${pos}`}
        </span>
      )}
      {f.inApp && <Badge tone="accent">In app</Badge>}
      {showRaw && f.rawFilename && (
        <span className="w-full font-mono text-sm font-normal break-all text-ink-2">Minified: {fileLocation(f.rawFilename, f.rawLineno, f.rawColno)}</span>
      )}
    </span>
  );
}

function FrameBody({ f }: { f: Frame }) {
  const pre = f.preContext ?? [];
  const hasContext = f.contextLine !== undefined;
  const first = (f.lineno ?? pre.length + 1) - pre.length;
  const lines = hasContext ? [...pre, f.contextLine!, ...(f.postContext ?? [])] : [];
  const vars = f.vars && Object.keys(f.vars).length > 0 ? f.vars : null;
  if (!hasContext && !vars) return <p className="m-0 text-ink-2">No source context or variables for this frame.</p>;
  return (
    <div className="flex flex-col gap-4">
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

export function StackFrames({ trace, inAppOnly, showRaw = false }: { trace: Stacktrace | undefined; inAppOnly: boolean; showRaw?: boolean }) {
  const frames = visibleFrames(trace, inAppOnly);
  if (!frames.length) return <p className="m-0 text-ink-2">No stack trace.</p>;
  return (
    <Accordion
      key={String(inAppOnly)}
      multiple
      defaultValue={[frameValue(0)]}
      items={frames.map((f, i) => ({ value: frameValue(i), title: <FrameTitle f={f} showRaw={showRaw} />, content: <FrameBody f={f} /> }))}
    />
  );
}

/** The raised exception first, then what caused it (Sentry sends the causes first). */
function Exceptions({ event, inAppOnly, showRaw }: { event: ErrorEvent; inAppOnly: boolean; showRaw: boolean }) {
  const chain = [...(event.exceptions ?? [])].reverse();
  return (
    <div className="flex flex-col gap-6">
      {chain.map((ex, i) => (
        <section key={i} className="flex flex-col gap-3">
          {i > 0 && <p className="m-0 text-sm font-semibold text-ink-2">Caused by</p>}
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="m-0 font-mono text-base font-semibold break-all">{ex.type}</h3>
            {ex.mechanism?.handled === false && <Badge tone="danger">Unhandled</Badge>}
            {ex.mechanism && <Badge>{ex.mechanism.type}</Badge>}
          </div>
          {ex.value && <p className="m-0 break-words whitespace-pre-wrap">{ex.value}</p>}
          <StackFrames trace={ex.stacktrace} inAppOnly={inAppOnly} showRaw={showRaw} />
        </section>
      ))}
    </div>
  );
}

function Threads({ event, inAppOnly, showRaw }: { event: ErrorEvent; inAppOnly: boolean; showRaw: boolean }) {
  const threads = (event.threads ?? []).filter((t) => t.stacktrace?.frames.length);
  return (
    <div className="flex flex-col gap-6">
      {threads.map((t, i) => (
        <section key={t.id ?? i} className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="m-0 text-base font-semibold break-all">{t.name || `Thread ${t.id ?? i + 1}`}</h3>
            {t.crashed && <Badge tone="danger">Crashed</Badge>}
            {t.current && <Badge>Current</Badge>}
          </div>
          <StackFrames trace={t.stacktrace} inAppOnly={inAppOnly} showRaw={showRaw} />
        </section>
      ))}
    </div>
  );
}

const crumbTone = (level?: string) =>
  level === "error" || level === "fatal" ? "danger" : level === "warning" ? "warn" : level === "info" ? "info" : "neutral";

function Breadcrumbs({ event }: { event: ErrorEvent }) {
  const crumbs = [...(event.breadcrumbs ?? [])].reverse();
  return (
    <Timeline
      items={crumbs.map((b, i) => ({
        id: String(i),
        tone: crumbTone(b.level),
        title: <span className="break-all">{b.category || b.type || "default"}</span>,
        time: new Date(b.timestamp).toLocaleTimeString(),
        description: (
          <span className="flex flex-col gap-1 break-words">
            {b.message && <span>{b.message}</span>}
            {b.data && Object.keys(b.data).length > 0 && <span className="font-mono break-all">{str(b.data)}</span>}
          </span>
        ),
      }))}
    />
  );
}

function Request({ r }: { r: NonNullable<ErrorEvent["request"]> }) {
  return (
    <div className="flex flex-col gap-4">
      <KeyValueList
        items={[
          { key: "Method", value: r.method ?? "–", mono: true },
          { key: "URL", value: r.url ?? "–", mono: true },
          ...(r.queryString ? [{ key: "Query", value: r.queryString, mono: true }] : []),
        ]}
      />
      {r.headers && r.headers.length > 0 && (
        <div className="flex flex-col gap-2">
          <h3 className="m-0 text-base font-semibold">Headers</h3>
          <KeyValueList items={kv(r.headers)} />
        </div>
      )}
      {r.data !== undefined && r.data !== null && <CodeBlock title="Body" code={typeof r.data === "string" ? r.data : JSON.stringify(r.data, null, 2)} />}
    </div>
  );
}

function Contexts({ contexts }: { contexts: Record<string, unknown> }) {
  return (
    <div className="grid gap-6 md:grid-cols-2">
      {Object.entries(contexts).map(([name, value]) => (
        <section key={name} className="flex min-w-0 flex-col gap-2">
          <h3 className="m-0 text-base font-semibold break-all">{name}</h3>
          {value && typeof value === "object" && !Array.isArray(value) ? (
            <KeyValueList items={kv(value as Record<string, unknown>)} />
          ) : (
            <span className="font-mono break-all">{str(value)}</span>
          )}
        </section>
      ))}
    </div>
  );
}

const nonEmpty = (o: object | undefined): o is object => !!o && Object.keys(o).length > 0;

/** Every section of one event. Sections without data are left out. */
export function EventSections({ event }: { event: ErrorEvent }) {
  const traces = [...(event.exceptions ?? []).map((e) => e.stacktrace), ...(event.threads ?? []).map((t) => t.stacktrace)];
  const anyInApp = traces.some((t) => t?.frames.some((f) => f.inApp));
  const [inAppOnly, setInAppOnly] = useState(anyInApp);
  const anyRaw = traces.some((t) => t?.frames.some((f) => f.rawFilename));
  const [showRaw, setShowRaw] = useState(false);
  const toggle = (anyInApp || anyRaw) && (
    <div className="flex flex-wrap gap-x-6 gap-y-2">
      {anyRaw && <Switch label="Minified locations" checked={showRaw} onCheckedChange={setShowRaw} />}
      {anyInApp && <Switch label="Only in-app frames" checked={inAppOnly} onCheckedChange={setInAppOnly} />}
    </div>
  );
  const hasThreads = (event.threads ?? []).some((t) => t.stacktrace?.frames.length);

  const sections: { title: string; icon: ReactNode; tone?: "danger"; description?: string; actions?: ReactNode; body: ReactNode; show: boolean }[] = [
    { title: "Message", icon: <MessageSquare />, body: <p className="m-0 break-words whitespace-pre-wrap">{event.message}</p>, show: !!event.message },
    {
      title: "Exception", icon: <Bug />, tone: "danger",
      description: "The raised exception first, frames newest call first.",
      actions: toggle,
      body: <Exceptions event={event} inAppOnly={inAppOnly} showRaw={showRaw} />,
      show: nonEmpty(event.exceptions),
    },
    {
      title: "Threads", icon: <ListTree />,
      actions: !nonEmpty(event.exceptions) && toggle,
      body: <Threads event={event} inAppOnly={inAppOnly} showRaw={showRaw} />,
      show: hasThreads,
    },
    { title: "Breadcrumbs", icon: <Footprints />, description: "Newest first.", body: <Breadcrumbs event={event} />, show: nonEmpty(event.breadcrumbs) },
    { title: "Request", icon: <Globe />, body: event.request && <Request r={event.request} />, show: nonEmpty(event.request) },
    { title: "User", icon: <User />, body: event.user && <KeyValueList items={kv(event.user)} />, show: nonEmpty(event.user) },
    { title: "Tags", icon: <Tag />, body: event.tags && <KeyValueList items={kv(event.tags)} />, show: nonEmpty(event.tags) },
    { title: "Contexts", icon: <Monitor />, body: event.contexts && <Contexts contexts={event.contexts} />, show: nonEmpty(event.contexts) },
    { title: "Additional data", icon: <Braces />, body: event.extra && <KeyValueList items={kv(event.extra)} />, show: nonEmpty(event.extra) },
    {
      title: "SDK", icon: <Package />,
      body: event.sdk && (
        <KeyValueList
          items={[
            { key: "Name", value: event.sdk.name, mono: true },
            { key: "Version", value: event.sdk.version, mono: true },
          ]}
        />
      ),
      show: !!event.sdk,
    },
  ];

  return (
    <>
      {sections
        .filter((s) => s.show)
        .map((s) => (
          <Panel key={s.title} icon={s.icon} iconTone={s.tone} title={s.title} description={s.description} actions={s.actions || undefined}>
            {s.body}
          </Panel>
        ))}
      <Accordion items={[{ value: "raw", title: "Raw JSON", content: <CodeBlock title="JSON" language="json" code={JSON.stringify(event, null, 2)} /> }]} />
    </>
  );
}
