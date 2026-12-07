// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { eventsMarkdown } from "./ai";
import { security } from "./index";
import type { SecurityEvent } from "./types";

configure({ asyncUtilTimeout: 5000 });

const ORG = "/api/v1/orgs/acme/security";
const PROJECT = "/api/v1/orgs/acme/projects/web/security";

function mockApi(replies: Record<string, { status?: number; body: unknown }>) {
  const calls: { url: string; method: string; body?: string }[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method ?? "GET", body: init?.body as string | undefined });
    const r = replies[`${init?.method ?? "GET"} ${url.split("?")[0]}`];
    if (!r) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(r.body), { status: r.status ?? 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function open(path: string) {
  const tenant = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: { id: "p1", slug: "web", name: "Web" },
    environment: null,
    can: () => true,
    refresh: () => {},
  } as TenantContext;
  const router = createMemoryRouter([{ path: "/:org/security", children: security.routes }], { initialEntries: [path] });
  render(
    <ToastProvider>
      <TenantCtx.Provider value={tenant}>
        <RouterProvider router={router} />
      </TenantCtx.Provider>
    </ToastProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const event: SecurityEvent = {
  id: "0193f0d4-0000-7000-8000-000000000002",
  projectId: "p1",
  project: "web",
  timestamp: "2026-11-22T10:00:00Z",
  type: "access.not_found",
  outcome: "denied",
  severity: "info",
  actorId: "",
  emailHash: "",
  ip: "203.0.113.7",
  ipHash: "c".repeat(32),
  country: "US",
  client: { agent: "GPTBot", agentCategory: "training" },
  method: "GET",
  route: "/blog",
  status: 404,
  service: "",
  environment: "",
  attributes: {},
};

const policy = {
  settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], allowCountries: [], storeIp: true, version: 1, updatedAt: null },
  rules: {},
  catalog: [],
  document: {},
  orgAutoBlock: false,
  instanceStoreIp: true,
};

describe("AI agents", () => {
  it("shows the agent badge, links its category in the details and filters by it", async () => {
    const calls = mockApi({ [`GET ${ORG}/events`]: { body: { events: [event], nextCursor: null } } });
    open("/acme/security/events?agent=training");
    const row = await screen.findByRole("button", { name: /access\.not_found/ });
    expect(row.textContent).toContain("GPTBot");
    expect(calls.find((c) => c.url.startsWith(`${ORG}/events`))!.url).toContain("agent=training");
    await userEvent.setup().click(row);
    const link = await screen.findByRole("link", { name: "AI training crawlers" });
    expect(link.getAttribute("href")).toContain("agent=training");
  });

  it("saves a category on Block after confirming, and shows a 422 at the field only", async () => {
    const calls = mockApi({
      [`GET ${PROJECT}/policy`]: { body: policy },
      [`GET ${ORG}/actions`]: { body: { actions: [], nextCursor: null } },
      [`PUT ${PROJECT}/policy`]: { status: 422, body: { error: { code: "invalid", message: "Invalid", fields: { blockAgents: "unknown category" } } } },
    });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(within(await screen.findByRole("group", { name: "AI training crawlers action" })).getByRole("button", { name: "Block" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    expect(await screen.findByText(/Guarded requests from AI training crawlers are refused\./)).toBeTruthy();
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save and block" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")).toBeTruthy());
    expect(JSON.parse(calls.find((c) => c.method === "PUT")!.body!)).toMatchObject({ blockAgents: ["training"] });
    expect(await screen.findByText("unknown category")).toBeTruthy();
    expect(screen.queryByText("Could not save")).toBeNull();
  });

  it("saves a category on Monitor without a block confirmation (it only reports)", async () => {
    const calls = mockApi({
      [`GET ${PROJECT}/policy`]: { body: policy },
      [`GET ${ORG}/actions`]: { body: { actions: [], nextCursor: null } },
      [`PUT ${PROJECT}/policy`]: { body: {} },
    });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(within(await screen.findByRole("group", { name: "AI training crawlers action" })).getByRole("button", { name: "Monitor" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")).toBeTruthy());
    expect(JSON.parse(calls.find((c) => c.method === "PUT")!.body!)).toMatchObject({ blockAgents: [], monitorAgents: ["training"] });
    expect(screen.queryByText("Start blocking?")).toBeNull();
  });

  it("names the agent in Copy for AI", () => {
    const text = eventsMarkdown([event], { scope: "web", from: "a", to: "b", filters: {} });
    expect(text).toContain("GPTBot (training)");
  });
});
