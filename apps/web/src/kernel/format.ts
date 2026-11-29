// SPDX-License-Identifier: AGPL-3.0-only

/** A count with the viewer's digit grouping. */
export const fmt = (n: number) => n.toLocaleString();

const compactFmt = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });
/** A count shortened to fit a chart axis (52,931 -> 52.9K). */
export const fmtCompact = (n: number) => compactFmt.format(n);

/** Date and time to the second, for event and log timestamps. */
export const timeFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });

const dateTimeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
/** Date and time to the minute with the year, for schedules and ranges. */
export const fmtDateTime = (iso: string) => dateTimeFmt.format(new Date(iso));

/** A `datetime-local` input value (the viewer's wall clock) from an ISO instant, and back. */
export const toLocalInput = (iso: string) => {
  const d = new Date(iso);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
};
export const fromLocalInput = (v: string) => (v ? new Date(v).toISOString() : null);

/** "brute_force_ip" -> "Brute force ip": a key or enum value as a label. */
/** `s` cut to `n` characters with an ellipsis (chip labels, which never wrap). */
export const clip = (s: string, n = 40) => (s.length > n ? `${s.slice(0, n - 1)}…` : s);

export const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1).replace(/_/g, " ");

/** Another user in module data (assignee, comment author, action creator): never the email (AGENTS.md). */
export type Person = { id: string; name: string; avatarUrl?: string; former?: boolean };

/** A person's display name; "Former member" once they lost access to the project. */
export const personName = (p: Person | null | undefined) => (!p ? "–" : p.former ? "Former member" : p.name || "Unnamed");

/** A form's number kept as text (empty = unset) for rax NumberInput: `value={numOrNull(s)} onValueChange={(v) => setS(numText(v))}`. */
export const numOrNull = (s: string) => (s.trim() === "" || Number.isNaN(Number(s)) ? null : Number(s));
export const numText = (v: number | null) => (v === null ? "" : String(v));
