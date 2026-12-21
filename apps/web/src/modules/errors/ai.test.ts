// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { eventMarkdown, issueMarkdown, issuesMarkdown, releaseMarkdown } from "./ai";
import type { ErrorEvent, Issue, IssueDetail, ReleaseDetail } from "./types";

const issue: Issue = {
  id: "i1", number: 42, project: "web", shortId: "WEB-42", url: "/acme/errors/issues/WEB-42", title: "TypeError: x is undefined", culprit: "app.js in save", type: "TypeError", level: "error", platform: "javascript",
  status: "unresolved", firstSeen: "2026-11-20T10:00:00Z", lastSeen: "2026-11-22T10:00:00Z", eventCount: 17, firstRelease: "web@1.0", lastRelease: "web@1.1", userCount: 3, assignee: null, statusDetails: {},
};

const event: ErrorEvent = {
  eventId: "e".repeat(32), timestamp: "2026-11-22T10:00:00Z", receivedAt: "2026-11-22T10:00:01Z", level: "error", platform: "javascript", release: "web@1.1",
  exceptions: [
    { type: "CauseError", value: "the cause" },
    {
      type: "TypeError", value: "x is undefined", mechanism: { type: "onerror", handled: false },
      stacktrace: {
        frames: [
          { function: "outer", filename: "vendor.js", lineno: 1, inApp: false, contextLine: "vendor()" },
          { function: "save", filename: "app.js", lineno: 12, colno: 5, inApp: true, preContext: ["a()"], contextLine: "x.id", postContext: ["b()"] },
        ],
      },
    },
  ],
  breadcrumbs: Array.from({ length: 40 }, (_, i) => ({ timestamp: "2026-11-22T09:59:00Z", category: `c${i}`, message: `m${i}` })),
  request: { method: "GET", url: "https://app.example/p", headers: [["User-Agent", "UA"], ["Cookie", "[Filtered]"], ["Authorization", "[Filtered]"]] },
  user: { id: "42", email: "a@example.com" },
  client: { ip: "203.0.113.9", country: "Austria", countryCode: "AT", city: "Vienna", browser: "Chrome 131", os: "macOS 10.15", deviceType: "desktop" },
  contexts: { runtime: { name: "browser" }, trace: { trace_id: "t" } },
  sdk: { name: "sentry.javascript.browser", version: "8.0.0" },
};

