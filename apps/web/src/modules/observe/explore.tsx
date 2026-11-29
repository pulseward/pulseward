// SPDX-License-Identifier: AGPL-3.0-only

import { Download } from "lucide-react";
import { BarList } from "@a31labs/rax/bar-list";
import { Button } from "@a31labs/rax/button";
import { Combobox } from "@a31labs/rax/combobox";
import { Menu } from "@a31labs/rax/menu";
import { TimeBars, type BarSeries } from "@/kernel/time-bars";
import { clip, fmt } from "@/kernel/format";
import { LoadError } from "./lib";
import type { FieldList, TopField } from "./types";

/** Export of a list with its current filters (`href(format)`, an API path): plain download links, the session cookie authenticates them. */
export function ExportMenu({ href }: { href: (format: "csv" | "json") => string }) {
  return (
    <Menu
      align="end"
      trigger={
        <Button variant="outline">
          <Download aria-hidden className="size-4" /> Export
        </Button>
      }
      items={[
        { label: "CSV", href: href("csv") },
        { label: "JSON", href: href("json") },
      ]}
      // Not the router's link: the export is a file from the API, not a page.
      renderLink={({ href, children, ...p }) => (
        <a href={href} download {...p}>
          {children}
        </a>
      )}
    />
  );
}

/** The field a chart is grouped by (`groupBy` in the URL): built-in fields first, then the keys of the field list. */
export function GroupByPicker({
  value,
  onChange,
  builtins,
  fields,
}: {
  value: string;
  onChange: (v: string) => void;
  builtins: { value: string; label: string }[];
  fields: FieldList | undefined;
}) {
  const keys = (fields?.fields ?? []).map((f) => f.key).filter((k) => !builtins.some((b) => b.value === k));
  if (value && !keys.includes(value) && !builtins.some((b) => b.value === value)) keys.unshift(value);
  return (
    <Combobox
      aria-label="Group by"
      placeholder="Group by field"
      className="w-full sm:w-48"
      value={value}
      onValueChange={onChange}
      items={[{ value: "", label: "No grouping" }, ...builtins, ...keys.map((k) => ({ value: k, label: k }))]}
    />
  );
}

/** Values drawn as their own series; the rest of the top values join "Other" (rax has 6 chart slots). */
const DRAWN = 5;
const DOT = ["bg-chart-1", "bg-chart-2", "bg-chart-3", "bg-chart-4", "bg-chart-5"];

const valueLabel = (v: string | null) => (v === null ? "(not set)" : v === "" ? '""' : v);

/**
 * Counts by the values of one field: stacked bars over time (the first DRAWN values, the rest as
 * Other) and the top values with their counts, each linking to the list filtered by it (`valueHref`,
 * undefined = no filter for that value).
 */
export function TopValues({
  top,
  error,
  retry,
  noun,
  valueHref,
  onZoom,
}: {
  top: TopField | undefined;
  error?: Error;
  retry: () => void;
  noun: string;
  valueHref: (v: string | null) => string | undefined;
  onZoom?: (from: Date, to: Date) => void;
}) {
  if (error) return <LoadError title={`Could not count ${noun} by field`} error={error} retry={retry} />;
  const drawn = (top?.values ?? []).slice(0, DRAWN);
  const series: BarSeries[] = [
    ...drawn.map((v, i) => ({ key: `v${i}`, label: clip(valueLabel(v.value), 40), color: (i + 1) as BarSeries["color"] })),
    { key: "other", label: "Other", color: "neutral" },
  ];
  const rows = top?.buckets.map((b) => ({
    t: b.t,
    ...Object.fromEntries(drawn.map((_, i) => [`v${i}`, b.counts[i] ?? 0])),
    other: b.other + b.counts.slice(DRAWN).reduce((s, n) => s + n, 0),
  }));
  return (
    <div className="flex flex-col gap-4">
      <TimeBars
        rows={rows}
        series={series}
        interval={top?.interval ?? 60}
        label={`${noun} by ${top?.field ?? "field"}: ${fmt(top?.total ?? 0)} ${noun}`}
        caption={top && `${fmt(top.total)} ${noun} by ${top.field}${onZoom && top.total > 0 ? " · click a bar to zoom in" : ""}`}
        onZoom={onZoom}
      />
      {top && (
        <BarList
          label={`Top values of ${top.field}`}
          showShare
          total={top.total}
          items={[
            ...top.values.map((v, i) => ({
              label: (
                <span className="inline-flex min-w-0 items-center gap-2">
                  {DOT[i] && <span aria-hidden className={`size-2.5 shrink-0 rounded-full ${DOT[i]}`} />}
                  <span className="truncate font-mono" title={valueLabel(v.value)}>{valueLabel(v.value)}</span>
                </span>
              ),
              value: v.count,
              href: valueHref(v.value),
            })),
            ...(top.other > 0 ? [{ label: "Other values", value: top.other }] : []),
          ]}
          empty={{ title: `No ${noun} in this range` }}
        />
      )}
    </div>
  );
}
