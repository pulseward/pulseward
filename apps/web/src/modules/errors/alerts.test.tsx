// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { errors } from "./index";
import { MANAGE, triggerSummary, type AlertDelivery, type AlertRule } from "./alerts";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/projects/web/errors/alerts";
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

function open(path: string, permissions: string[] = [MANAGE]) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: { id: "p1", slug: "web", name: "Web" },
    environment: "prod",
    can: (p) => permissions.includes(p),
    refresh: () => {},
  };
  const router = createMemoryRouter([{ path: "/:org/:project/errors", children: errors.routes }], { initialEntries: [path] });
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

const rule: AlertRule = {
  id: "0195f000-0000-7000-8000-000000000001",
  name: "Production errors",
  enabled: true,
  triggers: { newIssue: true, regression: false, frequency: { count: 100, minutes: 60 } },
  filters: { environment: "production", minLevel: "error" },
  cooldownMinutes: 30,
  targets: [{ id: "t1", type: "slack", host: "hooks.slack.com" }],
  createdAt: "2026-11-22T10:00:00Z",
  updatedAt: "2026-11-22T10:00:00Z",
};
const delivery = (status: AlertDelivery["status"], extra: Partial<AlertDelivery> = {}): AlertDelivery => ({
  id: `d-${status}`,
  ruleId: rule.id,
  ruleName: rule.name,
  issueNumber: 7,
  issueTitle: "TypeError: boom",
  trigger: "new",
  targetType: "slack",
  targetHost: "hooks.slack.com",
  status,
  attempts: 1,
  lastError: "",
  createdAt: "2026-11-22T10:00:00Z",
  sentAt: null,
  nextAttemptAt: "2026-11-22T10:00:30Z",
  ...extra,
});

describe("alerts", () => {
  it("has a permission-gated nav entry", () => {
    expect(errors.nav.find((n) => n.path === "alerts")?.permission).toBe(MANAGE);
  });

  it("summarizes triggers", () => {
    expect(triggerSummary(rule.triggers)).toBe("New issue, More than 100 events in 60 min");
  });

  it("lists rules and deliveries with status badges, and opens a rule from the URL", async () => {
    mockApi({
      [`GET ${API}/rules`]: { body: { rules: [rule] } },
      [`GET ${API}/deliveries`]: {
        body: { deliveries: [delivery("sent"), delivery("failed", { lastError: "HTTP 500", attempts: 5 }), delivery("pending")] },
      },
    });
    const at = open("/acme/web/errors/alerts");
    const rules = await screen.findByRole("table", { name: "Alert rules" });
    expect(await within(rules).findByText("Production errors")).toBeTruthy();
    const deliveries = await screen.findByRole("table", { name: "Recent deliveries" });
    expect(within(deliveries).getByText("Sent")).toBeTruthy();
    expect(within(deliveries).getByText("Failed")).toBeTruthy();
    expect(within(deliveries).getByText("HTTP 500")).toBeTruthy();
    expect(within(deliveries).getByText("Retrying")).toBeTruthy();

    await userEvent.click(within(rules).getByText("Production errors"));
    await waitFor(() => expect(at()).toBe(`/acme/web/errors/alerts?rule=${rule.id}`));
    const dialog = await screen.findByRole("dialog");
    expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("Production errors");
    expect(within(dialog).getByText("Saved for hooks.slack.com. Leave empty to keep it.")).toBeTruthy();
  });

  it("creates a rule, keeping the URL out of later state, and shows field errors", async () => {
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [] } },
      [`GET ${API}/deliveries`]: { body: { deliveries: [] } },
      [`POST ${API}/rules`]: { status: 422, body: { error: { code: "invalid", message: "Some fields are invalid.", fields: { "targets.0.url": "must be a public address" } } } },
    });
    const at = open("/acme/web/errors/alerts");
    await userEvent.click(await screen.findByRole("button", { name: "New rule" }));
    await waitFor(() => expect(at()).toBe("/acme/web/errors/alerts?rule=new"));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Name"), "Prod");
    await userEvent.type(within(dialog).getByLabelText("URL"), "https://127.0.0.1/hook");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save rule" }));
    expect(await within(dialog).findByText("must be a public address")).toBeTruthy();
    const post = calls.find((c) => c.method === "POST")!;
    expect(post.body).toEqual({
      name: "Prod",
      enabled: true,
      triggers: { newIssue: true, regression: true, frequency: null },
      filters: { environment: "", minLevel: "" },
      cooldownMinutes: 30,
      targets: [{ type: "slack", url: "https://127.0.0.1/hook" }],
    });
  });

  it("sends a test for a saved rule with its target IDs and shows the results", async () => {
    const calls = mockApi({
      [`GET ${API}/rules`]: { body: { rules: [rule] } },
      [`GET ${API}/deliveries`]: { body: { deliveries: [] } },
      [`POST ${API}/test`]: { body: { results: [{ targetId: "t1", type: "slack", host: "hooks.slack.com", ok: false, error: "HTTP 404" }] } },
    });
    open(`/acme/web/errors/alerts?rule=${rule.id}`);
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Send test" }));
    expect(await within(dialog).findByText("Not delivered: HTTP 404")).toBeTruthy();
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({ ruleId: rule.id, name: rule.name, targets: [{ id: "t1", type: "slack" }] });
  });

  it("explains missing access without calling the API", async () => {
    const calls = mockApi({});
    open("/acme/web/errors/alerts", []);
    expect(await screen.findByText("No access to alerts")).toBeTruthy();
    expect(calls).toHaveLength(0);
  });
});
