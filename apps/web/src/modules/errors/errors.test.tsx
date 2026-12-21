// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { errors } from "./index";
import type { ErrorEvent, EventDetail, Issue, IssueDetail } from "./types";

// Pages load lazily; give the first render time when the whole suite runs in parallel.
configure({ asyncUtilTimeout: 5000 });

const API = "/api/v1/orgs/acme/errors";
type Call = { method: string; url: string; body?: unknown };

/** Answers fetch by path (query ignored) and records every call. */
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

function open(path: string, permissions: string[] = [], project: TenantContext["project"] = { id: "p1", slug: "web", name: "Web" }) {
  const tenant: TenantContext = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "viewer" },
    project,
    environment: "prod",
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
  return () => router.state.location.pathname + router.state.location.search;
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
  title: "TypeError: Cannot read properties of undefined",
  culprit: "app/checkout.ts in submit",
  type: "TypeError",
  level: "error",
  platform: "javascript",
  status: "unresolved",
  firstSeen: "2026-11-20T10:00:00Z",
  lastSeen: "2026-11-22T10:00:00Z",
  eventCount: 17,
  firstRelease: "1.0.0",
  lastRelease: "1.2.0",
  userCount: 0,
  assignee: null,
  statusDetails: {},
};

describe("org-wide", () => {
  it("lists issues of all projects without a filter, keyed by short ID", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", project: "api", number: 7 }], nextCursor: null } });
    open("/acme/errors/issues", [], null);
    expect(await screen.findByText("API-7")).toBeTruthy();
    expect(screen.getByText("WEB-42")).toBeTruthy();
    expect(calls.at(-1)!.url).toBe(`${API}/issues?env=prod&status=unresolved&sort=lastSeen&trend=24h`);
    expect(screen.getAllByRole("link").map((a) => a.getAttribute("href"))).toContain("/acme/errors/issues/API-7?env=prod");
  });

  it("redirects an issue number of the project-first model to its short ID", async () => {
    mockApi({ [`${API}/issues/WEB-42`]: { issue, environments: [], tags: [], hourly: [], daily: [], activity: [] } });
    const at = open("/acme/errors/issues/42?project=web&event=" + "b".repeat(32));
    await waitFor(() => expect(at()).toBe(`/acme/errors/issues/WEB-42?project=web&env=prod&event=${"b".repeat(32)}`));
  });
});

describe("issue list", () => {
  it("reads filters from the URL and writes changes back, keeping env", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    const at = open("/acme/errors/issues?env=prod&status=resolved&level=error&sort=events&q=boom");
    expect(await screen.findByText("WEB-42")).toBeTruthy();
    expect(calls.at(-1)!.url).toBe(`${API}/issues?project=web&env=prod&status=resolved&level=error&q=boom&sort=events&trend=24h`);
    expect((screen.getByRole("searchbox") as HTMLInputElement).value).toBe("boom");

    await userEvent.click(screen.getByRole("button", { name: "All" }));
    await waitFor(() => expect(at()).toBe("/acme/errors/issues?env=prod&status=all&level=error&sort=events&q=boom"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("status=all"));

    // Back to the default status drops the parameter.
    await userEvent.click(screen.getByRole("button", { name: "Unresolved" }));
    await waitFor(() => expect(at()).toBe("/acme/errors/issues?env=prod&level=error&sort=events&q=boom"));

    const search = screen.getByRole("searchbox");
    await userEvent.clear(search);
    await userEvent.type(search, "checkout");
    await waitFor(() => expect(at()).toBe("/acme/errors/issues?env=prod&level=error&sort=events&q=checkout"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("q=checkout"));
  });

  it("sorts on the server by column header, in both directions", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    const at = open("/acme/errors/issues");
    await screen.findByText("WEB-42");
    expect(screen.queryByRole("button", { name: "Level" })).toBeNull(); // not a server sort key
    await userEvent.click(screen.getByRole("button", { name: "Events" }));
    await waitFor(() => expect(at()).toBe("/acme/errors/issues?sort=events"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("sort=events"));
    await userEvent.click(screen.getByRole("button", { name: "Events" }));
    await waitFor(() => expect(at()).toBe("/acme/errors/issues?sort=events&order=asc"));
    await waitFor(() => expect(calls.at(-1)!.url).toContain("sort=events&order=asc"));
  });

  it("shows the total and, with status=all, a Status column", async () => {
    mockApi({ [`${API}/issues`]: { issues: [issue, { ...issue, id: "i2", number: 43, status: "resolved" }], nextCursor: null, total: 2 } });
    open("/acme/errors/issues?status=all");
    expect(await screen.findByText("2 issues match")).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: "Status" })).toBeTruthy();
    expect(within(screen.getByRole("table")).getByText("Resolved")).toBeTruthy();
    cleanup();
    mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: null, total: 10001 } });
    open("/acme/errors/issues");
    expect(await screen.findByText("More than 10,000 issues match")).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: "Status" })).toBeNull();
  });

  it("loads the next page with the cursor", async () => {
    const calls = mockApi({ [`${API}/issues`]: { issues: [issue], nextCursor: "c2" } });
    open("/acme/errors/issues");
    await userEvent.click(await screen.findByRole("button", { name: "Load more" }));
    await waitFor(() => expect(calls.at(-1)!.url).toBe(`${API}/issues?project=web&env=prod&status=unresolved&sort=lastSeen&trend=24h&cursor=c2`));
  });
});