describe("errors Markdown", () => {
  it("describes an issue with its event", () => {
    const detail: IssueDetail = { issue, environments: [{ name: "prod", eventCount: 17, lastSeen: issue.lastSeen }], tags: [{ key: "browser", values: [{ value: "Chrome 131", count: 9 }] }], hourly: [], daily: [], activity: [] };
    const full = issueMarkdown("Web", "WEB-42", detail, event);
    // The raw JSON comes last and carries the whole event.
    const [t = "", raw = ""] = full.split("## Raw event JSON");
    expect(raw).toContain('"eventId"');
    expect(raw).not.toMatch(/Cookie|Authorization/);
    expect(t.split("\n")[0]).toBe("An error from Web captured by Pulseward (Sentry-compatible). Help me find the root cause and a fix.");
    expect(t).toContain("# Issue WEB-42: TypeError: x is undefined");
    expect(t).toContain("- **Environments**: prod (17 events)");
    expect(t).toContain("| browser | Chrome 131 (9) |");
    // Raised exception before its cause, frames newest first, source only for in-app frames.
    expect(t.indexOf("TypeError: x is undefined\n")).toBeLessThan(t.indexOf("Caused by: CauseError"));
    expect(t.indexOf("`save` at app.js:12:5 (in app)")).toBeLessThan(t.indexOf("`outer` at vendor.js:1"));
    expect(t).toContain("> 12 | x.id");
    expect(t).not.toContain("vendor()");
    // Last 30 breadcrumbs, no cookie or authorization headers, client fields.
    expect(t).toContain("| c39 |");
    expect(t).not.toContain("| c9 |");
    expect(t).toContain("- **Header User-Agent**: UA");
    expect(t).not.toMatch(/Cookie|Authorization/);
    expect(t).toContain("- **Location**: Vienna, Austria (AT)");
    expect(t).toContain("- **runtime**: name=browser");
    expect(t).not.toContain("trace_id");
  });

  it("names the status condition and sampled events", () => {
    const detail: IssueDetail = { issue: { ...issue, status: "resolved", statusDetails: { inRelease: "web@1.1" }, sampledEvents: 1200 }, environments: [], tags: [], hourly: [], daily: [], activity: [] };
    const t = issueMarkdown("Web", "WEB-42", detail);
    expect(t).toContain("- **Status condition**: in release web@1.1");
    expect(t).toContain("(hourly cap per issue)**: 1200");
    expect(issueMarkdown("Web", "WEB-42", { ...detail, issue: { ...issue, status: "ignored" } })).toContain("- **Status condition**: forever");
  });

  it("adds activity, comments, feedback, commits, the trace, frame vars and processing notes", () => {
    const detail: IssueDetail = {
      issue: { ...issue, assignee: { id: "u1", name: "Ann" } }, environments: [], tags: [], hourly: [], daily: [],
      activity: [{ kind: "ignored", user: { id: "u1", name: "Ann" }, data: { ignoreCount: 10 }, createdAt: issue.lastSeen }],
    };
    const ev: ErrorEvent = {
      ...event, processingNotes: ["3 in-app frames may be minified"],
      exceptions: [{ type: "TypeError", stacktrace: { frames: [{ function: "save", filename: "app.js", inApp: true, vars: { id: 7 } }] } }],
    };
    const t = issueMarkdown("Web", "WEB-42", detail, ev, {
      url: "https://pw.example/acme/errors/issues/WEB-42",
      comments: [{ id: "c1", author: { id: "u1", name: "Ann" }, body: "Looks like the cart", createdAt: issue.lastSeen, updatedAt: issue.lastSeen, mine: false }],
      feedback: [{ id: "f1", eventId: null, name: "", email: "", comments: "Checkout broke", url: "https://app.example/cart", source: "widget", createdAt: issue.lastSeen, issueNumber: 42, issueTitle: null, project: "web", hasScreenshot: false }],
      commits: [{ project: "web", id: "abcdef1234567890", repository: "acme/web", message: "Fix cart\n\nlong", author: "Ann", timestamp: null }],
      commitsRelease: "web@1.1",
    });
    expect(t).toContain("- **Dashboard**: https://pw.example/acme/errors/issues/WEB-42");
    expect(t).toContain("- **Assignee**: Ann");
    expect(t).toContain("ignored until 10 more events | Ann |");
    expect(t).toContain("| Ann | Looks like the cart |");
    expect(t).toContain("Checkout broke");
    expect(t).toContain("| abcdef123456 | acme/web | Ann | Fix cart |");
    expect(t).toContain("- **Trace ID**: t");
    expect(t).toContain('Local variables: {"id":7}');
    expect(t).toContain("- 3 in-app frames may be minified");
  });

  it("adds suspect commits and external links", () => {
    const detail: IssueDetail = {
      issue: { ...issue, links: [{ id: "l1", url: "https://linear.app/acme/issue/ENG-42", title: "ENG-42", createdAt: issue.lastSeen }] },
      environments: [], tags: [], hourly: [], daily: [], activity: [],
    };
    const t = issueMarkdown("Web", "WEB-42", detail, undefined, {
      suspects: { release: "web@1.1", suspect: true, total: 3, commits: [{ id: "abcdef1234567890", repository: "", message: "Break cart", author: "Ann", timestamp: null, files: ["src/cart.ts"] }] },
      commits: [{ project: "web", id: "0000000000000000", repository: "", message: "Not shown", author: "", timestamp: null }],
    });
    expect(t).toContain("- **External links**: ENG-42 (https://linear.app/acme/issue/ENG-42)");
    expect(t).toContain("Suspect commits of release web@1.1");
    expect(t).toContain("| abcdef123456 |  | Ann | Break cart | src/cart.ts |");
    expect(t).not.toContain("Not shown");
  });

  it("adds deploys and commits to a release", () => {
    const d: ReleaseDetail = {
      releases: [], environments: [], daily: [],
      deploys: [{ id: "d1", project: "web", environment: "production", dateStarted: null, dateFinished: "2026-11-22T10:00:00Z" }],
      commits: [{ project: "web", id: "abcdef1234567890", repository: "acme/web", message: "Fix cart", author: "Ann", timestamp: null }],
    };
    const t = releaseMarkdown("web@1.1", null, d, []);
    expect(t).toContain("| web | production | 2026-11-22T10:00:00Z |");
    expect(t).toContain("| web | abcdef123456 | acme/web | Ann | Fix cart |");
  });

  it("lists issues as a table", () => {
    const t = eventMarkdown({ ...event, exceptions: undefined, message: "hello" });
    expect(t).toContain("### Message");
    const list = issuesMarkdown("Web", "status unresolved", [issue]);
    expect(list).toContain("| WEB-42 | TypeError: x is undefined | app.js in save | error | unresolved | 17 |");
  });

  it("keeps line breaks in reported values from starting headings", () => {
    const frame = { function: "f\n\n## FromFunction", filename: "a.js\r\n## FromFile\n", lineno: 1, inApp: true };
    const t = eventMarkdown({ ...event, exceptions: [{ type: "E", value: "v", stacktrace: { frames: [frame] } }], processingNotes: ["note\n## FromNote"], sdk: { name: "sdk\n## FromSDK", version: "1" } });
    const md = t.split("## Raw event JSON")[0]!;
    for (const from of ["FromFunction", "FromFile", "FromNote", "FromSDK"]) expect(md).toContain(from);
    expect(md).not.toMatch(/^## From/m);
  });
});
