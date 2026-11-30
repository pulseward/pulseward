// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { EventSections } from "./event";
import { type FrameRow, frameUrl, groupFrames, orderedFrames, packageOf, rawExceptions, truncateRows } from "./stacktrace";
import type { ErrorEvent, Frame } from "./types";

afterEach(() => {
  cleanup();
  localStorage.clear();
});

const frame = (fn: string, inApp: boolean, extra: Partial<Frame> = {}): Frame => ({ function: fn, filename: `${fn}.js`, lineno: 10, inApp, ...extra });
const fnOf = (r?: FrameRow) => (r?.kind === "frame" ? r.frame.function : undefined);
const lib = (fn: string, pkg: string) => frame(fn, false, { filename: `/app/node_modules/${pkg}/index.js` });

describe("frame logic", () => {
  it("names packages", () => {
    expect(packageOf(lib("a", "@scope/pkg"))).toBe("@scope/pkg");
    expect(packageOf(frame("a", false, { filename: "/usr/lib/python3/site-packages/django/core.py" }))).toBe("django");
    expect(packageOf(frame("a", false, { filename: undefined, module: "org.springframework.web.Servlet" }))).toBe("org.springframework");
  });

  it("links in-app frames into the repository", () => {
    const links = { ref: "abc1234", commit: true, lineAnchor: "#L", files: { "app:///src/a.ts": "https://github.com/acme/web/blob/abc1234/src/a.ts" } };
    expect(frameUrl(links, frame("a", true, { filename: "app:///src/a.ts", lineno: 7 }))).toBe("https://github.com/acme/web/blob/abc1234/src/a.ts#L7");
    expect(frameUrl(links, frame("a", true, { filename: "x.js", absPath: "app:///src/a.ts", lineno: undefined }))).toBe("https://github.com/acme/web/blob/abc1234/src/a.ts");
    expect(frameUrl(links, frame("a", false, { filename: "app:///src/a.ts" }))).toBeUndefined();
    expect(frameUrl(null, frame("a", true, { filename: "app:///src/a.ts" }))).toBeUndefined();
  });

  it("folds runs of library frames in App mode, newest first", () => {
    // Sentry order: oldest call first.
    const frames = [lib("boot", "express"), lib("route", "express"), frame("handler", true), lib("q", "pg"), lib("r", "pg-pool")];
    const rows = groupFrames(orderedFrames({ frames }, "newest"), true);
    expect(rows.map((r) => (r.kind === "frame" ? r.frame.function : `${r.frames.length}:${r.packages.join(",")}`))).toEqual(["2:pg-pool,pg", "handler", "2:express"]);
    expect(groupFrames(orderedFrames({ frames }, "newest"), false)).toHaveLength(5);
    // A stack without app frames is never folded.
    expect(groupFrames(orderedFrames({ frames: [lib("a", "x"), lib("b", "x")] }, "newest"), true)).toHaveLength(2);
  });

  it("truncates long stacks from the crash end", () => {
    const rows = groupFrames(orderedFrames({ frames: Array.from({ length: 30 }, (_, i) => frame(`f${i}`, true)) }, "newest"), false);
    const newest = truncateRows(rows, true, 20);
    expect(newest.shown).toHaveLength(20);
    expect(newest.hidden).toBe(10);
    expect(newest.above).toBe(false);
    expect(fnOf(newest.shown[0])).toBe("f29");
    const oldest = truncateRows([...rows].reverse(), false, 20);
    expect(oldest.above).toBe(true);
    expect(fnOf(oldest.shown.at(-1))).toBe("f29");
    // Two rows over the limit stay whole.
    expect(truncateRows(rows.slice(0, 22), true, 20).hidden).toBe(0);
  });

  it("prints the chain as plain text", () => {
    const event = {
      exceptions: [
        { type: "CauseError", stacktrace: { frames: [frame("causeFn", true)] } },
        { type: "TypeError", value: "x is undefined", stacktrace: { frames: [frame("main", true), frame("handler", true, { colno: 5, rawFilename: "min.js", rawLineno: 1, rawColno: 99 })] } },
      ],
    } as ErrorEvent;
    expect(rawExceptions(event, "newest")).toBe(
      "TypeError: x is undefined\n    at handler (handler.js:10:5)\n    at main (main.js:10)\n\nCaused by: CauseError\n    at causeFn (causeFn.js:10)",
    );
    expect(rawExceptions(event, "oldest", true).split("\n").slice(1, 3)).toEqual(["    at main (main.js:10)", "    at handler (min.js:1:99)"]);
  });
});

describe("stack trace panel", () => {
  const event: ErrorEvent = {
    eventId: "e1",
    timestamp: "2026-11-22T10:00:00Z",
    receivedAt: "2026-11-22T10:00:01Z",
    level: "error",
    exceptions: [
      { type: "CauseError", value: "root cause", stacktrace: { frames: [frame("causeFn", true)] } },
      {
        type: "TypeError",
        value: "raised",
        stacktrace: {
          frames: [lib("main", "express"), { ...frame("handler", true), preContext: ["a", "b"], contextLine: "boom()", postContext: ["c"] }, lib("lib", "pg")],
        },
      },
    ],
  };
  const show = () =>
    render(
      <ToastProvider>
        <EventSections event={event} />
      </ToastProvider>,
    );
  const fnNames = () => screen.queryAllByText(/^(main|handler|lib|causeFn)$/).map((e) => e.textContent);

  it("groups library frames, collapses causes and switches modes", async () => {
    show();
    expect(screen.getByRole("button", { name: "App", pressed: true })).toBeTruthy();
    // The raised exception is open with library frames grouped; the cause is collapsed but names its top frame.
    expect(screen.getAllByText("1 library frame")).toHaveLength(2);
    expect(screen.getByText("causeFn causeFn.js:10")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Caused by/ }).getAttribute("aria-expanded")).toBe("false");
    // The crash frame is open, its own line highlighted.
    expect(document.querySelector('[aria-current="true"]')!.textContent).toBe("10boom()");

    await userEvent.click(screen.getByRole("button", { name: "Full" }));
    expect(fnNames()).toEqual(["lib", "handler", "main"]);

    await userEvent.click(screen.getByRole("button", { name: "Raw" }));
    expect(screen.getByText(/at handler \(handler\.js:10\)/)).toBeTruthy();
  });

  it("keeps the viewer's frame order and truncates long stacks", async () => {
    localStorage.setItem("pulseward:errors.frameOrder", "oldest");
    const frames = Array.from({ length: 30 }, (_, i) => frame(`f${i}`, true));
    render(
      <ToastProvider>
        <EventSections event={{ ...event, exceptions: [{ type: "E", stacktrace: { frames } }] }} />
      </ToastProvider>,
    );
    expect(screen.getByText("The raised exception first, frames oldest call first.")).toBeTruthy();
    expect(screen.queryByText("f0")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Show 10 more frames" }));
    expect(screen.getByText("f0")).toBeTruthy();
  });
});
