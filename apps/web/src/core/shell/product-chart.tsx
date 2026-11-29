// SPDX-License-Identifier: AGPL-3.0-only

import { ChartContainer, ChartTooltip, ChartTooltipContent, chartVar, type ChartConfig } from "@a31labs/rax/chart";
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from "recharts";
import type { SummaryItem } from "@/kernel/module";
import { fmtCompact } from "@/kernel/format";

/**
 * The trends of one product panel (SummaryItem.trend) as one area chart with a time axis and a
 * hover tooltip. The n-th series takes chart slot n+1, like its colour key in the figure row.
 * Lazy-loaded from pages.tsx so Recharts stays out of the shell's initial bundle.
 */
export default function ProductChart({ items, label }: { items: SummaryItem[]; label: string }) {
  const series = items.filter((i): i is SummaryItem & { trend: number[] } => !!i.trend && i.trend.length > 1);
  const first = series[0]!;
  const start = first.trendStart ? Date.parse(first.trendStart) : NaN;
  const step = (first.trendStep ?? 0) * 1000;
  const timed = !Number.isNaN(start) && step > 0;
  const config: ChartConfig = Object.fromEntries(series.map((s, n) => [`s${n}`, { label: s.label, color: `var(--rax-chart-${n + 1})` }]));
  const data = first.trend.map((_, k) => ({
    t: timed ? start + k * step : k,
    ...Object.fromEntries(series.map((s, n) => [`s${n}`, s.trend[k] ?? 0])),
  }));
  const tick = (t: number) => new Date(t).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  const when = (t: number) => new Date(t).toLocaleString(undefined, { weekday: "short", hour: "numeric", minute: "2-digit" });
  return (
    <ChartContainer
      config={config}
      height={140}
      label={`${label}: ${series.map((s) => `${s.label} ${s.value.toLocaleString()}, peak ${Math.max(...s.trend).toLocaleString()}`).join("; ")}`}
    >
      <AreaChart data={data} margin={{ top: 4, right: 4, bottom: 0, left: 0 }}>
        <CartesianGrid vertical={false} />
        <XAxis dataKey="t" hide={!timed} tickFormatter={tick} tickLine={false} axisLine={false} minTickGap={48} />
        <YAxis allowDecimals={false} tickLine={false} axisLine={false} width="auto" tickCount={3} tickFormatter={fmtCompact} />
        {/* ponytail: custom tooltip content gets the raw x value, recharts' labelFormatter is not applied to it */}
        <ChartTooltip
          content={(p) => <ChartTooltipContent active={p.active} payload={p.payload} label={timed && p.active ? when(Number(p.label)) : undefined} hideLabel={!timed} />}
        />
        {series.map((_, n) => (
          <Area
            key={n}
            dataKey={`s${n}`}
            type="monotone"
            stroke={chartVar(`s${n}`)}
            strokeWidth={2}
            fill={chartVar(`s${n}`)}
            fillOpacity={0.12}
            isAnimationActive={false}
          />
        ))}
      </AreaChart>
    </ChartContainer>
  );
}
