// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx, TenantCtx, type Role } from "@/kernel/context";
import { channelTypeLabel, CHANNEL_TYPES, MANAGE, NotificationsPage, parseHeaders, VIEW, type Channel, type Delivery } from "./notifications";
import { AGENT_GUARD, agentPrompt } from "./agent-setup";
import { SILENCES, type Silence } from "./silences";

configure({ asyncUtilTimeout: 5000 });

const BASE = "/api/v1/orgs/acme/notify";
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

const me = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: false, twoFactorEnabled: true };

function renderPage(element: ReactNode, path: string, permissions: string[], role: Role = "admin") {
  const router = createMemoryRouter([{ path: "*", element }], { initialEntries: [path] });
  render(
    <ToastProvider>
      <SessionCtx value={{ user: me, needsSetup: false, refresh: async () => {} }}>
        <TenantCtx
          value={{ org: { id: "o1", slug: "acme", name: "Acme", role }, project: null, environment: null, can: (p) => permissions.includes(p), refresh: () => {} }}
        >
          <RouterProvider router={router} />
        </TenantCtx>
      </SessionCtx>
    </ToastProvider>,
  );
  return () => router.state.location.pathname + router.state.location.search;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const channel: Channel = {
  id: "c1",
  name: "Ops hook",
  type: "webhook",
  enabled: true,
  host: "hooks.example.com",
  hasSecret: true,
  createdBy: "u1",
  createdAt: "2026-11-22T10:00:00Z",
  updatedAt: "2026-11-22T10:00:00Z",
  stats: { sent: 12, failed: 2, pending: 0 },
};
const delivery = (status: Delivery["status"], extra: Partial<Delivery> = {}): Delivery => ({
  id: `d-${status}`,
  channelId: "c1",
  channelName: "Ops hook",
  channelType: "webhook",
  source: "errors",
  event: "issue.new_issue",
  severity: "error",
  title: "New issue WEB-1: TypeError",
  url: "https://pw.example/acme/errors/issues/WEB-1",
  status,
  attempts: 1,
  lastError: "",
  createdAt: "2026-11-22T10:00:00Z",
  sentAt: null,
  nextAttemptAt: "2026-11-22T10:00:30Z",
  ...extra,
});

describe("notification channels", () => {
  it("always names the generic type Generic webhook, offers it first and the rest by label", () => {
    expect(channelTypeLabel("webhook")).toBe("Generic webhook");
    expect(CHANNEL_TYPES.map((t) => t.label)).toEqual([
      "Generic webhook",
      "Alphorn",
      "Claude Code",
      "Discord",
      "Email",
      "GitHub Actions (Codex, Gemini)",
      "Google Chat",
      "Grok Build",
      "Microsoft Teams",
      "ntfy",
      "PagerDuty",
      "Push",
      "Slack",
      "Telegram",
    ]);
  });

  it("creates a push channel for members", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      ["GET /api/v1/orgs/acme/members"]: [200, { members: [{ userId: "u1", name: "Ada", email: "ada@example.com", role: "admin", twoFactorEnabled: true, joinedAt: "2026-11-22T10:00:00Z" }] }],
      [`POST ${BASE}/channels`]: [201, { channel: { ...channel, type: "push" } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=new", [VIEW, MANAGE, "tenancy.members.view"]);
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Name"), "Phones");
    await userEvent.click(within(dialog).getByRole("combobox", { name: "Type" }));
    await userEvent.click(await screen.findByRole("option", { name: "Push" }));
    expect(await within(dialog).findByText("Ada")).toBeTruthy(); // the creator is preselected
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ name: "Phones", type: "push", enabled: true, members: ["u1"] }));
  });

  it("sets up a coding agent: the prompt for this organization, the Fire URL and the token", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`POST ${BASE}/channels`]: [201, { channel: { ...channel, type: "claude" } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=new", [VIEW, MANAGE]);
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Name"), "Claude");
    await userEvent.click(within(dialog).getByRole("combobox", { name: "Type" }));
    await userEvent.click(await screen.findByRole("option", { name: "Claude Code" }));
    expect(within(dialog).getByText(/with the organization "acme"/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Assess findings" }));
    expect(within(dialog).getByText(/The assessment is the only change you may make/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("switch", { name: /May also block/ }));
    expect(within(dialog).getByText(/you may block its source once/)).toBeTruthy();
    const url = "https://api.anthropic.com/v1/claude_code/routines/trig_1/fire";
    await userEvent.type(within(dialog).getByLabelText("Fire URL"), url);
    await userEvent.type(within(dialog).getByPlaceholderText("sk-ant-oat01-…"), "sk-ant-oat01-x");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ name: "Claude", type: "claude", enabled: true, url, secret: "sk-ant-oat01-x" }));
  });

  it("documents the same agent prompt", () => {
    const docs = readFileSync(join(process.cwd(), "../../docs/ai/automatic-fixes.md"), "utf8");
    expect(docs).toContain(agentPrompt("claude", "acme"));
    expect(docs).toContain(agentPrompt("claude", "acme", "assess"));
    expect(docs.split(AGENT_GUARD)).toHaveLength(6); // the workflow, the scheduled check and the three prompts
    expect(docs).toContain(agentPrompt("claude", "acme", "contain"));
    expect(agentPrompt("grok", "acme")).toContain(AGENT_GUARD);
  });

  it("keeps, replaces and removes a Generic webhook's headers", async () => {
    expect(parseHeaders("Authorization: Bearer a:b\n\nX-Version: 1")).toEqual({ Authorization: "Bearer a:b", "X-Version": "1" });
    expect(parseHeaders("no colon")).toBeNull();
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [{ ...channel, headers: ["Authorization"] }] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`PUT ${BASE}/channels/c1`]: [200, { channel }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c1", [VIEW, MANAGE]);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Saved: Authorization. Leave empty to keep them.")).toBeTruthy();
    const input = within(dialog).getByLabelText("Headers");
    await userEvent.type(input, "nonsense");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    expect(await within(dialog).findByText(/one "Name: value" per line, each name once/)).toBeTruthy();
    expect(calls.some((c) => c.method === "PUT")).toBe(false);
    await userEvent.clear(input);
    await userEvent.click(within(dialog).getByRole("button", { name: "Remove the saved headers" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ name: "Ops hook", type: "webhook", enabled: true, headers: {} }));
  });

  it("lists channels with counts linking to the filtered delivery log", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [channel] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [delivery("sent"), delivery("failed", { lastError: "HTTP 500", attempts: 5 }), delivery("pending")] }],
    });
    const at = renderPage(<NotificationsPage />, "/acme/settings/notifications", [VIEW, MANAGE]);
    const table = await screen.findByRole("table", { name: "Notification channels" });
    expect(await within(table).findByText("Ops hook")).toBeTruthy();
    expect(within(table).getByText("Generic webhook · hooks.example.com")).toBeTruthy();
    const log = await screen.findByRole("table", { name: "Delivery log" });
    expect(within(log).getByText("Sent")).toBeTruthy();
    expect(within(log).getByText("Failed")).toBeTruthy();
    expect(within(log).getByText("HTTP 500")).toBeTruthy();
    expect(within(log).getByText("Retrying")).toBeTruthy();
    expect(within(log).getAllByRole("link", { name: "New issue WEB-1: TypeError" })[0]!.getAttribute("href")).toBe(delivery("sent").url);

    await userEvent.click(within(table).getByRole("link", { name: "2 failed" }));
    await waitFor(() => expect(at()).toBe("/acme/settings/notifications?channel=c1&status=failed"));
    await waitFor(() => expect(calls.some((c) => c.url === `${BASE}/deliveries?channel=c1&status=failed`)).toBe(true));
  });

  it("members see channels read-only, without the delivery log", async () => {
    const calls = mockApi({ [`GET ${BASE}/channels`]: [200, { channels: [{ id: "c1", name: "Ops hook", type: "webhook", enabled: true }] }] });
    renderPage(<NotificationsPage />, "/acme/settings/notifications", [VIEW], "member");
    expect(await screen.findByText("Ops hook")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "New channel" })).toBeNull();
    expect(screen.queryByRole("table", { name: "Delivery log" })).toBeNull();
    expect(calls.every((c) => !c.url.includes("deliveries") && !c.url.includes("details"))).toBe(true);
  });

  it("creates a channel with field errors next to the inputs", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`POST ${BASE}/channels`]: [422, { error: { code: "invalid", message: "Some fields are invalid.", fields: { url: "must be a public address" } } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=new", [VIEW, MANAGE]);
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Name"), "Pager");
    await userEvent.type(within(dialog).getByLabelText("Webhook URL"), "https://127.0.0.1/x");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    expect(await within(dialog).findByText("must be a public address")).toBeTruthy();
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({ name: "Pager", type: "webhook", enabled: true, url: "https://127.0.0.1/x" });
  });

  it("edits vendor channels without a URL: Telegram's chat ID, PagerDuty's region, keys kept", async () => {
    const tg: Channel = { ...channel, id: "c2", name: "TG", type: "telegram", host: "api.telegram.org", chatId: "-100123", topicId: 7 };
    const pd: Channel = { ...channel, id: "c3", name: "PD", type: "pagerduty", host: "events.eu.pagerduty.com", region: "eu" };
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [tg, pd] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`PUT ${BASE}/channels/c2`]: [200, { channel: tg }],
      [`PUT ${BASE}/channels/c3`]: [200, { channel: pd }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c2", [VIEW, MANAGE]);
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("Webhook URL")).toBeNull();
    expect(within(dialog).getByText("Bot token")).toBeTruthy();
    const chat = within(dialog).getByLabelText("Chat ID");
    expect((chat as HTMLInputElement).value).toBe("-100123");
    await userEvent.clear(chat);
    await userEvent.type(chat, "@ops_alerts");
    const topic = within(dialog).getByLabelText("Topic ID");
    expect((topic as HTMLInputElement).value).toBe("7");
    await userEvent.clear(topic);
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    // An emptied topic is sent as 0, which removes it.
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ name: "TG", type: "telegram", enabled: true, chatId: "@ops_alerts", topicId: 0 }));
    cleanup();

    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c3", [VIEW, MANAGE]);
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Integration key")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.find((c) => c.url.endsWith("/c3"))?.body).toEqual({ name: "PD", type: "pagerduty", enabled: true, region: "eu" }));
  });

  it("tests a saved channel and keeps its secret unless changed", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [channel] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`POST ${BASE}/channels/c1/test`]: [200, { ok: false, error: "HTTP 404" }],
      [`PUT ${BASE}/channels/c1`]: [200, { channel }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c1", [VIEW, MANAGE]);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Saved for hooks.example.com. Leave empty to keep it.")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Send test" }));
    expect(await within(dialog).findByText("HTTP 404")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ name: "Ops hook", type: "webhook", enabled: true });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull()); // saving closes the drawer
  });

  it("after a type switch shows the secret error and clears the stored secret on request", async () => {
    const msg = "enter the secret again (or clear it): the type changed";
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [channel] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`PUT ${BASE}/channels/c1`]: [422, { error: { code: "invalid", message: "Some fields are invalid.", fields: { secret: msg } } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c1", [VIEW, MANAGE]);
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByLabelText("Type"));
    await userEvent.click(await screen.findByRole("option", { name: "Alphorn" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    expect(await within(dialog).findByText(msg)).toBeTruthy();
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ name: "Ops hook", type: "alphorn", enabled: true });
    await userEvent.click(within(dialog).getByRole("button", { name: /Remove the saved/ }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.filter((c) => c.method === "PUT")[1]?.body).toEqual({ name: "Ops hook", type: "alphorn", enabled: true, secret: "" }));
  });

  it("offers Email only with SMTP and saves its recipients", async () => {
    const mail: Channel = { ...channel, id: "c2", name: "On-call mail", type: "email", host: "", hasSecret: false, recipients: ["ops@example.com", "oncall@example.com"] };
    mockApi({ [`GET ${BASE}/channels/details`]: [200, { channels: [], mailEnabled: false }], [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }] });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=new", [VIEW, MANAGE]);
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/Email is offered once an instance admin/)).toBeTruthy();
    await userEvent.click(within(dialog).getByLabelText("Type"));
    expect(screen.queryByRole("option", { name: "Email" })).toBeNull();
    cleanup();

    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [mail], mailEnabled: true }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`PUT ${BASE}/channels/c2`]: [200, { channel: mail }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications?edit=c2", [VIEW, MANAGE]);
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("Webhook URL")).toBeNull();
    const input = within(dialog).getByLabelText("Recipients");
    await userEvent.type(input, "team@example.com{Enter}");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save channel" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({
      name: "On-call mail",
      type: "email",
      enabled: true,
      recipients: ["ops@example.com", "oncall@example.com", "team@example.com"],
    });
    expect(screen.getByText("Email · 2 recipients")).toBeTruthy();
  });
});