const detail: IssueDetail = { issue, environments: [{ name: "prod", eventCount: 17, lastSeen: issue.lastSeen }], tags: [], hourly: [], daily: [], activity: [] };
const ev = (id: string): ErrorEvent => ({ eventId: id, timestamp: issue.lastSeen, receivedAt: issue.lastSeen, level: "error", message: `message ${id}` });
const id = (c: string) => c.repeat(32); // event IDs are 32 hex characters
const latest: EventDetail = { event: ev(id("c")), prevEventId: id("b"), nextEventId: null, position: 1, eventCount: 3 };
const middle: EventDetail = { event: ev(id("b")), prevEventId: id("a"), nextEventId: id("c"), position: 2, eventCount: 3 };

describe("issue detail", () => {
  const replies = {
    [`${API}/issues/WEB-42`]: detail,
    [`${API}/issues/WEB-42/events/latest`]: latest,
    [`${API}/issues/WEB-42/events/${id("b")}`]: middle,
    [`PATCH ${API}/issues/WEB-42`]: { issue: { ...issue, status: "resolved" } },
  };

  it("hides status actions and delete without permission", async () => {
    mockApi(replies);
    open("/acme/errors/issues/WEB-42");
    expect(await screen.findByText(issue.title)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Ignore" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  });

  it("offers resolve and ignore with errors.issues.manage, delete only with errors.settings.manage", async () => {
    const calls = mockApi(replies);
    open("/acme/errors/issues/WEB-42", ["errors.issues.manage"]);
    await userEvent.click(await screen.findByRole("button", { name: "Resolve" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /^Resolve in next release/ }));
    expect(screen.getByRole("button", { name: "Ignore" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
    await waitFor(() =>
      expect(calls.find((c) => c.method === "PATCH" && c.url === `${API}/issues/WEB-42?env=prod`)?.body).toEqual({ status: "resolved", statusDetails: { inNextRelease: true } }),
    );
  });

  it("shows the status condition, the activity and the event's trace", async () => {
    const trace = "ab".repeat(16);
    mockApi({
      ...replies,
      [`${API}/issues/WEB-42`]: {
        ...detail,
        issue: { ...issue, status: "ignored", statusDetails: { ignoreCount: 7 } },
        activity: [
          { kind: "ignored", user: { id: "u1", name: "Ann" }, data: { ignoreCount: 10 }, createdAt: issue.lastSeen },
          { kind: "regression", user: null, data: { release: "1.2" }, createdAt: issue.firstSeen },
        ],
      },
      [`${API}/issues/WEB-42/events/latest`]: { ...latest, event: { ...latest.event, contexts: { trace: { trace_id: trace } } } },
    });
    open("/acme/errors/issues/WEB-42", ["observe.overview.view"]);
    expect(await screen.findByText("until 7 more events")).toBeTruthy();
    expect(screen.getByText("Ignored until 10 more events")).toBeTruthy();
    expect(screen.getByText("by Ann")).toBeTruthy();
    expect(screen.getByText("A new event in release 1.2 reopened it.")).toBeTruthy();
    expect((await screen.findByRole("link", { name: trace })).getAttribute("href")).toBe(`/acme/observe/traces/${trace}?project=web&env=prod`);
  });

  it("shows external links, adds one, and names the suspect commits", async () => {
    const calls = mockApi({
      ...replies,
      [`${API}/issues/WEB-42`]: { ...detail, issue: { ...issue, links: [{ id: "l1", url: "https://linear.app/acme/issue/ENG-1", title: "ENG-1", createdAt: issue.lastSeen }] } },
      [`POST ${API}/issues/WEB-42/links`]: { link: { id: "l2", url: "https://x.example/2", title: "", createdAt: issue.lastSeen } },
      [`${API}/issues/WEB-42/events/latest`]: {
        ...latest,
        suspectCommits: { release: "1.2.0", suspect: true, total: 4, commits: [{ id: "abcdef1234567890", repository: "acme/web", message: "Break checkout", author: "Ann", timestamp: null, files: ["app/checkout.ts"] }] },
      },
    });
    open("/acme/errors/issues/WEB-42", ["errors.issues.manage"]);
    expect((await screen.findByRole("link", { name: /ENG-1/ })).getAttribute("href")).toBe("https://linear.app/acme/issue/ENG-1");
    expect(await screen.findByText("Suspect commits")).toBeTruthy();
    expect(screen.getByText("Break checkout")).toBeTruthy();
    expect(screen.getByText("app/checkout.ts")).toBeTruthy();
    await userEvent.type(screen.getByRole("textbox", { name: "Link" }), "https://x.example/2");
    await userEvent.click(screen.getByRole("button", { name: "Add link" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ url: "https://x.example/2", title: "" }));
  });

  it("links its counts to the issue's events and offers an inbound filter like it", async () => {
    mockApi(replies);
    open("/acme/errors/issues/WEB-42", ["errors.settings.manage"]);
    expect((await screen.findByRole("link", { name: "Filter like this" })).getAttribute("href")).toBe(
      `/acme/errors/filters?project=web&env=prod&message=${encodeURIComponent(`${issue.title}*`).replaceAll("%20", "+")}`,
    );
    expect(screen.getAllByRole("link").some((a) => a.getAttribute("href") === "/acme/errors/events?project=web&env=prod&issue=WEB-42")).toBe(true);
  });

  it("asks before deleting", async () => {
    const calls = mockApi(replies);
    open("/acme/errors/issues/WEB-42", ["errors.settings.manage"]);
    await userEvent.click(await screen.findByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
  });

  it("navigates events through the URL", async () => {
    const calls = mockApi(replies);
    const at = open("/acme/errors/issues/WEB-42?env=prod");
    expect(await screen.findByText(`message ${id("c")}`)).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "Events" });
    expect(within(nav).getByText("3 of 3")).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "Newer event" })).toHaveProperty("disabled", true);
    expect(within(nav).queryByRole("button", { name: "Latest" })).toBeNull();

    await userEvent.click(within(nav).getByRole("button", { name: "Older event" }));
    await waitFor(() => expect(at()).toBe(`/acme/errors/issues/WEB-42?env=prod&event=${id("b")}`));
    expect(await screen.findByText(`message ${id("b")}`)).toBeTruthy();
    expect(calls.at(-1)!.url).toBe(`${API}/issues/WEB-42/events/${id("b")}?env=prod`);
    expect(within(nav).getByText("2 of 3")).toBeTruthy();

    await userEvent.click(within(nav).getByRole("button", { name: "Latest" }));
    await waitFor(() => expect(at()).toBe("/acme/errors/issues/WEB-42?env=prod"));
    expect(await screen.findByText(`message ${id("c")}`)).toBeTruthy();
  });

  it("moves between events with [ and ], but not while typing or with a modifier", async () => {
    mockApi(replies);
    const at = open("/acme/errors/issues/WEB-42");
    expect(await screen.findByText(`message ${id("c")}`)).toBeTruthy();
    await userEvent.keyboard("]"); // no newer event
    await userEvent.keyboard("{Control>}[[{/Control}");
    expect(at()).toBe("/acme/errors/issues/WEB-42");
    await userEvent.keyboard("[[");
    await waitFor(() => expect(at()).toBe(`/acme/errors/issues/WEB-42?event=${id("b")}`));
    expect(await screen.findByText(`message ${id("b")}`)).toBeTruthy();

    const input = document.createElement("input");
    document.body.append(input);
    input.focus();
    await userEvent.keyboard("]");
    expect(at()).toBe(`/acme/errors/issues/WEB-42?event=${id("b")}`);
    input.remove();
    await userEvent.keyboard("]");
    await waitFor(() => expect(at()).toBe(`/acme/errors/issues/WEB-42?event=${id("c")}`));
  });

  it("switches events from the dropdown and loads more", async () => {
    const sum = (c: string, environment = "prod") => ({ eventId: id(c), timestamp: issue.lastSeen, level: "error", message: "m", environment, release: "1.2.0", user: null });
    const calls = mockApi({
      ...replies,
      [`${API}/issues/WEB-42/events`]: { events: [sum("c"), sum("b")], nextCursor: "next1" },
    });
    open(`/acme/errors/issues/WEB-42?event=${id("b")}`);
    expect(await screen.findByText(`message ${id("b")}`)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: `Event ${id("b").slice(0, 8)}, choose another event` }));
    const dialog = await screen.findByRole("dialog", { name: "Events of this issue" });
    const links = await within(dialog).findAllByRole("link");
    expect(links.map((l) => l.getAttribute("href"))).toEqual([`/acme/errors/issues/WEB-42?project=web&env=prod&event=${id("c")}`, `/acme/errors/issues/WEB-42?project=web&env=prod&event=${id("b")}`]);
    expect(within(links[0]!).getByText("Latest")).toBeTruthy();
    expect(links[1]!.getAttribute("aria-current")).toBe("true");
    await userEvent.click(within(dialog).getByRole("button", { name: "Show more" }));
    await waitFor(() => expect(calls.some((c) => c.url === `${API}/issues/WEB-42/events?env=prod&cursor=next1`)).toBe(true));
  });

  it("offers the event link, ID and raw JSON", async () => {
    mockApi(replies);
    const opened = vi.fn();
    vi.stubGlobal("open", opened);
    open("/acme/errors/issues/WEB-42");
    await userEvent.click(await screen.findByRole("button", { name: "More event actions" }));
    expect(await screen.findByRole("menuitem", { name: "Copy event link" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Copy event ID" })).toBeTruthy();
    await userEvent.click(screen.getByRole("menuitem", { name: "Raw JSON" }));
    expect(opened).toHaveBeenCalledWith(`${API}/issues/WEB-42/events/${id("c")}?env=prod`, "_blank", "noopener");
  });

  it("opens the event from the URL", async () => {
    const calls = mockApi(replies);
    open(`/acme/errors/issues/WEB-42?event=${id("b")}`);
    expect(await screen.findByText(`message ${id("b")}`)).toBeTruthy();
    expect(calls.some((c) => c.url.startsWith(`${API}/issues/WEB-42/events/${id("b")}`))).toBe(true);
  });

  it("shows the event facts as links (IP and user to their pages, the rest to matching issues), tags as chips, and a safe URL", async () => {
    const withClient: EventDetail = {
      ...latest,
      event: {
        ...latest.event,
        user: { id: "42", email: "a@example.com" },
        client: { ip: "203.0.113.9", country: "Austria", countryCode: "AT", city: "Vienna", browser: "Chrome 131", os: "iOS 18.1" },
        request: { url: "javascript:alert(1)" },
        tags: [["browser", "Chrome 131"], ["country", "AT"], ["os", "iOS 18.1"], ["user", "id:42"], ["url", "https://shop.example/cart"]],
      },
    };
    mockApi({ ...replies, [`${API}/issues/WEB-42/events/latest`]: withClient });
    open("/acme/errors/issues/WEB-42");
    const ip = await screen.findByRole("link", { name: "203.0.113.9" });
    expect(ip.getAttribute("href")).toBe("/acme/ip/203.0.113.9");
    expect(screen.getByRole("link", { name: "42" }).getAttribute("href")).toBe("/acme/user/42");
    expect(screen.getByRole("link", { name: "Vienna, Austria" }).getAttribute("href")).toBe("/acme/errors/issues?project=web&env=prod&status=all&q=country%3AAT");
    expect(screen.getByRole("link", { name: "Chrome 131" }).getAttribute("href")).toBe("/acme/errors/issues?project=web&env=prod&status=all&q=browser%3A%22Chrome+131%22");
    const chips = screen.getByRole("list", { name: "Tags of this event" });
    expect(within(chips).getByRole("link", { name: "os: iOS 18.1" }).getAttribute("href")).toBe("/acme/errors/issues?project=web&env=prod&status=all&q=os%3A%22iOS+18.1%22");
    expect(within(chips).getByRole("link", { name: "Open url in a new tab" }).getAttribute("href")).toBe("https://shop.example/cart");
    expect(within(chips).queryByRole("link", { name: "Open os in a new tab" })).toBeNull();
    expect(screen.getByRole("button", { name: "Copy IP address" })).toBeTruthy();
    // A non-http URL is shown and copyable, never a link.
    expect(screen.getAllByText("javascript:alert(1)").every((el) => !el.closest("a"))).toBe(true);
    expect(screen.getByRole("button", { name: /Copy for AI/ })).toBeTruthy();
  });

  it("never puts crafted URL values into API paths", async () => {
    const calls = mockApi(replies);
    open("/acme/errors/issues/WEB-42%2F..%2F..%2Fkeys", ["errors.issues.manage", "errors.settings.manage"]);
    expect(await screen.findByText("Issue not found")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
    expect(calls).toEqual([]);

    cleanup();
    const calls2 = mockApi(replies);
    open("/acme/errors/issues/WEB-42?event=..%2F..%2F..%2Fkeys");
    expect(await screen.findByText("Event not found")).toBeTruthy();
    // The comments, feedback and merged panels load after the issue; wait for all four requests.
    await waitFor(() =>
      expect(calls2.map((c) => c.url).sort()).toEqual([
        `${API}/issues/WEB-42/comments?env=prod`,
        `${API}/issues/WEB-42/feedback?env=prod`,
        `${API}/issues/WEB-42/fingerprints?env=prod`,
        `${API}/issues/WEB-42?env=prod`,
      ]),
    );
  });
});

describe("release page", () => {
  const detail = {
    releases: [{ project: "web", version: "shop@1.2.0", firstSeen: "2026-11-20T10:00:00Z", lastSeen: "2026-11-22T10:00:00Z", eventCount: 12, newIssues: 3, dateReleased: null, sessions: 30000, crashedSessions: 1 }],
    environments: [{ name: "production", eventCount: 12, lastSeen: "2026-11-22T10:00:00Z" }],
    daily: [{ t: "2026-11-22T00:00:00Z", count: 12 }],
    deploys: [{ id: "d1", project: "web", environment: "production", name: "Deploy 7", dateStarted: null, dateFinished: "2026-11-21T10:00:00Z" }],
    commits: [{ project: "web", id: "abc123def4567890", repository: "acme/shop", message: "Fix checkout\n\nDetails", author: "Ada", timestamp: null }],
  };

  it("shows the release with its new issues, counts linking to exactly those rows", async () => {
    const calls = mockApi({ [`${API}/releases/shop%401.2.0`]: detail, [`${API}/issues`]: { issues: [issue], nextCursor: null } });
    open("/acme/errors/releases/shop@1.2.0");
    expect(await screen.findByRole("heading", { name: "Release shop@1.2.0" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "New issues: 3" }).getAttribute("href")).toBe("/acme/errors/issues?project=web&env=prod&status=all&q=firstRelease%3Ashop%401.2.0&sort=firstSeen");
    expect(screen.getByRole("link", { name: "Events: 12" }).getAttribute("href")).toBe("/acme/errors/events?project=web&env=prod&release=shop%401.2.0");
    expect(screen.getByText("99.99%")).toBeTruthy(); // never rounded up to 100%
    expect(screen.getByText("1 of 30,000 crashed")).toBeTruthy();
    expect(await screen.findByText(issue.title)).toBeTruthy();
    expect(calls.some((c) => c.url.startsWith(`${API}/issues?`) && c.url.includes("q=firstRelease%3Ashop%401.2.0"))).toBe(true);
    // Source maps need errors.settings.manage in the project: not requested without it.
    expect(calls.some((c) => c.url.includes("/sourcemaps"))).toBe(false);
    expect(screen.getByRole("button", { name: "Copy release" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "production" }).getAttribute("href")).toBe("/acme/errors/events?project=web&env=production&release=shop%401.2.0");
    expect(screen.getByText("Fix checkout")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Copy for AI/ })).toBeTruthy();
  });

  it("lists source maps uploaded for the release where the user may see them", async () => {
    const bundle = { id: "b1", bundleId: "x", release: "shop@1.2.0", dist: "", size: 2048, files: 4, sourceMaps: 2, debugIds: 2, createdAt: "2026-11-22T10:00:00Z", lastUsedAt: "2026-11-22T10:00:00Z" };
    mockApi({
      [`${API}/releases/shop%401.2.0`]: detail,
      [`${API}/issues`]: { issues: [], nextCursor: null },
      "/api/v1/orgs/acme/projects/web/errors/sourcemaps": { bundles: [bundle, { ...bundle, id: "b2", release: "other" }], quota: 1, used: 0 },
    });
    open("/acme/errors/releases/shop@1.2.0", ["errors.settings.manage"]);
    expect(await screen.findByText(/4 files, 2 source maps/)).toBeTruthy();
    expect(screen.getAllByText(/files, .* source maps/)).toHaveLength(1);
  });

  it("links release versions in the release list to their page", async () => {
    mockApi({ [`${API}/releases`]: { releases: detail.releases } });
    open("/acme/errors/releases");
    const link = await screen.findByRole("link", { name: "shop@1.2.0" });
    expect(link.getAttribute("href")).toBe("/acme/errors/releases/shop%401.2.0?project=web&env=prod");
  });
});

describe("inbound filters page", () => {
  it("switches check-in monitor creation on, off by default", async () => {
    const base = "/api/v1/orgs/acme/projects/web/errors";
    const calls = mockApi({
      [`${base}/filters`]: { filters: { localhost: false, browserExtensions: true, legacyBrowsers: false, webCrawlers: true, errorMessages: [], releases: [] }, stats: [] },
      [`GET ${base}/crons`]: { createMonitors: false },
      [`PUT ${base}/crons`]: { createMonitors: true },
    });
    open("/acme/errors/filters", ["errors.settings.manage"]);
    const sw = await screen.findByRole("switch", { name: "Create Uptime monitors from Sentry Crons check-ins" });
    expect(sw.getAttribute("aria-checked")).toBe("false");
    await userEvent.click(sw);
    await waitFor(() => expect(calls.find((c) => c.method === "PUT" && c.url === `${base}/crons`)?.body).toEqual({ createMonitors: true }));
  });
});

describe("issue rules page", () => {
  const base = "/api/v1/orgs/acme/projects/web/errors";
  it("turns auto-resolve on with a number of days", async () => {
    const calls = mockApi({ [`${base}/auto-resolve`]: { days: 0 }, [`${base}/grouping`]: { rules: [] } });
    open("/acme/errors/rules", ["errors.settings.manage"]);
    await userEvent.click(await screen.findByRole("switch", { name: "Resolve inactive issues" }));
    const days = screen.getByLabelText(/Days without a new event/);
    await userEvent.clear(days);
    await userEvent.type(days, "30");
    await userEvent.click(screen.getAllByRole("button", { name: "Save" })[0]!);
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ days: 30 }));
  });

  it("adds, orders and saves grouping rules", async () => {
    const rule = { attribute: "type", pattern: "ApiError", fingerprint: ["{{ default }}", "{{ transaction }}"] };
    const calls = mockApi({ [`${base}/auto-resolve`]: { days: 0 }, [`${base}/grouping`]: { rules: [rule] } });
    open("/acme/errors/rules", ["errors.settings.manage"]);
    await userEvent.click(await screen.findByRole("button", { name: "Add rule" }));
    const added = within(screen.getByRole("listitem", { name: "Rule 2" }));
    await userEvent.type(added.getByLabelText(/^matches/), "*timed out*");
    await userEvent.type(added.getByLabelText(/^group by/), "timeouts{Enter}");
    await userEvent.click(screen.getByRole("button", { name: "Move rule 2 up" }));
    await userEvent.click(screen.getAllByRole("button", { name: "Save" })[1]!);
    await waitFor(() =>
      expect(calls.find((c) => c.method === "PUT")).toMatchObject({ url: `${base}/grouping`, body: { rules: [{ attribute: "message", pattern: "*timed out*", fingerprint: ["timeouts"] }, rule] } }),
    );
  });
});

describe("privacy page", () => {
  it("saves the project's fields to filter and masks", async () => {
    const path = "/api/v1/orgs/acme/projects/web/errors/redaction";
    const calls = mockApi({ [path]: { dropKeys: ["phone"], mask: [], storeIp: true } });
    open("/acme/errors/privacy", ["errors.settings.manage"]);
    await userEvent.type(await screen.findByLabelText("Fields to filter"), "address*{Enter}");
    await userEvent.click(screen.getByRole("checkbox", { name: /Email addresses/ }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")).toEqual({ method: "PUT", url: path, body: { dropKeys: ["phone", "address*"], mask: ["email"] } }));
  });
});
