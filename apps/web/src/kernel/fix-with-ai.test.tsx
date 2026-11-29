// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { FixWithAI } from "./fix-with-ai";
import { mcpCheckCommand } from "./mcp";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("copies the MCP fix command and links to the MCP setup", async () => {
  const user = userEvent.setup();
  const writeText = vi.fn(async () => {});
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  render(
    <MemoryRouter>
      <ToastProvider>
        <FixWithAI org="acme" target="WEB-42" />
      </ToastProvider>
    </MemoryRouter>,
  );
  await user.click(screen.getByRole("button", { name: /Fix with AI/ }));
  expect((await screen.findByRole("menuitem", { name: /Connect your assistant/ })).getAttribute("href")).toBe("/acme/connect?way=mcp");
  await user.click(screen.getByRole("menuitem", { name: /Copy fix command/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("/mcp__pulseward__fix WEB-42 acme"));
  expect(await screen.findByText("Copied fix command")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: /Fix with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /Copy fix request/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(expect.stringMatching(/^Investigate and fix "WEB-42" from Pulseward in the organization "acme"/)));
  expect(mcpCheckCommand("acme")).toBe("/mcp__pulseward__check acme");
  expect(mcpCheckCommand("acme", "web")).toBe("/mcp__pulseward__check acme web");
});
