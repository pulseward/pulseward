// SPDX-License-Identifier: AGPL-3.0-only

import type { ReactNode } from "react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent, chartVar, type ChartColor } from "@a31labs/rax/chart";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useMode } from "@a31labs/rax/theme-toggle";
import { fmtCompact } from "./format";

/** One stacked series; "primary" is the accent, chart slot 1 in light mode (the pale accent is under 3:1 there, rax DESIGN.md, Chart). */
export type BarSeries = { key: string; label: string; color: ChartColor | "primary" };

/** The `interval` of calendar month buckets (`t` = the first day, UTC). */
export const MONTH = 30 * 86400;

/** Axis ticks for buckets of `interval` seconds: months, dates for days (UTC days, as the server counts), date and hour for hours, else times. */
export function tickFormat(interval: number) {
  const opts: Intl.DateTimeFormatOptions =
    interval >= MONTH
      ? { month: "short", year: "numeric", timeZone: "UTC" }
      : interval >= 86400 ? { month: "short", day: "numeric", timeZone: "UTC" } : interval >= 3600 ? { month: "short", day: "numeric", hour: "numeric" } : { hour: "numeric", minute: "2-digit" };
  const f = new Intl.DateTimeFormat(undefined, opts);
  return (t: string | number) => f.format(new Date(t));
}

const tooltipFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

/**
 * Stacked bars over time buckets (`rows`: `{t: ISO, [series.key]: number}`), the last series on top.
 * `label` names the chart for screen readers; `caption` sums it up below; `onZoom` makes a bar
 * clickable (its bucket as an absolute range). `format` writes the values (default: counts), `legend`
 * names the series below the bars. Skeleton while `rows` is undefined.
 */
export function TimeBars({
  rows,
  series,
  interval,
  label,
  caption,
  onZoom,
  format,
  legend,
}: {
  rows: ({ t: string } & Record<string, string | number>)[] | undefined;
  series: BarSeries[];
  interval: number;
  label: string;
  caption?: ReactNode;
  onZoom?: (from: Date, to: Date) => void;
  format?: (n: number) => string;
  legend?: boolean;
}) {
  const { resolved } = useMode();
  if (!rows) return <Skeleton width="100%" className="h-[180px]" />;
  const tick = tickFormat(interval);
  const config = Object.fromEntries(series.map((s) => [s.key, { label: s.label, color: s.color === "primary" ? (resolved === "light" ? 1 : "accent") : s.color }]));
  return (
    <figure className="m-0 flex flex-col gap-2">
      <ChartContainer config={config} height={180} label={label}>
        <BarChart
          data={rows}
          margin={{ top: 4, right: 4, bottom: 0, left: 0 }}
          onClick={(s) => {
            const b = rows[typeof s?.activeTooltipIndex === "number" ? s.activeTooltipIndex : Number(s?.activeTooltipIndex)];
            if (onZoom && b) onZoom(new Date(b.t), new Date(Date.parse(b.t) + interval * 1000));
          }}
          className={onZoom ? "cursor-pointer" : undefined}
        >
          <CartesianGrid vertical={false} />
          <XAxis dataKey="t" tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={24} />
          <YAxis allowDecimals={false} tickLine={false} axisLine={false} width="auto" tickFormatter={format ?? fmtCompact} />
          <ChartTooltip
            cursor={!!onZoom}
            content={(p) => <ChartTooltipContent active={p.active} payload={p.payload} formatter={format && ((v) => format(Number(v)))} label={p.active ? (interval >= 86400 ? tick(String(p.label)) : tooltipFmt.format(new Date(String(p.label)))) : undefined} />}
          />
          {legend && <ChartLegend content={<ChartLegendContent />} />}
          {series.map((s, i) => (
            <Bar key={s.key} dataKey={s.key} stackId="v" fill={chartVar(s.key)} radius={i === series.length - 1 ? [3, 3, 0, 0] : undefined} maxBarSize={28} />
          ))}
        </BarChart>
      </ChartContainer>
      {caption && <figcaption className="text-sm text-ink-2">{caption}</figcaption>}
    </figure>
  );
}
