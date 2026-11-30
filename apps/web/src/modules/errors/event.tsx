// SPDX-License-Identifier: AGPL-3.0-only

import { Fragment, type ReactNode } from "react";
import { Braces, Bug, ListTree, Monitor, MessageSquare, Package } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Copyable } from "@/kernel/copy";
import { Panel } from "@a31labs/rax/panel";
import { BreadcrumbsPanel } from "./breadcrumbs";
import { RequestPanel } from "./request";
import { Exceptions, Threads, useStackView } from "./stacktrace";
import type { ErrorEvent, SourceLinks } from "./types";

const str = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));
const kv = (o: Record<string, unknown> | [string, string][]) =>
  (Array.isArray(o) ? o : Object.entries(o)).map(([key, value]) => ({ key, value: str(value), mono: true }));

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

/** What ingestion could not do for the event (e.g. minified frames without a source map), above its stack. */
function WithNotes({ event, children }: { event: ErrorEvent; children: ReactNode }) {
  if (!event.processingNotes?.length) return children;
  return (
    <div className="flex flex-col gap-4">
      {event.processingNotes.map((n) => (
        <Alert key={n} tone="warn">
          {n}
        </Alert>
      ))}
      {children}
    </div>
  );
}

/** Every section of one event. Sections without data are left out. */
export function EventSections({ event, links }: { event: ErrorEvent; links?: SourceLinks | null }) {
  const stack = useStackView(event, links);
  const hasThreads = (event.threads ?? []).some((t) => t.stacktrace?.frames.length);

  const sections: { title: string; icon: ReactNode; tone?: "danger"; description?: string; actions?: ReactNode; body: ReactNode; show: boolean; panel?: ReactNode }[] = [
    { title: "Message", icon: <MessageSquare />, body: <p className="m-0 break-words whitespace-pre-wrap">{event.message}</p>, show: !!event.message },
    {
      title: "Exception", icon: <Bug />, tone: "danger",
      description: stack.description,
      actions: stack.actions,
      body: (
        <WithNotes event={event}>
          <Exceptions event={event} view={stack.view} />
        </WithNotes>
      ),
      show: nonEmpty(event.exceptions),
    },
    {
      title: "Threads", icon: <ListTree />,
      actions: !nonEmpty(event.exceptions) && stack.actions,
      body: nonEmpty(event.exceptions) ? (
        <Threads event={event} view={stack.view} />
      ) : (
        <WithNotes event={event}>
          <Threads event={event} view={stack.view} />
        </WithNotes>
      ),
      show: hasThreads,
    },
    { title: "Breadcrumbs", icon: null, panel: <BreadcrumbsPanel event={event} />, body: null, show: nonEmpty(event.breadcrumbs) },
    { title: "Request", icon: null, panel: event.request && (
        <div id="event-request" className="scroll-mt-4">
          <RequestPanel r={event.request} />
        </div>
      ), body: null, show: nonEmpty(event.request) },
    { title: "Contexts", icon: <Monitor />, body: event.contexts && <Contexts contexts={event.contexts} />, show: nonEmpty(event.contexts) },
    { title: "Additional data", icon: <Braces />, body: event.extra && <KeyValueList items={kv(event.extra)} />, show: nonEmpty(event.extra) },
    {
      title: "SDK", icon: <Package />,
      body: event.sdk && (
        <KeyValueList
          items={[
            { key: "Name", value: event.sdk.name && <Copyable value={event.sdk.name} what="SDK name" mono /> },
            { key: "Version", value: event.sdk.version && <Copyable value={event.sdk.version} what="SDK version" mono /> },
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
        .map((s) =>
          s.panel ? (
            <Fragment key={s.title}>{s.panel}</Fragment>
          ) : (
            <Panel key={s.title} icon={s.icon} iconTone={s.tone} title={s.title} description={s.description} actions={s.actions || undefined}>
              {s.body}
            </Panel>
          ),
        )}
    </>
  );
}
