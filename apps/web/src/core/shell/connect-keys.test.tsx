// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import type { ModuleDef } from "@/kernel/module";
import { AllKeys } from "./connect-keys";

configure({ asyncUtilTimeout: 5000 });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const product = (id: string, label: string, upload = false) =>
  ({
    id,
    label,
    ingest: {
      env: async (key: string) => `${id.toUpperCase()}_KEY=${key}`,
      ...(upload && { upload: { label: "source maps", env: async (key: string, _o: string, w: { org: string; project: string }) => `UPLOAD=${key} ${w.org}/${w.project}` } }),
    },
  }) as unknown as ModuleDef;

const tenant = {
  org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
  project: { id: "p1", slug: "web", name: "Web" },
  environment: null,
  can: () => true,
  projects: [{ id: "p1", slug: "web", name: "Web" }],
  refresh: () => {},
} as unknown as TenantContext;

describe("AllKeys", () => {
  it("creates one key per product, the upload key for CI, and shows the env blocks once", async () => {
    const user = userEvent.setup();
    const bodies: { module: string; kind: string; name: string }[] = [];
    vi.stubGlobal("fetch", async (_url: string, init?: RequestInit) => {
      const b = JSON.parse(init?.body as string) as { module: string; kind: string; name: string };
      bodies.push(b);
      return new Response(JSON.stringify({ key: {}, secret: `pw_${b.module}_${b.kind}` }), { status: 201, headers: { "Content-Type": "application/json" } });
    });
    render(
      <MemoryRouter>
        <TenantCtx.Provider value={tenant}>
          <AllKeys products={[product("errors", "Errors", true), product("observe", "Observe"), { id: "uptime", label: "Uptime" } as ModuleDef]} />
        </TenantCtx.Provider>
      </MemoryRouter>,
    );
    expect(screen.queryByText("Uptime")).toBeNull(); // no env, no key
    await user.click(screen.getByRole("button", { name: "Create keys" }));
    expect(await screen.findByText(/ERRORS_KEY=pw_errors_ingest/)).toBeTruthy();
    expect(screen.getByText(/OBSERVE_KEY=pw_observe_ingest/)).toBeTruthy();
    expect(screen.getByText(/UPLOAD=pw_errors_upload acme\/web/)).toBeTruthy();
    expect(bodies).toEqual([
      { name: "Web (Errors)", module: "errors", kind: "ingest" },
      { name: "Web (Errors source maps, CI)", module: "errors", kind: "upload" },
      { name: "Web (Observe)", module: "observe", kind: "ingest" },
    ]);
  });

  it("keeps the keys created before a failure", async () => {
    const user = userEvent.setup();
    let n = 0;
    vi.stubGlobal("fetch", async () =>
      ++n === 1
        ? new Response(JSON.stringify({ key: {}, secret: "pw_first" }), { status: 201, headers: { "Content-Type": "application/json" } })
        : new Response(JSON.stringify({ error: { code: "forbidden", message: "Too many keys" } }), { status: 422, headers: { "Content-Type": "application/json" } }),
    );
    render(
      <MemoryRouter>
        <TenantCtx.Provider value={tenant}>
          <AllKeys products={[product("errors", "Errors"), product("observe", "Observe")]} />
        </TenantCtx.Provider>
      </MemoryRouter>,
    );
    await user.click(screen.getByRole("button", { name: "Create keys" }));
    expect(await screen.findByText(/ERRORS_KEY=pw_first/)).toBeTruthy();
    expect(screen.getByText(/Stopped after Errors ingest key/)).toBeTruthy();
  });
});
