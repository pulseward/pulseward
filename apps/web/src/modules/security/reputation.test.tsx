// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { profileMarkdown } from "./ai";
import { security } from "./index";
import type { IpProfile, SecurityEvent } from "./types";

configure({ asyncUtilTimeout: 5000 });

const ORG = "/api/v1/orgs/acme/security";
const PROJECT = "/api/v1/orgs/acme/projects/web/security";

function mockApi(replies: Record<string, unknown>) {
  const calls: { url: string; method: string; body?: string }[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method ?? "GET", body: init?.body as string | undefined });
    const body = replies[`${init?.method ?? "GET"} ${url.split("?")[0]}`];
    if (body === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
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
  id: "0193f0d4-0000-7000-8000-000000000001",
  projectId: "p1",
  project: "web",
  timestamp: "2026-11-22T10:00:00Z",
  type: "auth.login.failed",
  outcome: "failed",
  severity: "info",
  actorId: "",
  emailHash: "",
  ip: "203.0.113.66",
  ipHash: "b".repeat(32),
  country: "DE",
  client: {},
  method: "POST",
  route: "/api/auth/login",
  status: 401,
  service: "",
  environment: "",
  attributes: {},
  reputation: ["tor"],
};

describe("IP reputation", () => {
  it("saves reputation, a category and allowed countries on Block after confirming", async () => {
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], allowCountries: [], storeIp: true, reputation: false, reputationBlock: [], version: 1, updatedAt: null },
      rules: {},
      catalog: [],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
      reputationSources: [
        { source: "tor", category: "tor", fetchedAt: "2026-11-22T10:00:00Z", checkedAt: "2026-11-22T10:00:00Z", entries: 1257, error: "" },
        { source: "spamhaus_drop_v4", category: "spamhaus", fetchedAt: "2026-11-22T10:00:00Z", checkedAt: "2026-11-22T10:00:00Z", entries: 1726, error: "", copyright: "(c) 2026 The Spamhaus Project SLU", listedAt: "2026-11-22T08:00:00Z" },
      ],
    };
    const calls = mockApi({ [`GET ${PROJECT}/policy`]: policy, [`PUT ${PROJECT}/policy`]: {}, [`GET ${ORG}/actions`]: { actions: [], nextCursor: null } });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(await screen.findByRole("switch", { name: "Tag events from listed IPs" }));
    expect(screen.getByText(/Tor Project exit list: 1257 ranges/)).toBeTruthy();
    expect(screen.getByText(/^Data: The Spamhaus Project, \(c\) 2026 The Spamhaus Project SLU, list of /)).toBeTruthy();
    await user.click(within(screen.getByRole("group", { name: "Tor exit node action" })).getByRole("button", { name: "Block" }));
    await user.type(screen.getByPlaceholderText("AT, DE, CH"), "AT");
    await user.click(within(screen.getByRole("group", { name: "Countries action" })).getByRole("button", { name: "Block" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    expect(await screen.findByText(/countries other than AT \(requests without a known country pass\); Tor exit node IPs/)).toBeTruthy();
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save and block" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")).toBeTruthy());
    const body = JSON.parse(calls.find((c) => c.method === "PUT")!.body!) as Record<string, unknown>;
    expect(body).toMatchObject({ reputation: true, reputationBlock: ["tor"], allowCountries: ["AT"], countriesAction: "block" });
  });

  it("shows reputation tags on events and filters by them", async () => {
    const calls = mockApi({ [`GET ${ORG}/events`]: { events: [event], nextCursor: null } });
    open("/acme/security/events?reputation=tor");
    // The row, not the filter: that one shows the name before the events are requested.
    const row = await screen.findByRole("button", { name: /auth\.login\.failed/ });
    expect(within(row).getByText("Tor exit node", { selector: "span" })).toBeTruthy();
    expect(calls.find((c) => c.url.startsWith(`${ORG}/events`))!.url).toContain("reputation=tor");
  });

  it("names the reputation in Copy for AI", () => {
    const p = { ip: "203.0.113.66", ipHash: "b".repeat(32), reputation: ["tor", "datacenter"], appBlockedUntil: null, accounts: [], findings: [], actions: [], stats: { firstSeen: null, lastSeen: null, events: 1, failedAuth: 1, logins: 0, denied: 0, blocked: 0, types: [], countries: [], projects: [], client: null } } as IpProfile;
    const text = profileMarkdown("IP", p.ip, p, [event]);
    expect(text).toContain("**IP reputation**: tor, datacenter");
    expect(text).toMatch(/\| tor \|/);
  });
});
