// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "./context";
import type { ModuleDef } from "./module";
import { CONNECT_POLL_MS, ConnectStatus, SetupOverlay, SetupSteps } from "./setup-guide";

afterEach(cleanup);

describe("SetupSteps", () => {
  it("marks done steps and makes the first open one current", () => {
    const { container } = render(<SetupSteps steps={[{ label: "A", done: true }, { label: "B" }, { label: "C", done: true }]} />);
    const items = [...container.querySelectorAll("li")];
    expect(items.map((li) => li.getAttribute("aria-current"))).toEqual([null, "step", null]);
    expect(items[0]!.querySelector("svg")).toBeTruthy(); // the check instead of the number
    expect(items[2]!.querySelector("svg")).toBeTruthy();
  });
});

describe("SetupOverlay", () => {
  it("greys out the empty view and offers setup while active", () => {
    render(
      <ToastProvider>
        <SetupOverlay active href="/acme/errors/connect" prompt={async () => "p"} title="No errors yet">
          <button>Behind</button>
        </SetupOverlay>
      </ToastProvider>,
    );
    expect(screen.queryByRole("button", { name: "Behind" })).toBeNull(); // aria-hidden and inert
    expect(screen.getByRole("link", { name: /Start setup/ }).getAttribute("href")).toBe("/acme/errors/connect");
    expect(screen.getByRole("button", { name: /Set up with AI/ })).toBeTruthy();
  });

  it("shows only the view once set up", () => {
    render(
      <SetupOverlay active={false} href="/x">
        <button>Behind</button>
      </SetupOverlay>,
    );
    expect(screen.getByRole("button", { name: "Behind" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Start setup/ })).toBeNull();
  });
});

describe("ConnectStatus", () => {
  it("checks again until data arrives, then stops", async () => {
    vi.useFakeTimers();
    try {
      const answers = [false, false, true];
      const summary = vi.fn(async () => ({ items: [], setUp: answers.shift() ?? true }));
      const m = { id: "errors", label: "Errors", summary } as unknown as ModuleDef;
      render(
        <TenantCtx.Provider value={{ org: { slug: "acme" }, project: null } as unknown as TenantContext}>
          <ConnectStatus module={m}>
            <p>Instructions</p>
          </ConnectStatus>
        </TenantCtx.Provider>,
      );
      await act(async () => {});
      expect(screen.getByText("Instructions")).toBeTruthy();
      expect(screen.queryByText(/Errors is set up/)).toBeNull();
      await act(async () => vi.advanceTimersByTimeAsync(CONNECT_POLL_MS * 2));
      expect(screen.getByText(/Errors is set up/)).toBeTruthy();
      await act(async () => vi.advanceTimersByTimeAsync(CONNECT_POLL_MS * 3));
      expect(summary).toHaveBeenCalledTimes(3);
    } finally {
      vi.useRealTimers();
    }
  });
});
