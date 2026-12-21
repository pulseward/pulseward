// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook } from "@testing-library/react";
import { useLiveTail } from "./logs";
import type { LogRecord } from "./types";

beforeEach(() => void vi.useFakeTimers({ now: Date.parse("2026-11-22T10:00:00Z") }));
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("shows every record of a burst over one page, and one that arrives late", async () => {
  const at = (ms: number) => new Date(Date.now() + ms).toISOString();
  const record = (id: string, ms: number) => ({ id, timestamp: at(ms) }) as LogRecord;
  let store = [record("first", -5000)];
  let polls = 0;
  // Like the server: records of the range, newest first, 50 unless `limit` says more, keyset pages.
  vi.stubGlobal("fetch", async (url: string) => {
    const q = new URL(url, "http://x").searchParams;
    const after = Number(q.get("cursor") ?? 0);
    const limit = Number(q.get("limit") ?? 50);
    if (!after) polls++;
    const rows = store.filter((l) => l.timestamp >= q.get("from")! && l.timestamp <= q.get("to")!).sort((a, b) => b.timestamp.localeCompare(a.timestamp));
    return new Response(JSON.stringify({ logs: rows.slice(after, after + limit), nextCursor: rows.length > after + limit ? String(after + limit) : null }));
  });
  const { result } = renderHook(() => useLiveTail(true, "/logs?q=x"));
  await act(() => vi.advanceTimersByTimeAsync(0));
  expect(result.current.rows.map((l) => l.id)).toEqual(["first"]);
  store = [...store, ...Array.from({ length: 250 }, (_, i) => record(`b${i}`, i))];
  await act(() => vi.advanceTimersByTimeAsync(2000));
  expect(result.current.rows).toHaveLength(251);
  store = [...store, record("late", -4000)];
  await act(() => vi.advanceTimersByTimeAsync(2000));
  expect(polls).toBe(3);
  expect(result.current.rows.map((l) => l.id)).toContain("first");
  expect(new Set(result.current.rows.map((l) => l.id)).size).toBe(result.current.rows.length);
  expect(result.current.rows.map((l) => l.id)).toContain("late");
});
