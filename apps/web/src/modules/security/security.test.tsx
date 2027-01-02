// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { findingMarkdown } from "./ai";
import { integrationPrompt } from "./connect";
import { IpSection, UserSection } from "./entities";
import { security } from "./index";
import { ipTarget } from "./lib";
import type { Finding, SecurityEvent } from "./types";

configure({ asyncUtilTimeout: 5000 });

const ORG = "/api/v1/orgs/acme/security";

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

function open(path: string, opts: { project?: boolean; can?: boolean; canIn?: (project: string, permission: string) => boolean } = {}) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: opts.project === false ? null : { id: "p1", slug: "web", name: "Web" },
    environment: null,
    can: () => opts.can ?? true,
    canIn: opts.canIn,
    canOrg: opts.canIn && (() => false), // grants per project only
    refresh: () => {},
  } as TenantContext;
  const router = createMemoryRouter([{ path: "/:org/security", children: security.routes }, { path: "/:org/ip/:ip", element: <IpSection value="203.0.113.9" /> }, { path: "/:org/user/:user", element: <UserSection value="ann@example.com" /> }], { initialEntries: [path] });
  render(
    <ToastProvider>
      <TenantCtx.Provider value={tenant}>
        <RouterProvider router={router} />
      </TenantCtx.Provider>
    </ToastProvider>,
  );
  return router;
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
  emailHash: "a".repeat(64),
  ip: "",
  ipHash: "b".repeat(32),
  country: "AT",
  client: { country: "Austria", browser: "Firefox" },
  method: "POST",
  route: "/api/auth/login",
  status: 401,
  service: "portal",
  environment: "production",
  attributes: { reason: "bad_password" },
};

const finding: Finding = {
  id: "0193f0d4-0000-7000-8000-0000000000f1",
  shortId: "WEB-SEC-1",
  project: "web",
  projects: ["web", "hub"],
  rule: "brute_force_ip",
  severity: "high",
  title: "Brute force from an IP",
  subjectKind: "ip",
  subject: "b".repeat(32),
  ip: "203.0.113.9",
  country: "AT",
  details: { measured: 20, limit: 20, windowSeconds: 600, unit: "failed sign-ins" },
  status: "open",
  response: "blocked",
  assignee: null,
  eventCount: 20,
  firstSeen: "2026-11-22T10:00:00Z",
  lastSeen: "2026-11-22T10:05:00Z",
  statusChangedAt: "2026-11-22T10:00:00Z",
  createdAt: "2026-11-22T10:00:00Z",
};

