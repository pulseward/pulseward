// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, configure, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { AiPromptPanel } from "./ai-prompt";
import { ConnectKey, useConnectKey } from "./connect-key";
import { TenantCtx, type TenantContext } from "./context";

configure({ asyncUtilTimeout: 5000 });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function Page() {
  const k = useConnectKey("errors");
  return <ConnectKey k={k} label="DSN" defaultName="Sentry SDK" value={(key) => `dsn:${key}`} />;
}

function renderPage(tenant: Partial<TenantContext>) {
  const t = {
    org: { id: "o1", slug: "acme", name: "Acme", role: "admin" },
    project: null,
    environment: null,
    can: () => true,
    projects: [
      { id: "p1", slug: "web", name: "Web" },
      { id: "p2", slug: "api", name: "API" },
    ],
    refresh: () => {},
    ...tenant,
  } as TenantContext;
  render(
    <ToastProvider>
      <MemoryRouter>
        <TenantCtx.Provider value={t}>
          <Page />
        </TenantCtx.Provider>
      </MemoryRouter>
    </ToastProvider>,
  );
}

describe("AiPromptPanel", () => {
  it("copies the whole prompt without showing it", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const prompt = "SECRET-PROMPT ".repeat(5000); // above the Copy for AI cap: never cut
    render(
      <ToastProvider>
        <MemoryRouter>
          <TenantCtx.Provider value={{ org: { slug: "acme" }, project: null } as unknown as TenantContext}>
            <AiPromptPanel description="Does the integration." text={prompt} />
          </TenantCtx.Provider>
        </MemoryRouter>
      </ToastProvider>,
    );
    expect(screen.getByText("Does the integration.")).toBeTruthy();
    expect(screen.queryByText(/SECRET-PROMPT/)).toBeNull();
    await user.click(screen.getByRole("button", { name: /Copy setup prompt/ }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(prompt));
  });
});

describe("ConnectKey", () => {
  it("asks for a project first in unfiltered views", () => {
    renderPage({});
    expect(screen.getByRole("combobox")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Create DSN" })).toBeNull();
  });

  it("creates an ingest key for the module in the project and shows the value once", async () => {
    const user = userEvent.setup();
    const calls: { url: string; body: string }[] = [];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      calls.push({ url, body: init?.body as string });
      return new Response(JSON.stringify({ key: {}, secret: "pw_k1" }), { status: 201, headers: { "Content-Type": "application/json" } });
    });
    renderPage({ project: { id: "p2", slug: "api", name: "API" } });
    expect(screen.queryByRole("combobox")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Create DSN" }));
    expect(await screen.findByDisplayValue("dsn:pw_k1")).toBeTruthy();
    expect(calls).toHaveLength(1);
    expect(calls[0]!.url).toBe("/api/v1/orgs/acme/projects/api/keys");
    expect(JSON.parse(calls[0]!.body)).toEqual({ name: "Sentry SDK", module: "errors", kind: "ingest" });
  });

  it("tells users without the key permission to ask an admin", () => {
    renderPage({ project: { id: "p1", slug: "web", name: "Web" }, can: () => false });
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.queryByRole("button", { name: "Create DSN" })).toBeNull();
    expect(screen.getByText(/Ask a project admin for the DSN/)).toBeTruthy();
  });
});
