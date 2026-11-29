// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx, type TenantContext } from "@/kernel/context";
import { ConnectPage, dsnFor } from "./connect";
import { errors } from "./index";

configure({ asyncUtilTimeout: 5000 });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("Errors connect page", () => {
  it("builds the same DSN as the module's key connection", () => {
    expect(dsnFor("k1", "https://pw.example.com")).toBe(errors.ingest!.connection!("k1", "https://pw.example.com")[0]!.value);
  });

  it("creates a DSN and fills it into the env vars, without showing the prompt", async () => {
    const user = userEvent.setup();
    vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ key: {}, secret: "pw_k1" }), { status: 201, headers: { "Content-Type": "application/json" } }));
    const tenant = {
      org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
      project: { id: "p1", slug: "web", name: "Web" },
      environment: null,
      can: () => true,
      refresh: () => {},
    } as TenantContext;
    render(
      <ToastProvider>
        <MemoryRouter>
          <TenantCtx.Provider value={tenant}>
            <ConnectPage />
          </TenantCtx.Provider>
        </MemoryRouter>
      </ToastProvider>,
    );
    expect(screen.queryByText(/Analyse the project/)).toBeNull();
    expect(await screen.findByRole("button", { name: /Copy setup prompt/ })).toBeTruthy(); // after the setup status (not set up: the stub has no setUp)
    await user.click(screen.getByRole("button", { name: "Create DSN" }));
    const dsn = dsnFor("pw_k1", window.location.origin);
    expect(await screen.findByDisplayValue(dsn)).toBeTruthy();
    expect(screen.getByText(new RegExp(`SENTRY_DSN=${dsn.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&")}`))).toBeTruthy();
    // The upload key block follows the project picked above.
    expect(screen.getByRole("button", { name: "Create upload key" })).toBeTruthy();
  });
});