describe("silences", () => {
  const active: Silence = {
    id: "s1",
    name: "Deploy",
    startsAt: "2026-11-22T10:00:00Z",
    endsAt: "2099-11-22T12:00:00Z",
    sources: ["errors"],
    projectIds: [],
    state: "active",
    createdBy: { id: "u1", name: "Ada" },
    createdAt: "2026-11-22T10:00:00Z",
    endedAt: null,
    endedBy: null,
  };

  it("shows the active silence, ends it and marks silenced deliveries", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [channel] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [delivery("silenced", { silenceId: "s1", silenceName: "Deploy" })] }],
      [`GET ${BASE}/silences`]: [200, { silences: [active] }],
      [`POST ${BASE}/silences/s1/end`]: [200, { silence: { ...active, state: "ended" } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications", [VIEW, MANAGE, SILENCES]);
    expect(await screen.findByText("Notifications are silenced")).toBeTruthy();
    const log = await screen.findByRole("table", { name: "Delivery log" });
    expect(await within(log).findByText("Silenced")).toBeTruthy();
    expect(within(log).getByText("by “Deploy”")).toBeTruthy();
    const table = screen.getByRole("table", { name: "Silences" });
    expect(within(table).getByText("Errors, whole organization")).toBeTruthy();
    await userEvent.click(within(table).getByRole("button", { name: "End now" }));
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    await userEvent.click(await screen.findByRole("button", { name: "End silence" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url === `${BASE}/silences/s1/end`)).toBe(true));
  });

  it("creates a silence with a quick duration and shows field errors", async () => {
    const calls = mockApi({
      [`GET ${BASE}/channels/details`]: [200, { channels: [] }],
      [`GET ${BASE}/deliveries`]: [200, { deliveries: [] }],
      [`GET ${BASE}/silences`]: [200, { silences: [] }],
      [`POST ${BASE}/silences`]: [422, { error: { code: "invalid", message: "Some fields are invalid.", fields: { endsAt: "must be at most 30 days ahead" } } }],
    });
    renderPage(<NotificationsPage />, "/acme/settings/notifications", [VIEW, MANAGE, SILENCES]);
    await userEvent.click(await screen.findByRole("button", { name: "New silence" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Name or reason"), "Migration");
    await userEvent.click(within(dialog).getByRole("button", { name: "4 hours" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Start silence" }));
    expect(await within(dialog).findByText("must be at most 30 days ahead")).toBeTruthy();
    const body = calls.find((c) => c.method === "POST")!.body as { endsAt: string };
    expect(body).toMatchObject({ name: "Migration", startsAt: null, sources: [], projectIds: [] });
    const hours = (new Date(body.endsAt).getTime() - Date.now()) / 3600_000;
    expect(hours).toBeGreaterThan(3.9);
    expect(hours).toBeLessThan(4.1);
  });

  it("members see silences without managing them", async () => {
    mockApi({ [`GET ${BASE}/channels`]: [200, { channels: [] }], [`GET ${BASE}/silences`]: [200, { silences: [active] }] });
    renderPage(<NotificationsPage />, "/acme/settings/notifications", [VIEW], "member");
    expect(await screen.findByText("Notifications are silenced")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "New silence" })).toBeNull();
    expect(screen.queryByRole("button", { name: "End now" })).toBeNull();
  });
});
