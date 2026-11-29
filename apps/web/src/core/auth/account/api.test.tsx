// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { ApiReferencePage, routeMatches, type ApiRoute } from "./api";

const routes: ApiRoute[] = [
  { method: "GET", path: "/api/v1/orgs", module: "tenancy", scope: "user" },
  { method: "POST", path: "/api/v1/orgs/{org}/uptime/monitors", module: "uptime", permission: "uptime.monitors.manage", scope: "orgwide" },
];

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("API reference", () => {
  it("filters routes by module and text", () => {
    expect(routes.filter((r) => routeMatches(r, "", "monitors.manage")).map((r) => r.module)).toEqual(["uptime"]);
    expect(routes.filter((r) => routeMatches(r, "tenancy", "")).map((r) => r.path)).toEqual(["/api/v1/orgs"]);
    expect(routes.filter((r) => routeMatches(r, "", "post ")).length).toBe(1);
  });

  it("shows the routes from the server and the request reference", async () => {
    vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ routes, reference: "# Pulseward API reference", mcpUrl: "https://pw.example/mcp" }), { status: 200 }));
    render(
      <ToastProvider>
        <MemoryRouter>
          <ApiReferencePage />
        </MemoryRouter>
      </ToastProvider>,
    );
    expect(await screen.findByText("/api/v1/orgs/{org}/uptime/monitors")).toBeTruthy();
    expect(screen.getByDisplayValue("https://pw.example/mcp")).toBeTruthy();
    expect(screen.getByText(/# Pulseward API reference/)).toBeTruthy();
    await userEvent.setup().type(screen.getByPlaceholderText("Search path or permission"), "monitors");
    await waitFor(() => expect(screen.queryByText("/api/v1/orgs")).toBeNull());
  });
});
