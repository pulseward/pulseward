// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { NotificationBell, type NotificationItem } from "./notifications";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const item: NotificationItem = {
  id: "n1", source: "errors", event: "issue.assigned", severity: "info", title: "WEB-1 was assigned to you", body: "TypeError: boom",
  path: "/acme/errors/issues/WEB-1", count: 1, updatedAt: "2026-11-28T10:00:00Z", read: false,
  org: { slug: "acme", name: "Acme" }, project: { slug: "web", name: "Web" }, actor: { id: "u1", name: "Anna" },
};

function Where() {
  return <span data-testid="at">{useLocation().pathname}</span>;
}

describe("notification bell", () => {
  it("shows the unread count, lists the latest and opens one, marking it read", async () => {
    const calls: { url: string; method: string; body?: string }[] = [];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      calls.push({ url, method: init?.method ?? "GET", body: init?.body as string | undefined });
      if (url.endsWith("/unread")) return new Response(JSON.stringify({ count: 2 }));
      if (url.includes("/read")) return new Response(JSON.stringify({ updated: 1 }));
      return new Response(JSON.stringify({ items: [item], nextCursor: null, unread: 2 }));
    });
    render(
      <MemoryRouter>
        <NotificationBell />
        <Routes>
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    );
    const bell = await screen.findByRole("button", { name: "Notifications, 2 unread" });
    await userEvent.click(bell);
    expect(await screen.findByText(/by Anna · Web · Acme/)).toBeTruthy();
    await userEvent.click(await screen.findByRole("button", { name: /WEB-1 was assigned to you/ }));
    await waitFor(() => expect(screen.getByTestId("at").textContent).toBe("/acme/errors/issues/WEB-1"));
    expect(calls.find((c) => c.url === "/api/v1/notifications/read")?.body).toBe(JSON.stringify({ ids: ["n1"] }));
  });
});
