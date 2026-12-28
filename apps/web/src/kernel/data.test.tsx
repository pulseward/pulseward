// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { useApi, useCursorList, usePoll } from "./data";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("keeps the data next to the error when a reload of the same path fails", async () => {
  let fail = false;
  vi.stubGlobal("fetch", async () =>
    fail
      ? new Response(JSON.stringify({ error: { code: "x", message: "Server down" } }), { status: 503, headers: { "Content-Type": "application/json" } })
      : new Response(JSON.stringify({ n: 1 }), { status: 200, headers: { "Content-Type": "application/json" } }),
  );
  const { result } = renderHook(() => useApi<{ n: number }>("/api/v1/x"));
  await waitFor(() => expect(result.current.data).toEqual({ n: 1 }));
  fail = true;
  act(() => result.current.reload());
  await waitFor(() => expect(result.current.error).toBeDefined());
  expect(result.current.data).toEqual({ n: 1 });
  expect(result.current.state).toBe("error");
});

it("polls while visible and catches up once when the tab comes back", () => {
  vi.useFakeTimers();
  let state = "visible";
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state as DocumentVisibilityState);
  const reload = vi.fn();
  const { unmount } = renderHook(() => usePoll(reload, 1000));
  vi.advanceTimersByTime(1000);
  expect(reload).toHaveBeenCalledTimes(1);
  state = "hidden";
  vi.advanceTimersByTime(3000);
  expect(reload).toHaveBeenCalledTimes(1);
  state = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  expect(reload).toHaveBeenCalledTimes(2);
  unmount();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

it.each(["before", "after"])("drops a page requested before a reload that arrives %s the fresh first page", async (order) => {
  const pending: { url: string; answer: (body: unknown) => void }[] = [];
  vi.stubGlobal(
    "fetch",
    (url: string) =>
      new Promise((resolve) => {
        pending.push({ url: String(url), answer: (body) => resolve(new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } })) });
      }),
  );
  const answer = (i: number, body: unknown) => act(async () => pending[i]!.answer(body));
  const { result } = renderHook(() => useCursorList<string>("/api/v1/x", "items"));
  await answer(0, { items: ["a", "b"], nextCursor: "b" });
  await waitFor(() => expect(result.current.rows).toEqual(["a", "b"]));
  act(() => void result.current.loadMore());
  act(() => result.current.reload());
  expect(pending).toHaveLength(3);
  const stale = () => answer(1, { items: ["b", "c"], nextCursor: null });
  const fresh = () => answer(2, { items: ["b"], nextCursor: "b2" });
  if (order === "before") {
    await stale();
    await fresh();
  } else {
    await fresh();
    await stale();
  }
  await waitFor(() => expect(result.current.loadingMore).toBe(false));
  await waitFor(() => expect(result.current.rows).toEqual(["b"]));
  expect(result.current.next).toBe("b2");
  // The list still pages on from the fresh first page.
  act(() => void result.current.loadMore());
  expect(pending[3]!.url).toContain("cursor=b2");
  await answer(3, { items: ["d"], nextCursor: null });
  await waitFor(() => expect(result.current.rows).toEqual(["b", "d"]));
});
