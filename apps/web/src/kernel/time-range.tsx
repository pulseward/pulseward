// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { RefreshCw } from "lucide-react";
import { IconButton } from "@a31labs/rax/icon-button";
import { Select } from "@a31labs/rax/select";
import { fmtDateTime } from "./format";

export type RangePreset = { value: string; label: string; ms: number };

/** The URL keys of a time range (and its auto-refresh), kept by links inside a module. */
export const TIME_KEYS = ["range", "from", "to", "refresh"];

/** Auto-refresh intervals (`refresh=`; "" = off). */
export const REFRESH_INTERVALS = [
  { value: "", label: "Auto-refresh off", ms: 0 },
  { value: "30s", label: "Every 30 s", ms: 30e3 },
  { value: "1m", label: "Every minute", ms: 60e3 },
  { value: "5m", label: "Every 5 minutes", ms: 300e3 },
] as const;

const nowSecond = () => Math.floor(Date.now() / 1000) * 1000;
const validISO = (s: string | null) => (s && !Number.isNaN(Date.parse(s)) ? new Date(s).toISOString() : null);

/**
 * A time range in the URL, so every view can be shared and reloaded: a preset (`range`, the default
 * one left out) or an absolute `from`/`to` (ISO, e.g. after zooming into a chart). A preset is
 * anchored when the page opened, it was picked or Refresh was pressed, so API paths stay stable
 * between renders. With `autoRefresh`, a relative preset can also re-anchor every `refresh=`
 * interval (run by `TimeRangePicker`): the API paths change, so the page's `useApi` loads run again.
 */
export function useTimeRange(presets: readonly RangePreset[], defaultPreset: string, opts: { autoRefresh?: boolean } = {}) {
  const [params, setParams] = useSearchParams();
  const absFrom = validISO(params.get("from"));
  const absTo = validISO(params.get("to"));
  const absolute = absFrom !== null && absTo !== null && absFrom < absTo;
  const preset = presets.find((p) => p.value === params.get("range")) ?? presets.find((p) => p.value === defaultPreset)!;
  const [anchor, setAnchor] = useState(nowSecond);
  const update = (fn: (p: URLSearchParams) => void) =>
    setParams((p) => {
      for (const k of ["range", "from", "to"]) p.delete(k);
      fn(p);
      return p;
    });
  const interval = (opts.autoRefresh && REFRESH_INTERVALS.find((r) => r.value && r.value === params.get("refresh"))) || REFRESH_INTERVALS[0];
  return {
    presets,
    from: absolute ? absFrom : new Date(anchor - preset.ms).toISOString(),
    to: absolute ? absTo : new Date(anchor).toISOString(),
    absolute,
    /** The preset's value, "custom" for an absolute range. */
    preset: absolute ? "custom" : preset.value,
    /** `?range=` for links to the same preset elsewhere (null = the default). */
    param: absolute || preset.value === defaultPreset ? null : preset.value,
    setPreset: (v: string) => {
      setAnchor(nowSecond());
      update((p) => v !== defaultPreset && p.set("range", v));
    },
    setAbsolute: (f: Date, t: Date) =>
      update((p) => {
        p.set("from", f.toISOString());
        p.set("to", t.toISOString());
      }),
    refresh: () => setAnchor(nowSecond()),
    /** Whether the page offers auto-refresh. */
    autoRefresh: !!opts.autoRefresh,
    /** The auto-refresh interval ("" = off); kept in the URL also for absolute ranges, which never refresh. */
    refreshEvery: interval.value as string,
    /** Milliseconds between refreshes, 0 = off or an absolute range. */
    refreshMs: absolute ? 0 : interval.ms,
    setRefresh: (v: string) =>
      setParams(
        (p) => {
          if (v) p.set("refresh", v);
          else p.delete("refresh");
          return p;
        },
        { replace: true }, // a setting, not a place: Back should not step through intervals
      ),
  };
}

export type TimeRange = ReturnType<typeof useTimeRange>;

/**
 * Re-anchors `range` every `refreshMs` while the tab is visible; a tab that comes back after a
 * missed refresh refreshes at once. `paused` stops it (e.g. while a live tail polls on its own).
 */
export function useAutoRefresh(range: Pick<TimeRange, "refreshMs" | "refresh">, paused = false) {
  const { refreshMs, refresh } = range;
  useEffect(() => {
    if (!refreshMs || paused) return;
    let missed = false;
    const tick = () => {
      if (document.visibilityState === "hidden") missed = true;
      else refresh();
    };
    const onVisible = () => {
      if (document.visibilityState === "visible" && missed) {
        missed = false;
        refresh();
      }
    };
    const id = setInterval(tick, refreshMs);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearInterval(id);
      document.removeEventListener("visibilitychange", onVisible);
    };
    // refresh only sets the anchor: a new function each render must not restart the interval.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshMs, paused]);
}

/**
 * Preset select (plus the absolute range when one is set), a refresh button and, when the range
 * offers it, the auto-refresh interval (disabled for absolute ranges), for a FilterBar. It runs the
 * auto-refresh; `paused` stops it.
 */
export function TimeRangePicker({ range, paused = false }: { range: TimeRange; paused?: boolean }) {
  useAutoRefresh(range, paused);
  const items = range.presets.map((p) => ({ value: p.value, label: p.label }));
  if (range.absolute) items.unshift({ value: "custom", label: `${fmtDateTime(range.from)} – ${fmtDateTime(range.to)}` });
  return (
    <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto sm:flex-nowrap">
      <Select aria-label="Time range" className="min-w-0 flex-1 sm:w-52 sm:flex-none" value={range.preset} onValueChange={(v) => v !== "custom" && range.setPreset(v)} items={items} />
      <IconButton label="Refresh" icon={<RefreshCw aria-hidden />} onClick={range.refresh} disabled={range.absolute} />
      {range.autoRefresh && (
        <Select
          aria-label="Auto-refresh"
          className="w-full sm:w-44"
          value={range.refreshEvery}
          onValueChange={range.setRefresh}
          items={REFRESH_INTERVALS.map((r) => ({ value: r.value, label: r.label }))}
          disabled={range.absolute || paused}
        />
      )}
    </div>
  );
}
