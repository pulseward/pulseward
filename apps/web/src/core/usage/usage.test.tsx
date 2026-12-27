// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, TenantCtx } from "@/kernel/context";
import { OrgLimitsTable } from "./admin";
import { UsageBanner } from "./banner";
import { fmtBytes, type OrgUsage } from "./lib";
import { UsagePage } from "./page";
import { UsageProjectPage } from "./project";
import { StoragePanel } from "./storage";

configure({ asyncUtilTimeout: 5000 });

type Call = { url: string; method: string; body?: unknown };

function mockApi(replies: Record<string, [number, unknown]>) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ url: input, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const [status, body] = replies[`${method} ${input.split("?")[0]}`] ?? [404, { error: { code: "not_found", message: "Not found" } }];
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

const me = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: true, twoFactorEnabled: true };

function renderWith(element: ReactNode, permissions: string[], path = "*", entry = "/acme") {
  const router = createMemoryRouter([{ path, element }], { initialEntries: [entry] });
  render(
    <ToastProvider>
      <SessionCtx value={{ user: me, needsSetup: false, refresh: async () => {} }}>
        <TenantCtx value={{ org: { id: "o1", slug: "acme", name: "Acme", role: "admin" }, project: null, environment: null, can: (p) => permissions.includes(p), refresh: () => {} }}>
          <RouterProvider router={router} />
        </TenantCtx>
      </SessionCtx>
    </ToastProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const none = { quota: null, retentionDays: null };
const usage: OrgUsage = {
  month: "2026-11-01",
  rows: [
    { month: "2026-11-01", module: "errors", unit: "events", projectId: "p1", value: 900 },
    { month: "2026-11-01", module: "observe", unit: "logs", projectId: "p1", value: 2_500_000_000 },
    { month: "2026-11-01", module: "uptime", unit: "checks", projectId: "p1", value: 40 },
    { month: "2026-10-01", module: "errors", unit: "events", projectId: "gone", value: 12 },
  ],
  gauges: [{ month: "", module: "uptime", unit: "monitors", projectId: "p1", value: 3 }],
  used: { errors: 900, observe: 2_500_000_000, security: 0, uptime: 3 },
  limits: { errors: { quota: 1000, retentionDays: 30 }, observe: none, security: none, uptime: { quota: 10, retentionDays: null } },
  projects: [{ id: "p1", slug: "web", name: "Web" }],
};

describe("usage", () => {
  it("shows this month against the limits, per project and per month", async () => {
    mockApi({ "GET /api/v1/orgs/acme/usage": [200, usage] });
    renderWith(<UsagePage />, ["usage.org.view"]);
    expect(await screen.findByText("900 of 1,000")).toBeTruthy();
    expect(screen.getByText("Data kept 30 days")).toBeTruthy();
    expect(screen.getByText(/2.50 GB this month, no limit/)).toBeTruthy();
    const byProject = screen.getByRole("table", { name: "Usage by project this month" });
    expect(within(byProject).getByRole("link", { name: "Web" }).getAttribute("href")).toBe("/acme/settings/usage/web");
    expect(within(byProject).getByText("40")).toBeTruthy();
    const byMonth = screen.getByRole("table", { name: "Usage by month" });
    expect(within(byMonth).getAllByRole("row")).toHaveLength(3); // header + two months
    // The chart: Observe's bytes first, one product at a time; the running month is included.
    expect(screen.getByRole("figure", { name: "Received per month: 2.50 GB received in six months" })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Errors" }));
    expect(screen.getByRole("figure", { name: "Received per month: 912 events received in six months" })).toBeTruthy();
  });

  it("warns on the overview from 80 % of a limit, only for usage viewers", async () => {
    const calls = mockApi({ "GET /api/v1/orgs/acme/usage": [200, usage] });
    renderWith(<UsageBanner />, ["usage.org.view"]);
    expect(await screen.findByText("Close to a usage limit")).toBeTruthy();
    expect(screen.getByText(/Errors 900 of 1,000/)).toBeTruthy();
    cleanup();
    calls.length = 0;
    renderWith(<UsageBanner />, []);
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toHaveLength(0);
  });

  it("lets the instance admin edit an org's limits, Observe in GB", async () => {
    const calls = mockApi({
      "GET /api/v1/usage/admin/orgs": [200, { month: "2026-11-01", truncated: false, orgs: [{ id: "o1", slug: "acme", name: "Acme", used: usage.used, limits: usage.limits }] }],
      "PUT /api/v1/usage/admin/orgs/o1/limits": [200, {}],
    });
    renderWith(<OrgLimitsTable />, []);
    await userEvent.click(await screen.findByRole("button", { name: "Edit limits" }));
    const dialog = await screen.findByRole("dialog");
    const gb = within(dialog).getByLabelText("Logs, traces and metrics per month (GB)");
    await userEvent.type(gb, "5");
    await userEvent.type(within(dialog).getByLabelText("Source map storage per project (MiB)"), "2048");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save limits" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const put = calls.find((c) => c.method === "PUT")!.body as { limits: Record<string, { quota: number | null; retentionDays: number | null }> };
    expect(put.limits.observe?.quota).toBe(5_000_000_000);
    expect(put.limits.errors).toEqual({ quota: 1000, retentionDays: 30 });
    expect(put.limits["errors.sourcemaps"]).toEqual({ quota: 2048 * 1024 ** 2, retentionDays: null });
  });

  it("shows the instance admin what the database occupies by product, table and day", async () => {
    mockApi({
      "GET /api/v1/usage/admin/storage": [
        200,
        {
          database: 10_000_000_000,
          modules: [{ id: "observe", label: "Observe", bytes: 7_000_000_000 }, { id: "errors", label: "Errors", bytes: 2_000_000_000 }],
          tables: [{ name: "observe.spans", bytes: 6_000_000_000 }],
          days: [{ day: "2026-11-01", module: "observe", bytes: 3_000_000_000 }, { day: "2026-11-02", module: "observe", bytes: 4_000_000_000 }],
          history: [{ day: "2026-11-01", module: "errors", bytes: 1 }, { day: "2026-11-02", module: "errors", bytes: 2 }, { day: "2026-11-02", module: "pg_catalog", bytes: 3 }],
        },
      ],
    });
    renderWith(<StoragePanel />, []);
    expect(await screen.findByText("Database: 10.0 GB")).toBeTruthy();
    const products = within(screen.getByRole("list", { name: "Database size by product" })).getAllByRole("listitem");
    expect(products.map((p) => p.textContent)).toEqual([expect.stringMatching(/Observe.*7.00 GB/), expect.stringMatching(/Errors.*2.00 GB/), expect.stringMatching(/PostgreSQL itself.*1.00 GB/)]);
    expect(screen.getByText("observe.spans")).toBeTruthy();
    expect(screen.getByRole("figure", { name: "Stored per day: 7.00 GB from 2 days" })).toBeTruthy();
    expect(screen.getByRole("figure", { name: "Database size over time: 2 days recorded" })).toBeTruthy();
  });

  it("formats bytes in decimal units", () => {
    expect(fmtBytes(999)).toBe("999 B");
    expect(fmtBytes(1_234_000)).toBe("1.23 MB");
    expect(fmtBytes(25_000_000_000)).toBe("25.0 GB");
  });
});

describe("usage of a project", () => {
  const data = {
    project: { id: "p1", slug: "web", name: "Web" },
    modules: [
      {
        id: "errors",
        label: "Errors",
        kinds: [
          { kind: "events", label: "Events", rows: 1200, bytes: 2_400_000 },
          { kind: "sourcemaps", label: "Source map bundles", note: "With their files.", rows: 3, bytes: 9_000_000 },
          { kind: "feedback", label: "User feedback", rows: 0, bytes: 0 },
        ],
      },
    ],
  };
  const base = "/api/v1/orgs/acme/usage/projects/web";

  it("lists stored data and deletes a kind before a date once the slug is typed", async () => {
    const calls = mockApi({ [`GET ${base}`]: [200, data], [`DELETE ${base}/errors/sourcemaps`]: [200, { deleted: 2 }] });
    renderWith(<UsageProjectPage />, ["usage.org.view", "usage.data.delete"], "/:org/settings/usage/:project", "/acme/settings/usage/web");
    expect(await screen.findByText("1,200")).toBeTruthy();
    expect(screen.getByText("≈ 2.40 MB")).toBeTruthy();
    expect(screen.getByText("0 B")).toBeTruthy();
    expect(screen.getByText("≈ 11.4 MB in total")).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "Delete…" })).toHaveLength(2); // none for empty kinds
    const row = screen.getByText("Source map bundles").closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: "Delete…" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/With their files\./)).toBeTruthy();
    const del = within(dialog).getByRole("button", { name: "Delete" });
    expect(del.hasAttribute("disabled")).toBe(true);
    await userEvent.type(within(dialog).getByLabelText("Older than"), "2026-11-01");
    await userEvent.type(within(dialog).getByLabelText("Type web to confirm"), "web");
    await userEvent.click(del);
    expect(await screen.findByText("Deleted 2 source map bundles")).toBeTruthy();
    expect(calls.find((c) => c.method === "DELETE")?.url).toBe(`${base}/errors/sourcemaps?before=2026-11-01`);
  });

  it("offers no delete without the permission", async () => {
    mockApi({ [`GET ${base}`]: [200, data] });
    renderWith(<UsageProjectPage />, ["usage.org.view"], "/:org/settings/usage/:project", "/acme/settings/usage/web");
    expect(await screen.findByText("1,200")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Delete…" })).toBeNull();
  });
});
