// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx } from "@/kernel/context";
import { mcpSnippets } from "@/kernel/mcp";
import { accessLabels, scopeLabel, scopesFor, TokensPage } from "./tokens";
import { MAINTAIN_SCOPES, SECURITY_AGENT_SCOPES, SETUP_SCOPES, TRIAGE_SCOPES } from "./scopes";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("token scopes", () => {
  it("maps the form to scope patterns", () => {
    expect(scopesFor("full", {})).toEqual(["*"]);
    expect(scopesFor("read", { uptime: "full" })).toEqual(["*.*.view"]);
    expect(scopesFor("custom", { uptime: "full", errors: "read", security: "none" })).toEqual(["uptime.*", "errors.*.view"]);
    expect(scopesFor("custom", { uptime: "full" }, ["tenancy.keys.manage", "uptime.*"])).toEqual(["uptime.*", "tenancy.keys.manage"]);
    expect(scopesFor("setup", {})).toBe(SETUP_SCOPES);
    expect(scopesFor("triage", {})).toBe(TRIAGE_SCOPES);
    expect(scopesFor("security", {})).toBe(SECURITY_AGENT_SCOPES);
    expect(accessLabels([...SECURITY_AGENT_SCOPES].reverse())).toEqual(["Security agent"]);
    for (const k of ["security.actions.manage", "security.findings.manage", "security.actions.contain"]) expect(k === "security.actions.contain").toBe(SECURITY_AGENT_SCOPES.includes(k));
    expect(MAINTAIN_SCOPES).not.toContain("security.actions.contain");
    // The setup preset never covers security actions, members, org security or deletion.
    for (const k of ["security.actions.manage", "security.settings.manage", "tenancy.projects.delete", "tenancy.members.manage", "tenancy.org.security", "tenancy.org.delete"]) expect(SETUP_SCOPES).not.toContain(k);
    expect(accessLabels([...SETUP_SCOPES].reverse())).toEqual(["App setup"]);
    expect(accessLabels([...MAINTAIN_SCOPES].reverse())).toEqual(["AI assistant"]);
    expect(MAINTAIN_SCOPES.filter((s) => s === "*.*.view")).toHaveLength(1);
    for (const k of ["errors.issues.manage", "security.findings.manage", "uptime.incidents.manage", ...SETUP_SCOPES]) expect(MAINTAIN_SCOPES).toContain(k);
    expect(accessLabels(["*.*.view", "uptime.*"])).toEqual(["Read only", "uptime: full"]);
  });
  it("labels scopes", () => {
    expect(["*", "*.*.view", "uptime.*", "errors.*.view", "uptime.monitors.manage"].map(scopeLabel)).toEqual([
      "Full access",
      "Read only",
      "uptime: full",
      "errors: read",
      "uptime.monitors.manage",
    ]);
  });
  it("builds the MCP client setup", () => {
    const s = mcpSnippets("https://pw.example", "pwt_x");
    expect(s.claude).toBe('claude mcp add --transport http pulseward https://pw.example/mcp --header "Authorization: Bearer pwt_x"');
    expect(JSON.parse(s.json).mcpServers.pulseward).toEqual({ type: "http", url: "https://pw.example/mcp", headers: { Authorization: "Bearer pwt_x" } });
  });
});

describe("tokens page", () => {
  it("lists tokens, creates one with custom scopes and shows it once", async () => {
    const posts: unknown[] = [];
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status });
      if (init?.method === "POST") {
        posts.push(JSON.parse(String(init.body)));
        return json({ token: {}, secret: "pwt_secret123" }, 201);
      }
      if (input === "/api/v1/orgs") return json({ orgs: [{ id: "o1", slug: "acme", name: "Acme" }] });
      if (input === "/api/v1/account/tokens/scopes") return json({ permissions: [], modules: [{ id: "uptime", label: "Uptime" }] });
      return json({
        tokens: [{ id: "t1", name: "laptop", prefix: "pwt_abcdef", scopes: ["*.*.view"], orgId: "o1", expiresAt: null, createdAt: "2026-01-01T00:00:00Z", lastUsedAt: null }],
      });
    });
    render(
      <SessionCtx.Provider value={{ user: null, needsSetup: false, refresh: async () => {} }}>
        <ToastProvider>
          <TokensPage />
        </ToastProvider>
      </SessionCtx.Provider>,
    );
    const row = (await screen.findByText("laptop")).closest("tr")!;
    expect(within(row).getByText("Read only")).toBeTruthy();
    expect(within(row).getByText("Acme")).toBeTruthy();

    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /New token/ }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "Claude Code");
    await user.click(within(dialog).getByRole("radio", { name: /Custom/ }));
    await user.click(await within(dialog).findByRole("combobox", { name: "Uptime" }));
    await user.click(await screen.findByRole("option", { name: "Read and write" }));
    await user.click(within(dialog).getByRole("button", { name: "Create token" }));

    expect(await within(dialog).findByDisplayValue("pwt_secret123")).toBeTruthy();
    expect(posts).toEqual([{ name: "Claude Code", org: "acme", expiresInDays: 90, scopes: ["uptime.*"] }]);
  });
});
