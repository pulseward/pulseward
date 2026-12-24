// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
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
      <ToastProvider>
        <MemoryRouter>
          <NotificationsPage />
        </MemoryRouter>
      </ToastProvider>,
    );
    expect(await screen.findByText("No notifications yet")).toBeTruthy();
    await userEvent.click(await screen.findByRole("switch", { name: "Assignments" }));
    await waitFor(() => expect(put).toBe(JSON.stringify({ categories: { assigned: false } })));
  });

  it("turns push on for this device and hides the details", async () => {
    const calls: [string, string | undefined, unknown][] = [];
    let on = false;
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (init?.method && init.method !== "GET") calls.push([init.method, url, init.body && JSON.parse(String(init.body))]);
      if (url === "/api/v1/notifications/push") {
        if (init?.method === "POST") {
          on = true;
          return new Response(JSON.stringify({ id: "d1" }), { status: 201 });
        }
        const device = { id: "d1", label: "Chrome on Android", hideDetails: false, createdAt: "2026-12-24T10:00:00Z", lastSentAt: null, current: true };
        return new Response(JSON.stringify({ publicKey: "BKey", devices: on ? [device] : [] }));
      }
      if (init?.method === "PUT") return new Response(null, { status: 204 });
      if (url.endsWith("/test")) {
        navigator.serviceWorker.dispatchEvent(new MessageEvent("message", { data: "push-shown" })); // from public/sw.js
        return new Response(JSON.stringify({ ok: true }));
      }
      return new Response(JSON.stringify({ categories: [], items: [], nextCursor: null, unread: 0 }));
    });
    const sub = { endpoint: "https://push.example.com/x", keys: { p256dh: "p", auth: "a" } };
    const subscribe = vi.fn(async () => ({ toJSON: () => sub }));
    vi.stubGlobal("PushManager", class {});
    vi.stubGlobal("Notification", { requestPermission: async () => "granted" });
    Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: Object.assign(new EventTarget(), { getRegistration: async () => ({ pushManager: { subscribe } }) }) });
    render(
      <ToastProvider>
        <MemoryRouter>
          <NotificationsPage />
        </MemoryRouter>
      </ToastProvider>,
    );
    await userEvent.click(await screen.findByRole("button", { name: "Turn on for this device" }));
    await userEvent.click(await screen.findByRole("switch", { name: "Hide details on the lock screen" }));
    expect(subscribe).toHaveBeenCalledWith({ userVisibleOnly: true, applicationServerKey: "BKey" });
    await waitFor(() =>
      expect(calls).toEqual([
        ["POST", "/api/v1/notifications/push", sub],
        ["PUT", "/api/v1/notifications/push/d1", { hideDetails: true }],
      ]),
    );
    expect(screen.queryByRole("button", { name: "Turn on for this device" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Send test" }));
    expect(await screen.findByText("The test arrived on this device")).toBeTruthy();
    Reflect.deleteProperty(navigator, "serviceWorker");
  });
});
