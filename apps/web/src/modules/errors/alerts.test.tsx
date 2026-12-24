// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { errors } from "./index";
import { filterText, MANAGE, triggerText, type AlertRule, capHint } from "./alerts";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/errors/alerts";
const CHANNELS = "/api/v1/orgs/acme/notify/channels";
type Call = { method: string; url: string; body?: unknown };
type Reply = { status?: number; body: unknown };

/** Answers fetch by "METHOD path" (query ignored) and records every call. */
function mockApi(replies: Record<string, Reply>) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const r = replies[`${method} ${url.split("?")[0]}`];
    if (!r) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(r.body), { status: r.status ?? 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function open(path: string, permissions: string[] = [MANAGE, "notify.channels.view"], project: TenantContext["project"] = null, extra: Partial<TenantContext> = {}) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project,
    environment: null,
    can: (p) => permissions.includes(p),
    refresh: () => {},
    ...extra,
  };
  const router = createMemoryRouter([{ path: "/:org/errors", children: errors.routes }], { initialEntries: [path] });
  render(
    <TenantCtx.Provider value={tenant}>
      <RouterProvider router={router} />
    </TenantCtx.Provider>,
  );
  return () => router.state.location.pathname + router.state.location.search;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const channel = { id: "c1", name: "#ops", type: "slack", enabled: true };
const rule: AlertRule = {
  id: "0195f000-0000-7000-8000-000000000001",
  name: "Production errors",
  enabled: true,
  projects: ["web"],
  triggers: [{ type: "new_issue" }, { type: "frequency", count: 100, minutes: 60 }],
  filters: { environment: "production", minLevel: "error", release: "latest", tags: [{ key: "browser", value: "Chrome" }], contains: "", issueType: "", assigned: "" },
  channels: ["c1", "gone"],
  assignTo: null,
  cooldownMinutes: 0,
  issueCooldownMinutes: 30,
  mutedUntil: null,
  lastFiredAt: "2026-11-22T10:00:00Z",
  legacyTargets: 0,
  createdAt: "2026-11-22T10:00:00Z",
  updatedAt: "2026-11-22T10:00:00Z",
};

