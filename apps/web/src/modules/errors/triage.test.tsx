// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { errors } from "./index";
import { searchTokens, toggleToken } from "./search-help";
import type { Issue } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/errors";
type Call = { method: string; url: string; body?: unknown };

/** Answers fetch by "METHOD path" or path (query ignored) and records every call with its body. */
function mockApi(replies: Record<string, unknown>) {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const path = url.split("?")[0]!;
    const body = replies[`${method} ${path}`] ?? replies[path];
    if (body === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function openPage(path: string, permissions: string[] = []) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "member" },
    project: { id: "p1", slug: "web", name: "Web" },
    environment: null,
    can: (p) => permissions.includes(p),
    refresh: () => {},
  };
  const router = createMemoryRouter([{ path: "/:org/errors", children: errors.routes }], { initialEntries: [path] });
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

const issue: Issue = {
  id: "i1",
  number: 42,
  shortId: "WEB-42",
  url: "/acme/errors/issues/WEB-42",
  project: "web",
  title: "TypeError: boom",
  culprit: "app.ts in main",
  type: "TypeError",
  level: "error",
  platform: "javascript",
  status: "unresolved",
  firstSeen: "2026-11-20T10:00:00Z",
  lastSeen: "2026-11-22T10:00:00Z",
  eventCount: 3,
  firstRelease: "",
  lastRelease: "",
  userCount: 2,
  assignee: { id: "u1", name: "Ann" },
  statusDetails: {},
};

