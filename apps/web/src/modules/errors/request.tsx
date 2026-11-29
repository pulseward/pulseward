// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Globe } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { CodeBlock } from "@a31labs/rax/code-block";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Copyable } from "@/kernel/copy";
import { clip } from "@/kernel/format";
import { textLink } from "./lib";
import type { ErrorEvent } from "./types";

type Req = NonNullable<ErrorEvent["request"]>;

const httpUrl = (u?: string) => (u && /^https?:\/\//i.test(u) ? u : null);

/** The URL with the query string, unless the URL already carries one. */
const fullUrl = (r: Req) => (r.queryString && !r.url?.includes("?") ? `${r.url ?? ""}?${r.queryString}` : (r.url ?? ""));

/** The body as text, pretty-printed when it is JSON (an object, or a string holding JSON). */
export function bodyText(data: unknown): { text: string; json: boolean } {
  if (typeof data !== "string") return { text: JSON.stringify(data, null, 2), json: true };
  try {
    const parsed: unknown = JSON.parse(data);
    if (parsed && typeof parsed === "object") return { text: JSON.stringify(parsed, null, 2), json: true };
  } catch {
    // Not JSON: shown as sent.
  }
  return { text: data, json: false };
}

const hasBody = (r: Req) => r.data !== undefined && r.data !== null && r.data !== "";

/**
 * The request as an HTTP message (request line, headers, body), exactly as stored. Not a curl
 * command: a copied curl replays a possibly state-changing request with one paste, and the
 * scrubbed values ([Filtered]) would make it wrong anyway.
 */
export function rawRequest(r: Req): string {
  const line = [r.method, fullUrl(r)].filter(Boolean).join(" ");
  const headers = (r.headers ?? []).map(([k, v]) => `${k}: ${v}`);
  const body = hasBody(r) ? bodyText(r.data).text : "";
  return [line, ...headers, ...(body ? ["", body] : [])].join("\n");
}

const queryPairs = (q: string) => [...new URLSearchParams(q)];

export function RequestPanel({ r }: { r: Req }) {
  const [mode, setMode] = useState<"formatted" | "raw">("formatted");
  const query = r.queryString ? queryPairs(r.queryString) : [];
  const headers = r.headers ?? [];
  const body = hasBody(r) ? bodyText(r.data) : null;
  const sections = [
    query.length > 0 && {
      value: "query",
      label: "Query",
      count: query.length,
      summary: query.map(([k, v]) => `${k}=${v}`).join("&"),
      content: <KeyValueList items={query.map(([key, value]) => ({ key, value, mono: true }))} />,
    },
    headers.length > 0 && {
      value: "headers",
      label: "Headers",
      count: headers.length,
      summary: headers.map(([k]) => k).join(", "),
      content: <KeyValueList items={headers.map(([key, value]) => ({ key, value, mono: true }))} />,
    },
    body && {
      value: "body",
      label: "Body",
      count: body.text.split("\n").length,
      summary: body.json ? "JSON" : clip(body.text.replace(/\s+/g, " "), 80),
      content: <CodeBlock title={body.json ? "JSON" : "Body"} language={body.json ? "json" : undefined} code={body.text} />,
    },
  ].filter((s) => !!s);
  // Headers are long and rarely the point: collapsed at first, the rest open.
  const [open, setOpen] = useState(sections.filter((s) => s.value !== "headers").map((s) => s.value));
  const href = httpUrl(r.url);

  return (
    <Panel
      icon={<Globe />}
      title="Request"
      actions={
        <SegmentedControl
          label="Request view"
          value={mode}
          onValueChange={(v) => setMode(v as "formatted" | "raw")}
          items={[
            { value: "formatted", label: "Formatted" },
            { value: "raw", label: "Raw", title: "As an HTTP message" },
          ]}
        />
      }
    >
      {mode === "raw" ? (
        <CodeBlock title="HTTP request" code={rawRequest(r)} />
      ) : (
        <div className="flex flex-col gap-4">
          <p className="m-0 flex min-w-0 flex-wrap items-center gap-2">
            {r.method && <span className="font-mono font-semibold">{r.method}</span>}
            {r.url ? (
              <Copyable
                value={r.url}
                what="URL"
                mono
                display={href ? <a href={href} target="_blank" rel="noopener noreferrer" className={textLink}>{r.url}</a> : r.url}
              />
            ) : (
              <span className="text-ink-2">No URL</span>
            )}
          </p>
          {sections.length > 0 && (
            <Accordion
              multiple
              value={open}
              onValueChange={setOpen}
              items={sections.map((s) => ({
                value: s.value,
                title: (
                  <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-left">
                    <span>{s.label}</span>
                    <span className="text-sm font-normal text-ink-2 tabular-nums">{s.value === "body" ? `${s.count} ${s.count === 1 ? "line" : "lines"}` : s.count}</span>
                    {!open.includes(s.value) && <span className="min-w-0 truncate font-mono text-sm font-normal text-ink-2">{clip(s.summary, 80)}</span>}
                  </span>
                ),
                content: s.content,
              }))}
            />
          )}
        </div>
      )}
    </Panel>
  );
}