describe("alerts", () => {
  it("is an org-wide page with a permission-gated nav entry", () => {
    const nav = errors.nav.find((n) => n.path === "alerts");
    expect(nav?.permission).toBe(MANAGE);
    expect(nav?.project).toBeFalsy();
  });

  it("summarizes triggers and filters", () => {
    expect(rule.triggers.map(triggerText)).toEqual(["New issue", "> 100 events in 60 min"]);
    expect(triggerText({ type: "spike", factor: 3, minutes: 60, count: 50 })).toBe("Spike 3x in 60 min (min 50)");
    expect(filterText(rule.filters)).toBe("env production, error or worse, latest release, browser:Chrome");
  });

  it("lists rules with channel links (deleted ones named so) and opens a rule from the URL", async () => {
    mockApi({ [`GET ${API}/rules`]: { body: { rules: [rule] } }, [`GET ${CHANNELS}`]: { body: { channels: [channel] } } });
    const at = open("/acme/errors/alerts");
    const table = await screen.findByRole("table", { name: "Alert rules" });
    expect(await within(table).findByText("Production errors")).toBeTruthy();
    expect(within(table).getByRole("link", { name: "#ops" }).getAttribute("href")).toBe("/acme/settings/notifications?channel=c1#deliveries");
    expect(within(table).getByText("Deleted channel")).toBeTruthy();
    expect(within(table).getByText("Active")).toBeTruthy();

    await userEvent.click(within(table).getByText("Production errors"));
    await waitFor(() => expect(at()).toBe(`/acme/errors/alerts?rule=${rule.id}`));
    const dialog = await screen.findByRole("dialog");
    expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("Production errors");
    expect((within(dialog).getByRole("checkbox", { name: "#ops (slack)" }) as HTMLElement).getAttribute("aria-checked")).toBe("true");
  });

  it("points to org settings when there are no channels", async () => {
    mockApi({ [`GET ${API}/rules`]: { body: { rules: [] } }, [`GET ${CHANNELS}`]: { body: { channels: [] } } });
    open("/acme/errors/alerts");
    expect(await screen.findByText("No notification channels yet")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Create a channel" }).getAttribute("href")).toBe("/acme/settings/notifications?edit=new");
  });

  it("creates a rule with triggers, filters and channels, and shows field errors", async () => {
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [] } },
      [`GET ${CHANNELS}`]: { body: { channels: [channel] } },
      [`POST ${API}/rules`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { "triggers.1.count": "must be between 1 and 100000" } } } },
    });
    open("/acme/errors/alerts?rule=new");
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("radio", { name: /Custom/ }));
    await userEvent.type(within(dialog).getByLabelText("Name"), "Prod");
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "A resolved or ignored issue comes back (regression)" })); // off
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "An issue affects many users" }));
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "#ops (slack)" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Filters: all events" }));
    await userEvent.type(within(dialog).getByLabelText("Environment"), "production");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save rule" }));
    expect(await within(dialog).findByText("must be between 1 and 100000")).toBeTruthy();
    expect(calls.find((c) => c.method === "POST")).toMatchObject({
      url: `${API}/rules`,
      body: {
        name: "Prod",
        enabled: true,
        projects: [],
        triggers: [{ type: "new_issue" }, { type: "users", count: 10, minutes: 60 }],
        filters: { environment: "production", minLevel: "", release: "", tags: [], contains: "", issueType: "", assigned: "" },
        channels: ["c1"],
        assignTo: null,
        issueCooldownMinutes: 30,
        cooldownMinutes: 0,
      },
    });
  });

  it("starts a new rule from a template and opens a collapsed section with a field error", async () => {
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [] } },
      [`GET ${CHANNELS}`]: { body: { channels: [channel] } },
      [`POST ${API}/rules`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { cooldownMinutes: "must be at least the window" } } } },
    });
    open("/acme/errors/alerts?rule=new");
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("radio", { name: /Error spike/ }));
    expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("Error spike");
    expect(within(dialog).getByRole("button", { name: "Filters: error or worse" })).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "#ops (slack)" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save rule" }));
    expect(await within(dialog).findByText("must be at least the window")).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: /^Advanced/ }).getAttribute("aria-expanded")).toBe("true");
    expect(calls.find((c) => c.method === "POST")!.body).toMatchObject({
      name: "Error spike",
      triggers: [{ type: "spike", factor: 3, minutes: 60, count: 50 }],
      filters: { minLevel: "error" },
      channels: ["c1"],
      cooldownMinutes: 0,
    });
  });

  it("limits a rule to projects from the unfiltered view, never sending an empty selection as all", async () => {
    const web = { id: "p1", slug: "web", name: "Web" };
    const api = { id: "p2", slug: "api", name: "API" };
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [] } },
      [`GET ${CHANNELS}`]: { body: { channels: [channel] } },
      [`POST ${API}/rules`]: { body: { rule } },
    });
    open("/acme/errors/alerts?rule=new", undefined, null, { projects: [web, api], projectsWith: (p) => (p === MANAGE ? [web] : []) });
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("radio", { name: /Custom/ }));
    await userEvent.type(within(dialog).getByLabelText("Name"), "Web only");
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "#ops (slack)" }));
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "All projects (also ones added later)" }));
    expect(within(dialog).queryByRole("checkbox", { name: "API" })).toBeNull(); // only projects where rules may be managed
    await userEvent.click(within(dialog).getByRole("button", { name: "Save rule" }));
    expect(await within(dialog).findByText("Pick at least one project.")).toBeTruthy();
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "Web" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save rule" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toMatchObject({ projects: ["web"] }));
  });

  it("runs a dry run and mutes a saved rule", async () => {
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [rule] } },
      [`GET ${CHANNELS}`]: { body: { channels: [channel] } },
      [`POST ${API}/dry-run`]: { body: { results: [{ type: "new_issue", fires: 4 }, { type: "frequency", fires: 1 }] } },
      [`POST ${API}/rules/${rule.id}/mute`]: { body: { rule: { ...rule, mutedUntil: "2999-01-01T00:00:00Z" } } },
    });
    open(`/acme/errors/alerts?rule=${rule.id}`);
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Dry run" }));
    expect(await within(dialog).findByText("In the last 24 hours this rule would have notified")).toBeTruthy();
    expect(within(dialog).getByText("4×")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: /^Advanced/ }));
    await userEvent.click(within(dialog).getByRole("button", { name: "1 day" }));
    expect(await within(dialog).findByRole("button", { name: "Unmute" })).toBeTruthy();
    expect(calls.find((c) => c.url.endsWith("/mute"))!.body).toEqual({ minutes: 1440 });
  });

  it("explains missing access without calling the API", async () => {
    const calls = mockApi({});
    open("/acme/errors/alerts", []);
    expect(await screen.findByText("No access to alerts")).toBeTruthy();
    expect(calls).toHaveLength(0);
  });
});

it("warns about per-issue counts above what is stored", () => {
  expect(capHint("frequency", { count: "1000", minutes: "60" }, 1000)).toContain("at most 1,000 events");
  expect(capHint("users", { count: "999", minutes: "5" }, 1000)).toBeUndefined();
  expect(capHint("frequency", { count: "1500", minutes: "120" }, 1000)).toBeUndefined();
  expect(capHint("volume", { count: "5000", minutes: "60" }, 1000)).toBeUndefined();
  expect(capHint("frequency", { count: "5000", minutes: "60" }, 0)).toBeUndefined();
});
