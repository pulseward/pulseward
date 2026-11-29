// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { useAutoRefresh, useTimeRange } from "./time-range";

const PRESETS = [{ value: "1h", label: "Last hour", ms: 3600e3 }];
const at = (url: string) =>
  function Wrapper({ children }: { children: ReactNode }) {
    return <MemoryRouter initialEntries={[url]}>{children}</MemoryRouter>;
  };

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

it("reads the refresh interval only when offered and for relative ranges", () => {
  expect(renderHook(() => useTimeRange(PRESETS, "1h", { autoRefresh: true }), { wrapper: at("/?refresh=30s") }).result.current.refreshMs).toBe(30e3);
  expect(renderHook(() => useTimeRange(PRESETS, "1h"), { wrapper: at("/?refresh=30s") }).result.current.refreshMs).toBe(0);
  expect(renderHook(() => useTimeRange(PRESETS, "1h", { autoRefresh: true }), { wrapper: at("/?refresh=7s") }).result.current.refreshMs).toBe(0);
  const abs = renderHook(() => useTimeRange(PRESETS, "1h", { autoRefresh: true }), { wrapper: at("/?refresh=1m&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z") });
  expect(abs.result.current.refreshMs).toBe(0);
  expect(abs.result.current.refreshEvery).toBe("1m");
});

it("re-anchors the range every interval, pauses while hidden and catches up when visible", () => {
  vi.useFakeTimers();
  const { result } = renderHook(
    () => {
      const range = useTimeRange(PRESETS, "1h", { autoRefresh: true });
      useAutoRefresh(range);
      return range;
    },
    { wrapper: at("/?refresh=30s") },
  );
  const first = result.current.to;
  act(() => vi.advanceTimersByTime(31e3));
  const second = result.current.to;
  expect(second > first).toBe(true);

  let hidden = true;
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => (hidden ? "hidden" : "visible"));
  act(() => vi.advanceTimersByTime(60e3));
  expect(result.current.to).toBe(second);
  hidden = false;
  act(() => {
    vi.advanceTimersByTime(1e3);
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(result.current.to > second).toBe(true);
});
