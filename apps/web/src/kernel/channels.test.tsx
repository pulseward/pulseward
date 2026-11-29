// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { TenantCtx, type TenantContext } from "./context";
import { SilenceHint } from "./channels";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const silences = [
  { id: "s1", name: "Deploy", state: "active", endsAt: "2030-01-01T10:00:00Z", sources: ["uptime"], projectIds: [] },
  { id: "s2", name: "Later", state: "upcoming", endsAt: "2030-01-02T10:00:00Z", sources: [], projectIds: [] },
];

function show(source: string) {
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ silences }), { status: 200 }));
  const t = { org: { slug: "acme" }, project: null, can: () => true } as unknown as TenantContext;
  render(
    <MemoryRouter>
      <TenantCtx.Provider value={t}>
        <SilenceHint source={source} />
      </TenantCtx.Provider>
    </MemoryRouter>,
  );
}

it("warns while a silence covers the product", async () => {
  show("uptime");
  expect(await screen.findByText(/Notifications are silenced: Deploy/)).toBeTruthy();
});

it("only points to silences when none covers the product", async () => {
  show("errors");
  expect(await screen.findByText("Add a silence")).toBeTruthy();
  expect(screen.queryByText(/silenced/)).toBeNull();
});
