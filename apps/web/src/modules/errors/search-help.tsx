// SPDX-License-Identifier: AGPL-3.0-only

import type { RefObject } from "react";
import { CircleHelp } from "lucide-react";
import { ChipGroup } from "@a31labs/rax/chip-group";
import { IconButton } from "@a31labs/rax/icon-button";
import { Popover } from "@a31labs/rax/popover";

/**
 * The issue search syntax (apps/server/modules/errors/search.go; keep both in sync). A token ending
 * in ":" is a key the user completes with a value; in an `exclusive` group one token replaces another.
 */
export const SEARCH_SYNTAX: { title: string; hint: string; exclusive?: boolean; tokens: string[] }[] = [
  {
    title: "Status",
    hint: "Overrides the status filter.",
    exclusive: true,
    tokens: ["is:unresolved", "is:resolved", "is:ignored", "is:regressed", "is:resolved_in_release", "is:archived_forever", "is:archived_until_condition_met", "is:archived_until_escalating"],
  },
  { title: "Assignment", hint: "assigned: also takes a user ID.", exclusive: true, tokens: ["is:assigned", "is:unassigned", "assigned:me", "assigned:none"] },
  { title: "Level", hint: "The issue's highest level.", exclusive: true, tokens: ["level:fatal", "level:error", "level:warning", "level:info", "level:debug"] },
  { title: "First seen", hint: "Within the last minutes, hours, days or weeks (m, h, d, w).", exclusive: true, tokens: ["age:-1h", "age:-24h", "age:-7d", "age:-4w"] },
  { title: "Last seen", hint: "Had an event within the last minutes, hours, days or weeks.", exclusive: true, tokens: ["lastSeen:-1h", "lastSeen:-24h", "lastSeen:-7d"] },
  {
    title: "Events",
    hint: "Matches when some event of the issue has the value. env: is short for environment:; firstRelease: is the release the issue first appeared in; trace: takes a 32 hex trace ID.",
    tokens: ["release:", "firstRelease:", "env:", "trace:", "ip:", "user.id:", "user.email:", "user.username:", "user.ip:"],
  },
  { title: "Stack frames", hint: "Some event has a frame whose file or path, function or module contains the text (case-insensitive).", tokens: ["filename:", "function:", "module:"] },
  { title: "Tags", hint: "Any tag key works, like browser.name:Chrome (browser: holds name and version).", tokens: ["browser.name:", "os.name:", "device:", "url:"] },
];

/** Splits q on whitespace outside double quotes, like the server. */
export function searchTokens(q: string): string[] {
  return q.match(/(?:[^\s"]+|"[^"]*"?)+/g) ?? [];
}

const matches = (tok: string, t: string) => {
  const s = tok.replace(/^!/, "");
  return t.endsWith(":") ? s.toLowerCase().startsWith(t.toLowerCase()) : s.toLowerCase() === t.toLowerCase();
};

/** q with token t added or removed; adding drops the other tokens of an exclusive group. */
export function toggleToken(q: string, t: string): string {
  const toks = searchTokens(q);
  if (toks.some((x) => matches(x, t))) return toks.filter((x) => !matches(x, t)).join(" ");
  const group = SEARCH_SYNTAX.find((g) => g.tokens.includes(t));
  const kept = group?.exclusive ? toks.filter((x) => !group.tokens.some((g) => matches(x, g))) : toks;
  return [...kept, t].join(" ");
}

/** The help button beside the issue search: the syntax as chips that toggle their token in the query. */
export function SearchHelp({ query, onQueryChange, inputRef }: { query: string; onQueryChange: (q: string) => void; inputRef: RefObject<HTMLInputElement | null> }) {
  const toks = searchTokens(query);
  const toggle = (t: string) => {
    onQueryChange(toggleToken(query, t));
    if (t.endsWith(":") && !toks.some((x) => matches(x, t))) inputRef.current?.focus(); // the value comes next
  };
  return (
    <Popover aria-label="Search syntax" className="w-[28rem] max-w-[calc(100vw-2rem)] max-h-[70vh] overflow-y-auto" trigger={<IconButton label="Search syntax" icon={<CircleHelp aria-hidden />} variant="ghost" />}>
      <div className="flex flex-col gap-3 text-sm">
        <p className="m-0 font-semibold">Search syntax</p>
        {SEARCH_SYNTAX.map((g) => {
          const on = g.tokens.filter((t) => toks.some((x) => matches(x, t)));
          return (
            <div key={g.title} className="flex flex-col gap-1">
              <p className="m-0 text-ink-2">
                <span className="font-medium text-ink">{g.title}.</span> {g.hint}
              </p>
              <ChipGroup
                label={g.title}
                value={on}
                onValueChange={(v) => {
                  const t = g.tokens.find((x) => v.includes(x) !== on.includes(x));
                  if (t) toggle(t);
                }}
                items={g.tokens.map((t) => ({ value: t, label: <span className="font-mono">{t}</span> }))}
              />
            </div>
          );
        })}
        <p className="m-0 text-ink-2">
          Other words search the title and culprit. Quote values with spaces (<code>browser.name:"Mobile Safari"</code>), put <code>!</code> before a key to exclude it (
          <code>!browser.name:Chrome</code>).
        </p>
      </div>
    </Popover>
  );
}
