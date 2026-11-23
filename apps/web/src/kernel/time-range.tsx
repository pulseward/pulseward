import { useState } from "react";
import { useSearchParams } from "react-router";
import { RefreshCw } from "lucide-react";
import { IconButton } from "@a31labs/rax/icon-button";
import { Select } from "@a31labs/rax/select";

export type RangePreset = { value: string; label: string; ms: number };

/** The URL keys of a time range, kept by links inside a module. */
export const TIME_KEYS = ["range", "from", "to"];

const nowSecond = () => Math.floor(Date.now() / 1000) * 1000;
const validISO = (s: string | null) => (s && !Number.isNaN(Date.parse(s)) ? new Date(s).toISOString() : null);

/**
 * A time range in the URL, so every view can be shared and reloaded: a preset (`range`, the default
 * one left out) or an absolute `from`/`to` (ISO, e.g. after zooming into a chart). A preset is
 * anchored when the page opened, it was picked or Refresh was pressed, so API paths stay stable
 * between renders.
 */
export function useTimeRange(presets: readonly RangePreset[], defaultPreset: string) {
  const [params, setParams] = useSearchParams();
  const absFrom = validISO(params.get("from"));
  const absTo = validISO(params.get("to"));
  const absolute = absFrom !== null && absTo !== null && absFrom < absTo;
  const preset = presets.find((p) => p.value === params.get("range")) ?? presets.find((p) => p.value === defaultPreset)!;
  const [anchor, setAnchor] = useState(nowSecond);
  const update = (fn: (p: URLSearchParams) => void) =>
    setParams((p) => {
      for (const k of TIME_KEYS) p.delete(k);
      fn(p);
      return p;
    });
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
  };
}

export type TimeRange = ReturnType<typeof useTimeRange>;

const rangeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

/** Preset select (plus the absolute range when one is set) and a refresh button, for a FilterBar. */
export function TimeRangePicker({ range }: { range: TimeRange }) {
  const items = range.presets.map((p) => ({ value: p.value, label: p.label }));
  if (range.absolute) items.unshift({ value: "custom", label: `${rangeFmt.format(new Date(range.from))} – ${rangeFmt.format(new Date(range.to))}` });
  return (
    <div className="flex w-full items-center gap-2 sm:w-auto">
      <Select aria-label="Time range" className="min-w-0 flex-1 sm:w-52 sm:flex-none" value={range.preset} onValueChange={(v) => v !== "custom" && range.setPreset(v)} items={items} />
      <IconButton label="Refresh" icon={<RefreshCw aria-hidden />} onClick={range.refresh} disabled={range.absolute} />
    </div>
  );
}
