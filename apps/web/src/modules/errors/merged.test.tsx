// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { MergedPanel } from "./merged";
import type { Issue } from "./types";

configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/errors/issues";
const fp = (c: string) => c.repeat(64);

const issue: Issue = {
  id: "i1",
  number: 42,
  shortId: "WEB-42",
  url: "/acme/errors/issues/WEB-42",
  project: "web",
  title: "TypeError: boom",
  culprit: "",
  type: "TypeError",
  level: "error",
  platform: "javascript",
  status: "unresolved",
  firstSeen: "2026-11-20T10:00:00Z",
  lastSeen: "2026-11-22T10:00:00Z",
  eventCount: 5,
  firstRelease: "",
  lastRelease: "",
  userCount: 2,
  assignee: null,
  statusDetails: {},
};

const fingerprints = {
  fingerprints: [
    { id: fp("a"), primary: true, events: 3, title: "TypeError: boom", lastSeen: "2026-11-22T10:00:00Z" },
    { id: fp("b"), primary: false, events: 2, title: "TypeError: other", lastSeen: "2026-11-21T10:00:00Z" },
    { id: fp("c"), primary: false, events: 0, title: "", lastSeen: null },
  ],
  unattributed: 1,
};

function mockApi(replies: Record<string, unknown>) {
  const calls: { method: string; url: string; body?: unknown }[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const body = replies[`${method} ${url.split("?")[0]}`];
    if (body === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "Not found" } }), { status: 404 });
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

function openPanel(permissions: string[]) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "member" },
    project: null,
    environment: null,
    can: (p) => permissions.includes(p),
    refresh: () => {},
  };
  const router = createMemoryRouter(
    [
      { path: "/acme/errors/issues/WEB-42", element: <MergedPanel issue={issue} /> },
      { path: "/acme/errors/issues/:id", element: <p>new issue page</p> },
    ],
    { initialEntries: ["/acme/errors/issues/WEB-42"] },
  );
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

describe("merged panel", () => {
  it("unmerges the selected fingerprints and opens the new issue", async () => {
    const calls = mockApi({ [`GET ${API}/WEB-42/fingerprints`]: fingerprints, [`POST ${API}/WEB-42/unmerge`]: { issue: { ...issue, number: 43 } } });
    openPanel(["errors.issues.manage"]);
    expect(await screen.findByText("TypeError: other")).toBeTruthy();
    expect(screen.getByText(/1 event was merged before/)).toBeTruthy();
    const boxes = screen.getAllByRole("checkbox"); // the aliases only, the own fingerprint stays
    expect(boxes).toHaveLength(2);
    expect(boxes[1]!.hasAttribute("data-disabled")).toBe(true); // no stored events
    expect(screen.getByText("0 of 2 selected")).toBeTruthy();
    await userEvent.click(boxes[0]!);
    expect(screen.getByText("1 of 2 selected")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Unmerge" }));
    await userEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Unmerge" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ fingerprints: [fp("b")] }));
    expect(await screen.findByText("new issue page")).toBeTruthy();
  });

  it("only lists the fingerprints without the manage permission", async () => {
    mockApi({ [`GET ${API}/WEB-42/fingerprints`]: fingerprints });
    openPanel([]);
    expect(await screen.findByText("TypeError: other")).toBeTruthy();
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Unmerge" })).toBeNull();
  });

  it("hides itself while the issue has only its own fingerprint", async () => {
    const calls = mockApi({ [`GET ${API}/WEB-42/fingerprints`]: { fingerprints: fingerprints.fingerprints.slice(0, 1), unattributed: 0 } });
    openPanel(["errors.issues.manage"]);
    await waitFor(() => expect(calls).toHaveLength(1));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByText("Merged")).toBeNull();
  });
});
