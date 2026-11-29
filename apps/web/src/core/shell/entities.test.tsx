// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { Bug, ShieldCheck } from "lucide-react";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import type { ModuleDef } from "@/kernel/module";
import { IpPage, UserPage } from "./entities";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const mod = (id: string, label: string, viewPermission: string, icon = Bug): ModuleDef => ({
  id,
  label,
  description: "",
  icon,
  viewPermission,
  nav: [],
  routes: [],
  entities: {
    ip: { Section: ({ value }) => <p>{label} section for {value}</p>, markdown: async ({ value }) => `## ${label} on ${value}` },
    user: { Section: ({ value }) => <p>{label} user {value}</p> },
  },
});

function open(path: string, modules: ModuleDef[], permissions: string[]) {
  vi.stubGlobal("fetch", async (url: string) =>
    new Response(JSON.stringify(url.startsWith("/api/v1/geoip?ip=") ? { sources: [], location: { ip: "203.0.113.9", country: "Austria", city: "Vienna", asn: 64500, asOrg: "Example Net" } } : { sources: [] }), { status: 200 }),
  );
  const tenant: TenantContext = { org: { id: "o1", slug: "acme", name: "Acme", role: "viewer" }, project: null, environment: null, can: (p) => permissions.includes(p), refresh: () => {} };
  const router = createMemoryRouter(
    [
      { path: "/:org/ip/:ip", element: <IpPage modules={modules} /> },
      { path: "/:org/user/:user", element: <UserPage modules={modules} /> },
    ],
    { initialEntries: [path] },
  );
  render(
    <ToastProvider>
      <TenantCtx.Provider value={tenant}>
        <RouterProvider router={router} />
      </TenantCtx.Provider>
    </ToastProvider>,
  );
}

describe("entity pages", () => {
  const modules = [mod("errors", "Errors", "errors.overview.view"), mod("security", "Security", "security.overview.view", ShieldCheck)];

  it("renders the IP page with each visible module's section, in module order", async () => {
    open("/acme/ip/203.0.113.9", modules, ["errors.overview.view", "security.overview.view"]);
    expect(await screen.findByText("Errors section for 203.0.113.9")).toBeTruthy();
    expect(screen.getByText("Security section for 203.0.113.9")).toBeTruthy();
    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(headings.indexOf("Errors")).toBeLessThan(headings.indexOf("Security"));
    expect(await screen.findByText("Vienna, Austria")).toBeTruthy();
    expect(screen.getByText("Example Net (AS64500)")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy IP address" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Copy for AI/ })).toBeTruthy();
  });

  it("leaves out modules the user cannot see", async () => {
    open("/acme/ip/203.0.113.9", modules, ["security.overview.view"]);
    expect(await screen.findByText("Security section for 203.0.113.9")).toBeTruthy();
    expect(screen.queryByText(/Errors section/)).toBeNull();
  });

  it("rejects values that are not an IP", async () => {
    open("/acme/ip/..%2Fkeys", modules, ["errors.overview.view"]);
    expect(await screen.findByText("Not a valid IP address")).toBeTruthy();
    expect(screen.queryByText(/section/)).toBeNull();
  });

  it("renders the user page for an email", async () => {
    open("/acme/user/ann%40example.com", modules, ["errors.overview.view"]);
    expect(await screen.findByText("Errors user ann@example.com")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy email" })).toBeTruthy();
  });
});