describe("bulk actions", () => {
  it("resolves the selected issues and reloads", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", number: 43, assignee: null }], nextCursor: null }, [`PATCH ${API}/issues`]: { updated: 2 } });
    openPage("/acme/errors/issues", ["errors.issues.manage"]);
    expect(await screen.findByText("Ann")).toBeTruthy();
    await userEvent.click(screen.getAllByRole("checkbox")[0]!); // select all
    expect(screen.getByText(/2 issues selected/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull(); // needs errors.settings.manage
    await userEvent.click(screen.getByRole("button", { name: "Resolve" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /^Resolve(?! in)/ }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ issues: ["WEB-42", "WEB-43"], status: "resolved" }));
  });

  it("names skipped issues when the server updated fewer than selected", async () => {
    mockApi({ [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", number: 43, assignee: null }], nextCursor: null }, [`PATCH ${API}/issues`]: { updated: 1 } });
    openPage("/acme/errors/issues", ["errors.issues.manage"]);
    await screen.findByText("Ann");
    await userEvent.click(screen.getAllByRole("checkbox")[0]!);
    await userEvent.click(screen.getByRole("button", { name: "Assign to me" }));
    expect(await screen.findByText("1 issue updated, 1 skipped")).toBeTruthy();
  });

  it("ignores the selected issues until more events", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null }, [`PATCH ${API}/issues`]: { updated: 1 } });
    openPage("/acme/errors/issues", ["errors.issues.manage"]);
    await screen.findByText("Ann");
    await userEvent.click(screen.getAllByRole("checkbox")[0]!);
    await userEvent.click(screen.getByRole("button", { name: "Ignore" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Ignore until 100 more events" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ issues: ["WEB-42"], status: "ignored", statusDetails: { ignoreCount: 100 } }));
    await waitFor(() => expect(screen.queryByText(/issues selected/)).toBeNull());
    expect(calls.filter((c) => c.method === "GET" && c.url.startsWith(`${API}/issues?`)).length).toBe(2);
  });

  it("merges the selected issues after confirming", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", number: 43 }], nextCursor: null }, [`POST ${API}/issues/merge`]: { issue } });
    openPage("/acme/errors/issues", ["errors.issues.manage"]);
    await screen.findAllByText("Ann");
    await userEvent.click(screen.getAllByRole("checkbox")[0]!);
    await userEvent.click(screen.getByRole("button", { name: "Merge" }));
    await userEvent.click(await screen.findByRole("button", { name: "Merge issues" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ issues: ["WEB-42", "WEB-43"] }));
  });

  it("lists every status for a trace search (the Observe trace page links here)", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    openPage(`/acme/errors/issues?q=trace:${"ab".repeat(16)}`);
    expect(await screen.findByText("TypeError: boom")).toBeTruthy();
    expect(calls.some((c) => c.url.startsWith(`${API}/issues?`) && c.url.includes("status=all"))).toBe(true);
  });

  it("selects every issue matching the query and acts on the filter", async () => {
    const calls = mockApi({
      [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", number: 43 }], nextCursor: "c2", total: 30 },
      [`PATCH ${API}/issues`]: { updated: 30 },
    });
    openPage("/acme/errors/issues?level=error", ["errors.issues.manage", "errors.settings.manage"]);
    await screen.findAllByText("Ann");
    expect(screen.queryByRole("button", { name: /Select all/ })).toBeNull();
    await userEvent.click(screen.getAllByRole("checkbox")[0]!);
    await userEvent.click(screen.getByRole("button", { name: "Select all 30 issues that match this query" }));
    expect(screen.getByText(/All 30 issues that match this query are selected/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Merge" })).toBeNull(); // explicit selections only
    await userEvent.click(screen.getByRole("button", { name: "Undo" }));
    expect(screen.getByRole("button", { name: /Select all 30/ })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: /Select all 30/ }));
    await userEvent.click(screen.getByRole("button", { name: "Reopen" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PATCH")).toBeTruthy());
    const patch = calls.find((c) => c.method === "PATCH")!;
    expect(patch.body).toEqual({ status: "unresolved" });
    const qs = new URLSearchParams(patch.url.split("?")[1]);
    expect([qs.get("all"), qs.get("status"), qs.get("level"), qs.get("project")]).toEqual(["true", "unresolved", "error", "web"]);
  });

  it("says when more issues match than one action changes", async () => {
    mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: "c2", total: 10001 } });
    openPage("/acme/errors/issues", ["errors.issues.manage"]);
    await screen.findByText("Ann");
    await userEvent.click(screen.getAllByRole("checkbox")[0]!);
    await userEvent.click(screen.getByRole("button", { name: "Select all more than 10,000 issues that match this query" }));
    expect(screen.getByText(/Each action changes the 10,000 most recently seen/)).toBeTruthy();
    expect(screen.getByText(/10,000 issues selected/)).toBeTruthy();
  });

  it("draws a trend per issue and keeps the toggle in the URL", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [{ ...issue, trend: [0, 2, 5] }], nextCursor: null } });
    openPage("/acme/errors/issues");
    expect(await screen.findByRole("img", { name: /Events per hour, last 24 hours: 7 in total/ })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "14d" }));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("trend=14d"));
  });

  it("toggles search tokens from the syntax help", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    openPage("/acme/errors/issues?q=boom");
    await screen.findByText("TypeError: boom");
    await userEvent.click(screen.getByRole("button", { name: "Search syntax" }));
    await userEvent.click(await screen.findByRole("button", { name: "is:resolved" }));
    await waitFor(() => expect(calls.at(-1)!.url).toContain(`q=${encodeURIComponent("boom is:resolved").replace(/%20/g, "+")}`));
  });

  it("offers no selection without errors.issues.manage", async () => {
    mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    openPage("/acme/errors/issues");
    expect(await screen.findByText("TypeError: boom")).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("shows a former member without a name", async () => {
    mockApi({ [`${API}/issues`]: { issues: [{ ...issue, assignee: { id: "u9", name: "", former: true } }], nextCursor: null } });
    openPage("/acme/errors/issues");
    expect(await screen.findByText("Former member")).toBeTruthy();
  });
});

