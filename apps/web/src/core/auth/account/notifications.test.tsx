// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { NotificationsPage } from "./notifications";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("account notifications", () => {
  it("switches a category off", async () => {
    let put: string | undefined;
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (url.endsWith("/preferences")) {
        if (init?.method === "PUT") put = init.body as string;
        return new Response(JSON.stringify({ categories: [{ key: "assigned", label: "Assignments", description: "d", enabled: true }] }));
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null, unread: 0 }));
    });
    render(
      <MemoryRouter>
        <NotificationsPage />
      </MemoryRouter>,
    );
    expect(await screen.findByText("No notifications yet")).toBeTruthy();
    await userEvent.click(await screen.findByRole("switch", { name: "Assignments" }));
    await waitFor(() => expect(put).toBe(JSON.stringify({ categories: { assigned: false } })));
  });
});
