// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { ToastProvider } from "@a31labs/rax/toast";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { EventSections } from "./event";
import { errors } from "./index";
import type { ArtifactBundle, ErrorEvent } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/projects/web/errors";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const bundle: ArtifactBundle = {
  id: "0190a000-0000-7000-8000-000000000001",
  bundleId: "b1",
  release: "shop@1.0.0",
  dist: "",
  size: 2.5 * 1024 * 1024,
  files: 4,
  sourceMaps: 2,
  debugIds: 2,
  createdAt: "2026-11-22T10:00:00Z",
  lastUsedAt: "2026-11-22T11:00:00Z",
};

describe("source maps page", () => {
  it("lists bundles and deletes one after confirming", async () => {
    const calls: { method: string; url: string }[] = [];
    let bundles = [bundle];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      calls.push({ method, url });
      if (method === "DELETE") {
        bundles = [];
        return new Response(null, { status: 204 });
      }
      return new Response(JSON.stringify({ bundles, quota: 1024 ** 3, used: 3 * 1024 ** 2 }), { status: 200 });
    });
    const tenant: TenantContext = {
      org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
      project: { id: "p1", slug: "web", name: "Web" },
      environment: null,
      can: () => true,
      refresh: () => {},
    };
    const router = createMemoryRouter([{ path: "/:org/errors", children: errors.routes }], { initialEntries: ["/acme/errors/sourcemaps"] });
    render(
      <ToastProvider>
        <TenantCtx.Provider value={tenant}>
          <RouterProvider router={router} />
        </TenantCtx.Provider>
      </ToastProvider>,
    );
    expect(await screen.findByText("shop@1.0.0")).toBeTruthy();
    expect(screen.getByText("2.5 MiB")).toBeTruthy();
    expect(screen.getByText("3.0 MiB of 1.0 GiB")).toBeTruthy();
    expect(screen.getByText(/SENTRY_URL=http:\/\/localhost(:\d+)?\s/)).toBeTruthy();

    await userEvent.click(screen.getByRole("button", { name: /Delete bundle uploaded/ }));
    await userEvent.click(await screen.findByRole("button", { name: "Delete bundle" }));
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url === `${API}/sourcemaps/${bundle.id}`)).toBe(true));
    expect(await screen.findByText("No source maps yet")).toBeTruthy();
  });

  it("deletes several selected bundles", async () => {
    const other = { ...bundle, id: "0190a000-0000-7000-8000-000000000002", bundleId: "b2", release: "shop@1.1.0" };
    const deleted: string[] = [];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (init?.method === "DELETE") {
        deleted.push(url);
        return new Response(null, { status: 204 });
      }
      const bundles = [bundle, other].filter((b) => !deleted.includes(`${API}/sourcemaps/${b.id}`));
      return new Response(JSON.stringify({ bundles, quota: 1024 ** 3, used: 0 }), { status: 200 });
    });
    const tenant: TenantContext = { org: { id: "o1", slug: "acme", name: "Acme", role: "admin" }, project: { id: "p1", slug: "web", name: "Web" }, environment: null, can: () => true, refresh: () => {} };
    const router = createMemoryRouter([{ path: "/:org/errors", children: errors.routes }], { initialEntries: ["/acme/errors/sourcemaps"] });
    render(
      <ToastProvider>
        <TenantCtx.Provider value={tenant}>
          <RouterProvider router={router} />
        </TenantCtx.Provider>
      </ToastProvider>,
    );
    await screen.findByText("shop@1.1.0");
    for (const cb of screen.getAllByRole("checkbox", { name: /^Select (?!all)/i })) await userEvent.click(cb);
    expect(screen.getByText(/bundles selected/)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    await userEvent.click(await screen.findByRole("button", { name: "Delete bundles" }));
    expect(await screen.findByText("No source maps yet")).toBeTruthy();
    expect(deleted.sort()).toEqual([bundle, other].map((b) => `${API}/sourcemaps/${b.id}`).sort());
  });
});

describe("symbolicated frames", () => {
  it("shows the minified location on request", async () => {
    const event: ErrorEvent = {
      eventId: "e1",
      timestamp: "2026-11-22T10:00:00Z",
      receivedAt: "2026-11-22T10:00:01Z",
      level: "error",
      exceptions: [
        {
          type: "TypeError",
          stacktrace: {
            frames: [{ function: "totalPrice", filename: "src/cart.ts", lineno: 2, colno: 21, inApp: true, rawFilename: "https://x.io/assets/index-abc.js", rawLineno: 1, rawColno: 486 }],
          },
        },
      ],
    };
    render(
      <ToastProvider>
        <EventSections event={event} />
      </ToastProvider>,
    );
    expect(screen.getAllByText("src/cart.ts:2:21").length).toBeGreaterThan(0);
    expect(screen.queryByText(/Minified:/)).toBeNull();
    await userEvent.click(screen.getByRole("switch", { name: "Minified locations" }));
    expect(screen.getByText("Minified: https://x.io/assets/index-abc.js:1:486")).toBeTruthy();
  });
});
