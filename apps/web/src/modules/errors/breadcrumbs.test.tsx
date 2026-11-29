// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BreadcrumbsPanel, RECENT_CRUMBS } from "./breadcrumbs";
import type { ErrorEvent } from "./types";

afterEach(cleanup);

const at = (s: number) => new Date(Date.UTC(2026, 0, 1, 12, 0, s)).toISOString();

function event(breadcrumbs: ErrorEvent["breadcrumbs"]): ErrorEvent {
  return {
    eventId: "e1",
    timestamp: at(59),
    receivedAt: at(59),
    level: "error",
    exceptions: [{ type: "Cause" }, { type: "TypeError", value: "x is undefined" }],
    breadcrumbs,
  };
}

const bodyRows = () => within(screen.getAllByRole("rowgroup")[1]!).getAllByRole("row");

describe("BreadcrumbsPanel", () => {
  it("lists oldest first and ends with the event itself", () => {
    render(
      <BreadcrumbsPanel
        event={event([
          { timestamp: at(3), category: "console", message: "third" },
          { timestamp: at(1), category: "navigation", message: "first" },
          { timestamp: at(2), category: "fetch", message: "second" },
        ])}
      />,
    );
    const rows = bodyRows().map((r) => r.textContent);
    expect(rows[0]).toContain("first");
    expect(rows[1]).toContain("second");
    expect(rows[2]).toContain("third");
    expect(rows[3]).toContain("This event");
    expect(rows[3]).toContain("TypeError: x is undefined");
  });

  it("shows the recent rows first, the rest on request", async () => {
    const crumbs = Array.from({ length: RECENT_CRUMBS + 5 }, (_, i) => ({ timestamp: at(i), category: "console", message: `m${i}` }));
    render(<BreadcrumbsPanel event={event(crumbs)} />);
    expect(screen.queryByText("m0")).toBeNull();
    expect(screen.getByText("m5")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Show 5 earlier" }));
    expect(screen.getByText("m0")).toBeTruthy();
    expect(bodyRows()).toHaveLength(RECENT_CRUMBS + 6);
  });

  it("filters by category", async () => {
    render(
      <BreadcrumbsPanel
        event={event([
          { timestamp: at(1), category: "navigation", message: "nav" },
          { timestamp: at(2), category: "console", message: "log" },
        ])}
      />,
    );
    await userEvent.click(screen.getByRole("combobox", { name: "Categories" }));
    await userEvent.click(await screen.findByRole("option", { name: "console" }));
    expect(screen.queryByText("nav")).toBeNull();
    expect(screen.getByText("log")).toBeTruthy();
    expect(screen.getByText("This event")).toBeTruthy();
  });

  it("has no filter with one category, and expands data as key/value pairs", async () => {
    render(<BreadcrumbsPanel event={event([{ timestamp: at(1), category: "fetch", data: { url: "/api", status_code: 500, nested: { a: 1 } } }])} />);
    expect(screen.queryByRole("combobox", { name: "Categories" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Show details" }));
    expect(screen.getByText("/api")).toBeTruthy();
    expect(screen.getByText("500")).toBeTruthy();
    expect(screen.getByText('{"a":1}')).toBeTruthy();
  });
});