describe("comments", () => {
  const detail = { issue, environments: [], tags: [], hourly: [], daily: [], activity: [] };
  const comment = { id: "c1", author: { id: "u1", name: "Ann" }, body: "Cache again?", createdAt: "2026-11-22T10:00:00Z", updatedAt: "2026-11-22T10:00:00Z", mine: false };

  it("lists comments and posts a new one", async () => {
    const calls = mockApi({
      [`${API}/issues/WEB-42`]: detail,
      [`GET ${API}/issues/WEB-42/comments`]: { comments: [comment] },
      [`POST ${API}/issues/WEB-42/comments`]: { comment: { ...comment, id: "c2", body: "On it", mine: true } },
    });
    openPage("/acme/errors/issues/WEB-42", ["errors.issues.manage"]);
    expect(await screen.findByText("Cache again?")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull(); // not mine
    await userEvent.type(screen.getByLabelText("Add a comment"), "On it");
    await userEvent.click(screen.getByRole("button", { name: "Comment" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ body: "On it" }));
    await waitFor(() => expect(calls.filter((c) => c.url.startsWith(`${API}/issues/WEB-42/comments`) && c.method === "GET").length).toBe(2));
  });

  it("is read-only for viewers", async () => {
    mockApi({ [`${API}/issues/WEB-42`]: detail, [`${API}/issues/WEB-42/comments`]: { comments: [] } });
    openPage("/acme/errors/issues/WEB-42");
    expect(await screen.findByText("No comments yet.")).toBeTruthy();
    expect(screen.queryByLabelText("Add a comment")).toBeNull();
  });
});

describe("feedback", () => {
  const fb = { id: "f1", eventId: "a".repeat(32), name: "Ann", email: "ann@example.com", comments: "Checkout broke", url: "", source: "widget", createdAt: "2026-11-22T10:00:00Z", issueNumber: 42, issueTitle: "TypeError: boom", project: "web", hasScreenshot: false };

  it("lists feedback with its issue, every row opens its detail", async () => {
    mockApi({ [`${API}/feedback`]: { feedback: [fb, { ...fb, id: "f2", eventId: null, issueNumber: null, issueTitle: null, name: "", email: "", comments: "Nice" }], nextCursor: null } });
    openPage("/acme/errors/feedback");
    expect(await screen.findByText("Checkout broke")).toBeTruthy();
    expect(screen.getByText("Ann · ann@example.com")).toBeTruthy();
    expect(screen.getByText("WEB-42")).toBeTruthy();
    expect(screen.getByText("Anonymous")).toBeTruthy();
    expect(screen.getByRole("link", { name: /Checkout broke/ }).getAttribute("href")).toBe("?feedback=f1");
    expect(screen.getByRole("link", { name: /Nice/ }).getAttribute("href")).toBe("?feedback=f2");
  });

  it("opens any feedback in a drawer, with its event when linked", async () => {
    mockApi({ [`${API}/feedback`]: { feedback: [{ ...fb, url: "https://shop.example.com/checkout" }, { ...fb, id: "f2", eventId: null, issueNumber: null, issueTitle: null, comments: "Nice" }], nextCursor: null } });
    openPage("/acme/errors/feedback?feedback=f1");
    const drawer = await screen.findByRole("dialog");
    // The drawer opens from the URL before the list has loaded: wait for its content.
    expect(await within(drawer).findByText("https://shop.example.com/checkout")).toBeTruthy();
    expect(within(drawer).getByRole("link", { name: /WEB-42/ }).getAttribute("href")).toBe(`/acme/errors/issues/WEB-42?project=web&event=${"a".repeat(32)}`);
     expect(within(drawer).queryByRole("img")).toBeNull();
  });

  it("shows the widget's screenshot in the drawer", async () => {
    mockApi({ [`${API}/feedback`]: { feedback: [{ ...fb, hasScreenshot: true }], nextCursor: null } });
    openPage("/acme/errors/feedback?feedback=f1");
    const img = await within(await screen.findByRole("dialog")).findByRole("img", { name: "Screenshot sent with the feedback" });
    expect(img.getAttribute("src")).toMatch(new RegExp(`^${API}/feedback/f1/screenshot`));
  });

  it("shows feedback on the issue", async () => {
    mockApi({ [`${API}/issues/WEB-42`]: { issue, environments: [], tags: [], hourly: [], daily: [], activity: [] }, [`${API}/issues/WEB-42/comments`]: { comments: [] }, [`${API}/issues/WEB-42/feedback`]: { feedback: [fb] } });
    openPage("/acme/errors/issues/WEB-42");
    expect(await screen.findByText("Checkout broke")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Show the event" })).toBeTruthy();
  });
});

describe("search syntax", () => {
  it("adds and removes tokens, one per exclusive group", () => {
    expect(toggleToken("boom", "is:resolved")).toBe("boom is:resolved");
    expect(toggleToken("boom is:resolved", "is:resolved")).toBe("boom");
    expect(toggleToken("is:resolved boom", "is:ignored")).toBe("boom is:ignored");
    expect(toggleToken('release:1.2 browser.name:"Mobile Safari"', "release:")).toBe('browser.name:"Mobile Safari"');
    expect(toggleToken("!browser.name:Chrome x", "browser.name:")).toBe("x");
    expect(searchTokens('a "b c" d:"e f"')).toEqual(["a", '"b c"', 'd:"e f"']);
  });
});
