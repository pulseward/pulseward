// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";

const UNIT: Record<string, number> = { d: 86400, h: 3600, m: 60, s: 1 };

/** Seconds from "90", "90s", "1d 2h", "1h30m": null for empty text, undefined when it is no duration. */
export function parseDuration(text: string): number | null | undefined {
  const t = text.trim().toLowerCase();
  if (t === "") return null;
  if (/^\d+$/.test(t)) return Number(t);
  if (!/^(\d+\s*[dhms]\s*)+$/.test(t)) return undefined;
  let total = 0;
  for (const [, n, u] of t.matchAll(/(\d+)\s*([dhms])/g)) total += Number(n) * UNIT[u!]!;
  return total;
}

/** "1 day 1 hour 5 seconds": the non-zero parts of a number of seconds. */
export function fmtDuration(seconds: number): string {
  if (seconds === 0) return "0 seconds";
  const parts: string[] = [];
  let rest = seconds;
  for (const [name, size] of [["day", 86400], ["hour", 3600], ["minute", 60], ["second", 1]] as const) {
    const n = Math.floor(rest / size);
    rest -= n * size;
    if (n) parts.push(`${n} ${name}${n === 1 ? "" : "s"}`);
  }
  return parts.join(" ");
}

/**
 * A number of seconds typed as seconds ("90000") or with units ("1d 2h 30m 10s"), with the live
 * reading ("1 day 1 hour") in front of the hint. Same value contract as rax NumberInput; text that is
 * no duration shows an error, keeps the last value and reverts on blur.
 */
export function DurationField({ label, hint, error, value, onValueChange, placeholder }: {
  label: string;
  hint?: string;
  error?: string;
  value: number | null;
  onValueChange: (v: number | null) => void;
  placeholder?: string;
}) {
  const [text, setText] = useState(value === null ? "" : String(value));
  const parsed = parseDuration(text);
  // The value changed from outside (e.g. a type's default): show it.
  if (parsed !== undefined && parsed !== value) setText(value === null ? "" : String(value));
  const reading = parsed === undefined ? "" : parsed === null ? "Seconds, or e.g. 1h 30m" : fmtDuration(parsed);
  return (
    <Field
      label={label}
      hint={[reading, hint].filter(Boolean).join(" · ")}
      error={parsed === undefined ? "Enter seconds, or units like 1d 2h 30m 10s" : error}
    >
      <Input
        value={text}
        inputMode="text"
        placeholder={placeholder}
        onChange={(e) => {
          setText(e.target.value);
          const p = parseDuration(e.target.value);
          if (p !== undefined) onValueChange(p);
        }}
        onBlur={() => {
          if (parseDuration(text) === undefined) setText(value === null ? "" : String(value));
        }}
      />
    </Field>
  );
}
