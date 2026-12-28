// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import type { ModuleDef } from "@/kernel/module";
import { FinishSetup, FinishSetupProjects, useFinishSetup } from "./finish-setup";

configure({ asyncUtilTimeout: 5000 });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const tenant = (canIn: (project: string, perm: string) => boolean) =>
  ({
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: { id: "p1", slug: "web", name: "Web" },
    environment: null,
    can: () => true,
    canIn,
    projects: [{ id: "p1", slug: "web", name: "Web" }],
    refresh: () => {},
  }) as unknown as TenantContext;

function product(id: string, setUp: boolean, hasAlert: boolean, created: string[][]) {
  return {
    id,
    label: id[0]!.toUpperCase() + id.slice(1),
    nav: [{ label: "Connect", path: "connect" }],
    summary: async () => ({ items: [], setUp }),
    alerts: {
      permission: `${id}.settings.manage`,
      recommended: `${id} rule`,
      has: async () => hasAlert,
      create: async (_org: string, _project: string, channels: string[]) => void created.push([id, ...channels]),
    },
  } as unknown as ModuleDef;
}

function renderSetup(products: ModuleDef[], canIn: (project: string, perm: string) => boolean = () => true, channels = [{ id: "c1", name: "#ops", type: "slack", enabled: true }]) {
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ channels }), { status: 200, headers: { "Content-Type": "application/json" } }));
  render(
    <MemoryRouter>
      <TenantCtx.Provider value={tenant(canIn)}>
        <Setup products={products} />
      </TenantCtx.Provider>
    </MemoryRouter>,
  );
}

function Setup({ products }: { products: ModuleDef[] }) {
  return <FinishSetup products={products} project={{ slug: "web", name: "Web" }} s={useFinishSetup(products, "web")} />;
}

describe("FinishSetup", () => {
  it("lists the open steps and creates the missing recommended alerts for the only channel", async () => {
    const user = userEvent.setup();
    const created: string[][] = [];
    renderSetup([product("errors", false, false, created), product("uptime", true, true, created)]);
    expect(await screen.findByText("Errors: data arriving or the app connected")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open its setup" }).getAttribute("href")).toBe("/acme/errors/connect?project=web");
    expect(screen.getByText("Recommended: errors rule")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: /Create the recommended alerts \(Errors\)/ }));
    await waitFor(() => expect(created).toEqual([["errors", "c1"]]));
  });

  it("leaves out the alert step where the user cannot configure alerts, and says when all is done", async () => {
    renderSetup([product("errors", true, true, []), product("security", true, false, [])], (_p, perm) => perm !== "security.settings.manage");
    expect(await screen.findByText("Everything is set up for Web.")).toBeTruthy();
    expect(screen.queryByText(/Security: an alert rule/)).toBeNull();
  });

  it("asks for a channel first", async () => {
    renderSetup([product("errors", true, false, [])], undefined, []);
    expect(await screen.findByRole("link", { name: "Add a channel" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Create the recommended alerts/ })).toBeNull();
  });

  it("does not count a disabled channel, which delivers nothing", async () => {
    renderSetup([product("errors", true, false, [])], undefined, [{ id: "c1", name: "#ops", type: "slack", enabled: false }]);
    expect(await screen.findByRole("link", { name: "Add a channel" })).toBeTruthy();
  });
});

it("counts no steps for products a project disables", async () => {
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ channels: [{ id: "c1", name: "#ops", type: "slack", enabled: true }] }), { status: 200, headers: { "Content-Type": "application/json" } }));
  const projects = [{ id: "p1", slug: "web", name: "Web", disabledModules: ["observe", "security"] }, { id: "p2", slug: "api", name: "Api" }];
  render(
    <MemoryRouter>
      <TenantCtx.Provider value={{ ...tenant(() => true), project: null, projects }}>
        <FinishSetupProjects products={[product("errors", true, true, []), product("observe", false, false, []), product("security", false, false, [])]} />
      </TenantCtx.Provider>
    </MemoryRouter>,
  );
  await waitFor(() => expect(screen.getAllByRole("listitem").map((li) => li.textContent!.trim())).toEqual(["WebEverything set up", "Api4 steps open"]));
});