describe("security UI", () => {
  it("lists findings org-wide without a project filter and links them", async () => {
    const calls = mockApi({ [`GET ${ORG}/findings`]: { findings: [finding], nextCursor: null } });
    open("/acme/security/findings", { project: false });
    expect(await screen.findByText("Brute force from an IP")).toBeTruthy();
    expect(calls[0]!.url).toBe(`${ORG}/findings?status=open`);
    // Twice in jsdom: the Subject column and the title cell's phone line (md:hidden).
    expect(screen.getAllByRole("link", { name: "203.0.113.9" })[0]!.getAttribute("href")).toBe("/acme/ip/203.0.113.9");
  });

  it("blocks the subjects of selected findings, then resolves them", async () => {
    const sameIp = { ...finding, id: "f2", title: "Scanner" };
    const account = { ...finding, id: "f3", title: "Takeover", subjectKind: "account", subject: "u1", ip: "", projects: ["web"] };
    const unknownIp = { ...finding, id: "f4", title: "No IP", ip: "" };
    const replies: Record<string, unknown> = {
      [`GET ${ORG}/findings`]: { findings: [finding, sameIp, account, unknownIp], nextCursor: null },
      [`PATCH ${ORG}/findings`]: { updated: 3, skipped: 0 },
      "POST /api/v1/orgs/acme/projects/web/security/actions": { action: {} },
    };
    const calls = mockApi(replies);
    open("/acme/security/findings", { project: false });
    await screen.findByText("Scanner");
    await userEvent.click(screen.getByRole("checkbox", { name: /select all/i }));
    await userEvent.click(screen.getByRole("button", { name: "Block" }));
    expect(await screen.findByText(/1 selected finding cannot be blocked/)).toBeTruthy();
    // The block in hub fails: nothing is resolved, and trying again does not repeat the one in web.
    await userEvent.click(screen.getByRole("button", { name: "Block and resolve" }));
    expect(await screen.findByText(/1 of 3 blocks were created/)).toBeTruthy();
    expect(calls.some((c) => c.method === "PATCH")).toBe(false);
    replies["POST /api/v1/orgs/acme/projects/hub/security/actions"] = { action: {} };
    await userEvent.click(screen.getByRole("button", { name: "Block and resolve" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    const posts = calls.filter((c) => c.method === "POST").map((c) => [c.url.split("/")[6], JSON.parse(c.body!).value]);
    expect(posts).toEqual([["web", "203.0.113.9"], ["hub", "203.0.113.9"], ["hub", "203.0.113.9"], ["web", "u1"]]);
    expect(JSON.parse(calls.find((c) => c.method === "PATCH")!.body!)).toEqual({ ids: [finding.id, "f2", "f3"], status: "resolved" });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Block" })).toBeNull()); // selection cleared
  });

  it("triages and deletes selected findings in bulk", async () => {
    const other = { ...finding, id: "f2", title: "Scanner" };
    const calls = mockApi({
      [`GET ${ORG}/findings`]: { findings: [finding, other], nextCursor: null },
      [`PATCH ${ORG}/findings`]: { updated: 2, skipped: 0 },
      [`DELETE ${ORG}/findings`]: { deleted: 1 },
    });
    open("/acme/security/findings", { project: false });
    await screen.findByText("Scanner");
    await userEvent.click(screen.getByRole("checkbox", { name: /select all/i }));
    await userEvent.click(screen.getByRole("button", { name: "Resolve" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "PATCH")!.body!)).toEqual({ ids: [finding.id, "f2"], status: "resolved" });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull()); // selection cleared
    await userEvent.click((await screen.findAllByRole("checkbox"))[2]!);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    await userEvent.click(await screen.findByRole("button", { name: "Delete findings" }));
    await waitFor(() => expect(calls.find((c) => c.method === "DELETE")?.url).toBe(`${ORG}/findings?ids=f2`));
  });

  it("asks before turning off IP storage, which deletes stored IPs", async () => {
    const PROJECT = "/api/v1/orgs/acme/projects/web/security";
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], storeIp: true, version: 1, updatedAt: null },
      rules: {},
      catalog: [],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
    };
    const calls = mockApi({ [`GET ${PROJECT}/policy`]: policy, [`PUT ${PROJECT}/policy`]: {}, [`GET ${ORG}/actions`]: { actions: [], nextCursor: null } });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(await screen.findByRole("checkbox", { name: "Store IP addresses in plain text" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    expect(await screen.findByText("Stop storing IP addresses?")).toBeTruthy();
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Remove IPs and save" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toContain('"storeIp":false'));
  });

  it("marks unsaved policy changes, discards them, and asks before leaving with them", async () => {
    const PROJECT = "/api/v1/orgs/acme/projects/web/security";
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], storeIp: false, version: 1, updatedAt: null },
      rules: {},
      catalog: [],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
    };
    const calls = mockApi({ [`GET ${PROJECT}/policy`]: policy, [`PUT ${PROJECT}/policy`]: {}, [`GET ${ORG}/actions`]: { actions: [], nextCursor: null }, [`GET ${ORG}/findings`]: { findings: [], nextCursor: null } });
    const router = open("/acme/security/policies");
    const user = userEvent.setup();
    const ip = await screen.findByRole("checkbox", { name: "Store IP addresses in plain text" });
    expect(screen.queryByText("Unsaved changes")).toBeNull();
    await user.click(ip);
    expect(screen.getByText("Unsaved changes")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByText("Unsaved changes")).toBeNull());
    expect((screen.getByRole("checkbox", { name: "Store IP addresses in plain text" }) as HTMLInputElement).getAttribute("aria-checked")).toBe("false");
    await user.click(screen.getByRole("checkbox", { name: "Store IP addresses in plain text" }));
    void router.navigate("/acme/security/findings");
    expect(await screen.findByText("Save the policy changes?")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Save and leave" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toContain('"storeIp":true'));
    await waitFor(() => expect(router.state.location.pathname).toBe("/acme/security/findings"));
  });

  it("searches findings as text and sorts the filter options", async () => {
    const calls = mockApi({
      [`GET ${ORG}/findings`]: { findings: [{ ...finding, status: "auto_handled" }], nextCursor: null },
      [`GET ${ORG}/detection-rules`]: { rules: [{ name: "scanner", title: "Vulnerability scanner" }, { name: "enumeration", title: "Account enumeration" }] },
    });
    open("/acme/security/findings?status=all&ip=203.0.113.9", { project: false });
    expect(await screen.findByText("Auto-handled")).toBeTruthy();
    expect(screen.getByText("IP 203.0.113.9")).toBeTruthy(); // a linked IP filter stays visible and removable
    await userEvent.type(screen.getByRole("searchbox"), "brute");
    await waitFor(() => expect(calls.some((c) => c.url === `${ORG}/findings?status=all&q=brute&ip=203.0.113.9`)).toBe(true));
    await userEvent.click(screen.getByRole("combobox", { name: "Rule" }));
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["All rules", "Account enumeration", "Vulnerability scanner"]);
  });

  it("sends the project filter when one is selected", async () => {
    const calls = mockApi({ [`GET ${ORG}/findings`]: { findings: [], nextCursor: null } });
    open("/acme/security/findings?status=resolved");
    await screen.findByText("No findings");
    expect(calls.find((c) => c.url.startsWith(`${ORG}/findings`))!.url).toBe(`${ORG}/findings?project=web&status=resolved`);
  });

  it("asks before putting an SDK rule on Block and names it", async () => {
    const PROJECT = "/api/v1/orgs/acme/projects/web/security";
    const rule = { action: "monitor", enabled: true, limit: 20, windowSeconds: 600, blockSeconds: 3600 };
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], storeIp: true, version: 1, updatedAt: null },
      rules: { brute_force_ip: rule },
      catalog: [{ name: "brute_force_ip", title: "Brute force from an IP", description: "", where: "both", default: rule }],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
    };
    const calls = mockApi({ [`GET ${PROJECT}/policy`]: policy, [`PUT ${PROJECT}/policy`]: {}, [`GET ${ORG}/actions`]: { actions: [], nextCursor: null } });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(within(await screen.findByRole("group", { name: "brute_force_ip action" })).getByRole("button", { name: "Block" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    expect(await screen.findByText(/The SDKs refuse requests in real time on Brute force from an IP \(1 h\)/)).toBeTruthy();
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save and block" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toContain('"brute_force_ip":{"action":"block","enabled":true'));
  });

  it("the rule table shows what each rule needs, whether it arrived, and how fast it reacts", async () => {
    const PROJECT = "/api/v1/orgs/acme/projects/web/security";
    const rule = { action: "monitor", enabled: true, limit: 1, windowSeconds: 600, blockSeconds: 0 };
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], storeIp: true, version: 1, updatedAt: null },
      rules: { enumeration: rule, new_country: rule, cross_site_probing: rule },
      catalog: [
        { name: "enumeration", title: "Account enumeration", description: "", where: "both", severity: "high", default: rule, needs: ["unknown_user"] },
        { name: "cross_site_probing", title: "Cross-site probing", description: "", where: "platform", severity: "medium", default: rule, reportOnly: true },
        { name: "new_country", title: "Sign-in from a new country", description: "", where: "platform", severity: "low", default: rule, needs: ["login_succeeded"] },
      ],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
    };
    const check = (key: string, label: string, lastSeen: string | null) => ({ key, label, hint: "", optional: false, type: "", lastSeen, count: lastSeen ? 1 : 0 });
    mockApi({
      [`GET ${PROJECT}/policy`]: policy,
      [`GET ${ORG}/actions`]: { actions: [], nextCursor: null },
      [`GET ${ORG}/coverage`]: { since: "", projects: [{ project: "web", sdk: null, checks: [check("unknown_user", "Unknown accounts", "2026-12-01T00:00:00Z"), check("login_succeeded", "Successful sign-in", null)] }] },
    });
    open("/acme/security/policies");
    const row = (name: string) => screen.getByRole("group", { name: `${name} action` }).closest("tr")!;
    await waitFor(() => expect(within(row("new_country")).getByText("Successful sign-in").closest(".rax-badge")!.getAttribute("title")).toContain("Not reported in 7 days."));
    expect(within(row("new_country")).getByText("After analysis")).toBeTruthy();
    expect(within(row("enumeration")).getByText("Unknown accounts").closest(".rax-badge")!.getAttribute("title")).toContain("Reported in the last 7 days.");
    expect(within(row("enumeration")).getByText("Instantly")).toBeTruthy();
    // A report-only rule offers no Block: a third-party page can cause its events.
    expect(within(screen.getByRole("group", { name: "cross_site_probing action" })).queryByRole("button", { name: "Block" })).toBeNull();
    expect(within(screen.getByRole("group", { name: "enumeration action" })).getByRole("button", { name: "Block" })).toBeTruthy();
  });

  it("the block confirmation names what Monitor would have blocked; a platform rule on Block is saved", async () => {
    const PROJECT = "/api/v1/orgs/acme/projects/web/security";
    const rule = { action: "monitor", enabled: true, limit: 3, windowSeconds: 600, blockSeconds: 0 };
    const policy = {
      settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], storeIp: true, version: 1, updatedAt: null },
      rules: { api_hammering: rule },
      catalog: [{ name: "api_hammering", title: "API hammering", description: "", where: "platform", severity: "medium", default: rule }],
      document: {},
      orgAutoBlock: false,
      instanceStoreIp: true,
    };
    const calls = mockApi({
      [`GET ${PROJECT}/policy`]: policy,
      [`PUT ${PROJECT}/policy`]: {},
      [`GET ${ORG}/actions`]: { actions: [], nextCursor: null },
      [`GET ${ORG}/overview`]: { wouldBlock: { requests: 42, findings: 3, subjects: 5 } },
    });
    open("/acme/security/policies");
    const user = userEvent.setup();
    await user.click(within(await screen.findByRole("group", { name: "api_hammering action" })).getByRole("button", { name: "Block" }));
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    expect(await screen.findByText(/settings on Monitor would have blocked 42 requests and 3 findings, 5 IPs and accounts/)).toBeTruthy();
    expect(screen.getByText(/New findings of API hammering block their IP or account automatically/)).toBeTruthy();
    expect(calls.find((c) => c.url.startsWith(`${ORG}/overview`))!.url).toMatch(/project=web&from=/);
    await user.click(screen.getByRole("button", { name: "Save and block" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toContain('"api_hammering":{"action":"block","enabled":true,"limit":3,"windowSeconds":600,"blockSeconds":0}'));
  });

  it("overview links what the settings on Monitor would have blocked", async () => {
    const overview = {
      setUp: true,
      interval: 3600,
      totals: { events: 1, failedAuth: 0, logins: 0, blocked: 0, denied: 0, ips: 1, accounts: 0, openFindings: 0, activeBlocks: 0 },
      volume: [],
      topIps: [],
      topAccounts: [],
      countries: [],
      openBySeverity: {},
      recentFindings: [],
      enforce: [],
      projects: 1,
      wouldBlock: { requests: 12, findings: 2, subjects: 3 },
      sdk: [{ project: "web", versions: [{ version: "0.3.1", lastSeen: "2026-11-22T10:00:00Z" }], running: "0.3.1", latest: "0.4.0", outdated: true, missing: ["allowed countries"] }],
    };
    mockApi({ [`GET ${ORG}/overview`]: overview });
    open("/acme/security");
    expect(await screen.findByText(/SDK 0.3.1 in use, 0.4.0 available: update to get allowed countries/)).toBeTruthy();
    const requests = await screen.findByRole("link", { name: "12 requests" });
    expect(requests.getAttribute("href")).toContain("type=access.would_block");
    expect(screen.getByRole("link", { name: "2 findings" }).getAttribute("href")).toContain("wouldBlock=true");
    expect(screen.getByText(/3 IPs and accounts in the range/)).toBeTruthy();
  });

  it("events: the search box filters by IP or account", async () => {
    const calls = mockApi({ [`GET ${ORG}/events`]: { events: [], nextCursor: null } });
    open("/acme/security/events", { project: false });
    const user = userEvent.setup();
    await user.type(await screen.findByRole("searchbox"), "203.0.113.9");
    await waitFor(() => expect(calls.some((c) => c.url.includes("ip=203.0.113.9"))).toBe(true));
  });

  it("actions: the search runs on the server", async () => {
    const calls = mockApi({ [`GET ${ORG}/actions`]: { actions: [], nextCursor: null } });
    open("/acme/security/actions", { project: false });
    const user = userEvent.setup();
    await user.type(await screen.findByRole("searchbox"), "someone@example.com");
    await waitFor(() => expect(calls.some((c) => c.url.includes("q=someone%40example.com"))).toBe(true));
  });

  it("finding detail: evidence, triage and a block action on the finding's project", async () => {
    const calls = mockApi({
      [`GET ${ORG}/findings/${finding.id}`]: { finding, evidence: [event], actions: [] },
      [`PATCH ${ORG}/findings/${finding.id}`]: { finding: { ...finding, status: "resolved" } },
      ["POST /api/v1/orgs/acme/projects/web/security/actions"]: { action: { id: "a1", project: "web", type: "block", kind: "ip", value: "203.0.113.9", active: true } },
    });
    open(`/acme/security/findings/${finding.id}?project=hub`);
    expect(await screen.findByText("Evidence (1 event)")).toBeTruthy();
    // Evidence outlives retention: no per-event Analyze with AI there (the finding has its own).
    await userEvent.click(screen.getByRole("button", { name: /auth\.login\.failed/ }));
    expect(screen.getByText("Event ID")).toBeTruthy();
    expect(screen.getAllByRole("button", { name: /Analyze with AI/ })).toHaveLength(1);
    // The finding is addressed by ID: no project filter on its API path.
    expect(calls[0]!.url).toBe(`${ORG}/findings/${finding.id}`);
    await userEvent.click(screen.getByRole("button", { name: "Resolve" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.body === JSON.stringify({ status: "resolved" }))).toBe(true));
    await userEvent.click(screen.getByRole("button", { name: "Block IP" }));
    await userEvent.click(await screen.findByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/projects/web/security/actions"))).toBe(true));
    const body = JSON.parse(calls.find((c) => c.method === "POST")!.body!);
    expect(body).toMatchObject({ type: "block", kind: "ip", value: "203.0.113.9", findingId: finding.id, minutes: 60 });
  });

  it("blocks an IPv6 address by its /64, an IPv4 one alone", async () => {
    for (const ip of ["2001:db8::1", "2001:0DB8:0:0:1:2:3:4", "2001:db8::5:6:7:8"]) expect(ipTarget(ip)).toEqual({ kind: "cidr", value: "2001:db8::/64" });
    expect(ipTarget("2001:db8:1:2:3:4:5:6")).toEqual({ kind: "cidr", value: "2001:db8:1:2::/64" });
    expect(ipTarget("fe80::1%eth0")).toEqual({ kind: "cidr", value: "fe80::/64" });
    expect(ipTarget("::1")).toEqual({ kind: "cidr", value: "::/64" });
    for (const ip of ["203.0.113.7", "::ffff:203.0.113.7", "::ffff:cb00:7107"]) expect(ipTarget(ip)).toEqual({ kind: "ip", value: "203.0.113.7" });
    const calls = mockApi({
      [`GET ${ORG}/findings/${finding.id}`]: { finding: { ...finding, ip: "2001:db8::1" }, evidence: [], actions: [] },
      ["POST /api/v1/orgs/acme/projects/web/security/actions"]: { action: { id: "a1", project: "web", type: "block", kind: "cidr", value: "2001:db8::/64", active: true } },
    });
    open(`/acme/security/findings/${finding.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Block IP" }));
    await userEvent.click(await screen.findByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!)).toMatchObject({ type: "block", kind: "cidr", value: "2001:db8::/64" });
  });

  it("finding detail: rule description and its action; no Allow for an IP known only by its hash", async () => {
    mockApi({
      [`GET ${ORG}/findings/${finding.id}`]: {
        finding: { ...finding, ip: "" },
        evidence: [],
        actions: [],
        rule: { name: "brute_force_ip", title: "Brute force from an IP", description: "Failed sign-ins from one IP." },
        policy: { action: "monitor" },
      },
    });
    open(`/acme/security/findings/${finding.id}`);
    expect(await screen.findByText("Failed sign-ins from one IP.")).toBeTruthy();
    expect(screen.getByText("Reported as would block, never blocks.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Allow" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Block IP" })).toBeNull();
  });

  it("finding detail: the response names the covering block and the requests it refused", async () => {
    const block = { id: "a9", project: "web", orgWide: false, findingId: "other", type: "block", kind: "ip", value: "203.0.113.9", active: true, automatic: true, reason: "", createdAt: "2026-11-22T10:00:00Z", refused: 7 };
    mockApi({ [`GET ${ORG}/findings/${finding.id}`]: { finding: { ...finding, details: { ...finding.details, blockedBy: "a9" } }, evidence: [], actions: [block] } });
    open(`/acme/security/findings/${finding.id}`);
    expect(await screen.findByText("Already blocked by an earlier action (in force). 7 requests refused since.")).toBeTruthy();
    expect(screen.getByText("7 refused")).toBeTruthy(); // under the block's status in the actions table
  });

  it("finding detail: an app block counts the requests the SDK refused", async () => {
    mockApi({
      [`GET ${ORG}/findings/${finding.id}`]: { finding: { ...finding, rule: "sdk_detection", response: "app_blocked", details: { appBlocked: "brute_force_ip" } }, evidence: [], actions: [], appRefused: 0 },
    });
    open(`/acme/security/findings/${finding.id}`);
    expect(await screen.findByText("The app's SDK blocked the IP locally (rule brute_force_ip). No refused requests reported yet (needs SDK 0.6.0).")).toBeTruthy();
    expect(screen.getAllByText("Blocked in app").length).toBeGreaterThan(0);
  });

  it("finding detail: one of something is singular", async () => {
    const one = (unit: string) => ({ ...finding, details: { measured: 1, limit: 1, windowSeconds: 3600, unit } });
    for (const [unit, text] of [["successful sign-ins", "1 successful sign-in (limit 1 in"], ["SDK detections", "1 SDK detection (limit 1 in"], ["countries", "1 country (limit 1 in"], ["new country", "1 new country (limit 1 in"]] as const) {
      mockApi({ [`GET ${ORG}/findings/${finding.id}`]: { finding: one(unit), evidence: [], actions: [] } });
      open(`/acme/security/findings/${finding.id}`);
      expect(await screen.findByText((t) => t.startsWith(text))).toBeTruthy();
      cleanup();
    }
  });

  it("IP page of all products: blocks the IP in a project of its findings, only with the permission", async () => {
    // The events are past their retention: the finding still names the project.
    const stats = { firstSeen: null, lastSeen: null, events: 0, failedAuth: 0, logins: 0, denied: 0, blocked: 0, types: [], countries: [], projects: [], client: null };
    const profile = { ip: "203.0.113.9", ipHash: finding.subject, stats, accounts: [], findings: [finding], actions: [], reputation: [], appBlockedUntil: null };
    const calls = mockApi({
      [`GET ${ORG}/ips/203.0.113.9`]: profile,
      ["POST /api/v1/orgs/acme/projects/web/security/actions"]: { action: { id: "a1", project: "web", type: "block", kind: "ip", value: "203.0.113.9", active: true } },
    });
    open("/acme/ip/203.0.113.9", { canIn: () => false });
    expect(await screen.findByText("Not blocked")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Block IP" })).toBeNull();
    cleanup();
    open("/acme/ip/203.0.113.9", { canIn: (p) => p === "web" });
    await userEvent.click(await screen.findByRole("button", { name: "Block IP" }));
    const loads = calls.filter((c) => c.method === "GET").length;
    await userEvent.click(await screen.findByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "GET").length).toBe(loads + 1)); // the status reloads
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!)).toMatchObject({ type: "block", kind: "ip", value: "203.0.113.9", minutes: 60 });
  });

  it("user page of all products: blocks the account by its key, only with the permission", async () => {
    const key = "a".repeat(64); // the server answers an email with its hash
    const stats = { firstSeen: null, lastSeen: null, events: 0, failedAuth: 0, logins: 0, denied: 0, blocked: 0, types: [], countries: [], projects: [], client: null };
    const calls = mockApi({
      [`GET ${ORG}/accounts/ann%40example.com`]: { account: key, actorIds: [], emailHashes: [key], stats, ips: [], findings: [{ ...finding, subjectKind: "account", subject: key, ip: "" }], actions: [], userLinks: [], appBlockedUntil: null },
      ["POST /api/v1/orgs/acme/projects/web/security/actions"]: { action: { id: "a1", project: "web", type: "block", kind: "account", value: key, active: true } },
    });
    open("/acme/user/ann%40example.com", { canIn: () => false });
    expect(await screen.findByText("Not blocked")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Block account" })).toBeNull();
    cleanup();
    open("/acme/user/ann%40example.com", { canIn: (p) => p === "web" });
    expect(await screen.findByRole("button", { name: "Require new sign-in" })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Block account" }));
    await userEvent.click(await screen.findByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!)).toMatchObject({ type: "block", kind: "account", value: key, minutes: 60 });
  });

  it("account profile: says when a new sign-in is required and when the app blocks it", async () => {
    const until = "2099-01-01T10:00:00Z";
    const stats = { firstSeen: null, lastSeen: null, events: 1, failedAuth: 0, logins: 0, denied: 0, blocked: 0, types: [], countries: [], projects: ["web"], client: null };
    const profile = { account: "u1", actorIds: ["u1"], emailHashes: [], stats, ips: [], findings: [], actions: [], userLinks: [], appBlockedUntil: null };
    const stepUp = { id: "a1", project: "web", type: "step_up", kind: "account", value: "u1", active: true, expiresAt: until, createdAt: until, reason: "" };
    const show = async (extra: object, text: RegExp) => {
      mockApi({ [`GET ${ORG}/accounts/u1`]: { ...profile, ...extra }, [`GET ${ORG}/events`]: { events: [], nextCursor: null } });
      open("/acme/security/accounts/u1");
      expect(await screen.findByText(text)).toBeTruthy();
      const none = screen.queryByText("Not blocked");
      cleanup();
      return none;
    };
    expect(await show({}, /^Not blocked$/)).toBeTruthy();
    expect(await show({ actions: [stepUp] }, /^New sign-in required until /)).toBeNull();
    expect(await show({ appBlockedUntil: until }, /^Blocked in app until /)).toBeNull();
  });

  it("findings: the response filter goes to the server", async () => {
    const calls = mockApi({ [`GET ${ORG}/findings`]: { findings: [{ ...finding, response: "would_block" }], nextCursor: null }, [`GET ${ORG}/detection-rules`]: { rules: [] } });
    open("/acme/security/findings?response=would_block", { project: false });
    expect(await screen.findByText("Would block")).toBeTruthy();
    expect(calls.some((c) => c.url.includes("response=would_block"))).toBe(true);
  });

  it("finding detail: lifting local blocks sends a clear action without a duration", async () => {
    const calls = mockApi({
      [`GET ${ORG}/findings/${finding.id}`]: { finding, evidence: [], actions: [] },
      ["POST /api/v1/orgs/acme/projects/web/security/actions"]: { action: { id: "a2", project: "web", type: "clear", kind: "ip", value: "203.0.113.9", active: true } },
    });
    open(`/acme/security/findings/${finding.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Lift local blocks" }));
    expect(screen.queryByRole("combobox", { name: "Duration" })).toBeNull();
    await userEvent.click(await screen.findByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.method === "POST")!.body!)).toMatchObject({ type: "clear", kind: "ip", value: "203.0.113.9", minutes: null });
  });

  it("actions: org-wide block for all projects, listed and revoked through the org route", async () => {
    const orgAction = { id: "a3", project: "", orgWide: true, type: "block", kind: "ip", value: "203.0.113.5", active: true, automatic: false, reason: "", createdAt: "2026-11-22T10:00:00Z" };
    const calls = mockApi({
      [`GET ${ORG}/actions`]: { actions: [orgAction], nextCursor: null },
      [`POST ${ORG}/actions`]: { action: orgAction },
      [`POST ${ORG}/actions/a3/revoke`]: { action: { ...orgAction, active: false } },
    });
    open("/acme/security/actions");
    expect(await screen.findByText("All projects")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    await userEvent.click(await screen.findByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url === `${ORG}/actions/a3/revoke`)).toBe(true));
    await userEvent.click(screen.getByRole("button", { name: "New action" }));
    await userEvent.click(await screen.findByRole("combobox", { name: "Project" }));
    await userEvent.click(await screen.findByRole("option", { name: "All projects" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Value" }), "203.0.113.5");
    await userEvent.click(screen.getByRole("button", { name: "Save action" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url === `${ORG}/actions`)).toBe(true));
  });

  it("finding detail hides triage and actions in projects where the user lacks them", async () => {
    mockApi({ [`GET ${ORG}/findings/${finding.id}`]: { finding, evidence: [], actions: [] } });
    // Held somewhere (can), but not in the finding's project web; actions only in hub.
    open(`/acme/security/findings/${finding.id}`, { project: false, canIn: (p, perm) => p === "hub" && perm === "security.actions.manage" });
    expect(await screen.findByText("Evidence (0 events)")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Block IP" }));
    // Only hub to choose: no project select.
    expect(await screen.findByRole("button", { name: "Save action" })).toBeTruthy();
    expect(screen.queryByRole("combobox", { name: "Project" })).toBeNull();
  });

  it("events explorer expands an event and keeps filters in the URL", async () => {
    const calls = mockApi({ [`GET ${ORG}/events`]: { events: [event], nextCursor: null } });
    open("/acme/security/events?outcome=failed", { project: false });
    await userEvent.click(await screen.findByRole("button", { name: /auth\.login\.failed/ }));
    expect(screen.getByText("bad_password", { exact: false })).toBeTruthy();
    expect(calls[0]!.url).toMatch(/^\/api\/v1\/orgs\/acme\/security\/events\?outcome=failed&from=/);
    // An opened event offers its own Analyze with AI (MCP target event:<id>) and Copy for AI, next to the page's.
    expect(screen.getAllByRole("button", { name: /Analyze with AI/ })).toHaveLength(2);
    expect(screen.getAllByRole("button", { name: "Copy for AI" })).toHaveLength(2);
  });

  it("Copy for AI text of a finding carries the evidence but no raw email", () => {
    const text = findingMarkdown(finding, [event], []);
    expect(text).toContain("brute_force_ip");
    expect(text).toContain("email:aaaaaaaaaaaa");
    expect(text).not.toContain("@");
  });

  it("fills the endpoint into the integration prompt", () => {
    const text = integrationPrompt("https://pw.example.com/ingest/security");
    expect(text).toContain("PULSEWARD_SECURITY_ENDPOINT=https://pw.example.com/ingest/security");
    expect(text).not.toContain("{{ENDPOINT}}");
    expect(security.ingest?.connection?.("k1", "https://pw.example.com")).toEqual([
      { label: "PULSEWARD_SECURITY_ENDPOINT", value: "https://pw.example.com/ingest/security" },
      { label: "PULSEWARD_SECURITY_KEY", value: "k1" },
    ]);
  });
});

describe("integration coverage", () => {
  it("marks seen event classes done and links them to exactly those events", async () => {
    const check = (key: string, type: string, lastSeen: string | null, count = 0, optional = false) => ({ key, label: key, hint: `${key} hint`, optional, type, lastSeen, count });
    mockApi({
      [`GET ${ORG}/coverage`]: {
        since: "2026-11-16T10:00:00Z",
        projects: [
          {
            project: "web",
            sdk: {
              versions: [
                { version: "0.4.0", lastSeen: "2026-11-22T10:00:00Z" },
                { version: "0.3.1", lastSeen: "2026-11-22T09:00:00Z" },
              ],
              running: "0.3.1",
              latest: "0.4.0",
              outdated: true,
              missing: ["blocking by IP reputation", "allowed countries"],
            },
            checks: [check("events", "", "2026-11-22T10:00:00Z", 3), check("password_reset", "auth.password_reset.*", "2026-11-22T10:00:00Z", 2), check("signup", "auth.signup", null), check("two_factor", "auth.2fa.*", null, 0, true), check("unknown_user", "auth.*", "2026-11-22T10:00:00Z", 1, true)],
          },
        ],
      },
    });
    open("/acme/security/connect");
    expect(await screen.findByText("2 of 3 required event classes seen.")).toBeTruthy();
    const link = screen.getByRole("link", { name: /2 in 7 days/ });
    expect(new URL(link.getAttribute("href")!, "http://x").searchParams.get("type")).toBe("auth.password_reset.*");
    expect(screen.getAllByText("Not seen in 7 days.", { exact: false })).toHaveLength(2);
    expect(screen.getAllByText("(if your app has it)")).toHaveLength(2);
    // A check matched by attributes.reason links to its closest type filter.
    const reason = screen.getByRole("link", { name: /1 in 7 days/ });
    expect(new URL(reason.getAttribute("href")!, "http://x").searchParams.get("type")).toBe("auth.*");
    // Two instances on different versions: the older one counts.
    expect(screen.getByText(/SDK 0.3.1 in use, 0.4.0 available: update to get blocking by IP reputation, allowed countries\./)).toBeTruthy();
    expect(screen.getByRole("link", { name: "@pulseward/security releases" })).toBeTruthy();
  });

  it("shows when the policy and the guard were last seen, and the self-test with the project's token", async () => {
    const check = (key: string, lastSeen: string | null, type = "") => ({ key, label: key, hint: `${key} hint`, optional: false, type, lastSeen, count: lastSeen ? 1 : 0 });
    mockApi({
      [`GET ${ORG}/coverage`]: {
        since: "2026-11-16T10:00:00Z",
        projects: [{ project: "web", sdk: null, testToken: "abc123", checks: [check("policy", "2026-11-22T10:00:00Z"), check("guarded", null), check("block_test", null, "access.blocked")] }],
      },
    });
    open("/acme/security/connect");
    expect(await screen.findByText(/X-Pulseward-Test: abc123/)).toBeTruthy();
    // The fetch checks have no events to link to.
    expect(screen.queryByRole("link", { name: /in 7 days/ })).toBeNull();
    expect(screen.getAllByText("Not seen in 7 days.", { exact: false })).toHaveLength(2);
  });

  it("shows a detected SDK update as in progress", async () => {
    const checks = [{ key: "events", label: "events", hint: "", optional: false, type: "", lastSeen: "2026-11-22T10:00:00Z", count: 1 }];
    const sdk = { versions: [], running: "0.3.1", latest: "0.4.0", outdated: true, missing: ["allowed countries"], current: "0.4.0" };
    mockApi({
      [`GET ${ORG}/coverage`]: {
        since: "2026-11-16T10:00:00Z",
        projects: [
          { project: "web", checks, sdk: { ...sdk, clearsAt: "2026-11-23T09:00:00Z" } },
          { project: "api", checks, sdk: { ...sdk, clearsAt: null } },
        ],
      },
    });
    open("/acme/security/connect", { project: false });
    expect(await screen.findByText(/SDK 0.4.0 detected, 0.3.1 no longer reports. This notice clears on .*2026/)).toBeTruthy();
    expect(screen.getByText(/SDK 0.4.0 detected, but 0.3.1 reported in the last few minutes too/)).toBeTruthy();
    expect(screen.getAllByText("Security SDK update in progress")).toHaveLength(2);
    expect(screen.queryByText(/available/)).toBeNull();
  });

  it("shows no SDK notice when up to date or unknown", async () => {
    const checks = [{ key: "events", label: "events", hint: "", optional: false, type: "", lastSeen: "2026-11-22T10:00:00Z", count: 1 }];
    mockApi({
      [`GET ${ORG}/coverage`]: {
        since: "2026-11-16T10:00:00Z",
        projects: [
          { project: "web", checks, sdk: { versions: [{ version: "0.4.0", lastSeen: "2026-11-22T10:00:00Z" }], running: "0.4.0", latest: "0.4.0", outdated: false, missing: [] } },
          { project: "php", checks, sdk: null },
        ],
      },
    });
    open("/acme/security/connect", { project: false });
    expect(await screen.findAllByText("1 of 1 required event classes seen.")).toHaveLength(2);
    expect(screen.queryByText(/available/)).toBeNull();
  });
});

describe("alert rules", () => {
  it("selects the finding events a rule notifies of", async () => {
    const rules = "/api/v1/orgs/acme/projects/web/security/alerts/rules";
    const rule = { id: "r1", name: "Pager", enabled: true, minSeverity: "high", events: ["finding.opened", "finding.escalated"], skipAutoHandled: false, channels: ["c1"] };
    const calls = mockApi({
      [`GET ${rules}`]: { rules: [rule] },
      [`PUT ${rules}/r1`]: { rule },
      "GET /api/v1/orgs/acme/notify/channels": { channels: [{ id: "c1", name: "Slack", type: "slack", enabled: true }] },
    });
    open("/acme/security/alerts");
    expect(await screen.findByText("Opened, Escalated")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    await userEvent.click(await screen.findByRole("checkbox", { name: "A finding is resolved" }));
    await userEvent.click(screen.getByRole("switch", { name: "Skip findings that were handled automatically" }));
    await userEvent.click(screen.getByRole("button", { name: "Save rule" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const body = JSON.parse(calls.find((c) => c.method === "PUT")!.body!);
    expect(body.events).toEqual(["finding.opened", "finding.escalated", "finding.resolved"]);
    expect(body.skipAutoHandled).toBe(true);
  });
});

it("opens a finding's short ID from the quick menu, only in visible projects", () => {
  expect(security.lookup!("web-sec-3", ["web"])).toEqual([{ label: "WEB-SEC-3", hint: "Finding", path: "findings/WEB-SEC-3" }]);
  expect(security.lookup!("API-SEC-3", ["web"])).toEqual([]);
  expect(security.lookup!("WEB-3", ["web"])).toEqual([]);
});

it("keeps unsaved policy edits when a block is added", async () => {
  let version = 1;
  let loads = 0;
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const p = url.split("?")[0];
    if (init?.method === "POST") { version++; return new Response(JSON.stringify({ action: { id: "a", type: "block", kind: "ip", value: "203.0.113.7", project: "web" } })); }
    if (p === "/api/v1/orgs/acme/projects/web/security/policy" && ++loads) return new Response(JSON.stringify({ settings: { rules: {}, autoBlockMinutes: 60, userLink: "", blockCountries: [], allowCountries: [], storeIp: true, reputation: false, reputationBlock: [], version, updatedAt: null }, rules: {}, catalog: [], document: {}, orgAutoBlock: false, instanceStoreIp: true, reputationSources: [] }));
    if (p === `${ORG}/actions`) return new Response(JSON.stringify({ actions: [], nextCursor: null }));
    return new Response(JSON.stringify({ error: { code: "not_found", message: "x" } }), { status: 404 });
  });
  open("/acme/security/policies");
  const user = userEvent.setup();
  await user.type(await screen.findByPlaceholderText("AT, DE, CH"), "AT");
  await user.click(screen.getByRole("button", { name: "Block or allow" }));
  await user.type(within(await screen.findByRole("dialog")).getByLabelText("Value"), "203.0.113.7");
  await user.click(screen.getByRole("button", { name: "Save action" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await waitFor(() => expect(loads).toBeGreaterThan(1));
  await new Promise((r) => setTimeout(r, 50)); // the reload renders
  expect((screen.getByPlaceholderText("AT, DE, CH") as HTMLInputElement).value).toBe("AT");
});
