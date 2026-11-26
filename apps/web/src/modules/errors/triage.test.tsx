// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { errors } from "./index";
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
  const fb = { id: "f1", eventId: "a".repeat(32), name: "Ann", email: "ann@example.com", comments: "Checkout broke", url: "", source: "widget", createdAt: "2026-11-22T10:00:00Z", issueNumber: 42, issueTitle: "TypeError: boom", project: "web" };

  it("lists feedback with its issue and opens the event", async () => {
    mockApi({ [`${API}/feedback`]: { feedback: [fb, { ...fb, id: "f2", eventId: null, issueNumber: null, issueTitle: null, name: "", email: "", comments: "Nice" }], nextCursor: null } });
    openPage("/acme/errors/feedback");
    expect(await screen.findByText("Checkout broke")).toBeTruthy();
    expect(screen.getByText("Ann · ann@example.com")).toBeTruthy();
    expect(screen.getByText("WEB-42")).toBeTruthy();
    expect(screen.getByText("Anonymous")).toBeTruthy();
    expect(screen.getByRole("link", { name: /Checkout broke/ }).getAttribute("href")).toBe(`/acme/errors/issues/WEB-42?project=web&event=${"a".repeat(32)}`);
  });

  it("shows feedback on the issue", async () => {
    mockApi({ [`${API}/issues/WEB-42`]: { issue, environments: [], tags: [], hourly: [], daily: [], activity: [] }, [`${API}/issues/WEB-42/comments`]: { comments: [] }, [`${API}/issues/WEB-42/feedback`]: { feedback: [fb] } });
    openPage("/acme/errors/issues/WEB-42");
    expect(await screen.findByText("Checkout broke")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Show the event" })).toBeTruthy();
  });
});
