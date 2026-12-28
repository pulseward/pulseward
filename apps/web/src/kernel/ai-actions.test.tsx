// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { AiActions } from "./ai-actions";
import { mcpCheckCommand, mcpSnippets } from "./mcp";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function renderMenu(node: React.ReactNode, at = "/") {
  const writeText = vi.fn<(text: string) => Promise<void>>(async () => {});
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  render(
    <MemoryRouter initialEntries={[at]}>
      <ToastProvider>{node}</ToastProvider>
    </MemoryRouter>,
  );
  return writeText;
}

it("copies the MCP fix command and request, the alternate analyze command, and links to the MCP setup", async () => {
  const user = userEvent.setup();
  const writeText = renderMenu(<AiActions org="acme" prompt="fix" target="WEB-42" alternate />);
  await user.click(screen.getByRole("button", { name: /Fix with AI/ }));
  expect((await screen.findByRole("menuitem", { name: /Connect your assistant/ })).getAttribute("href")).toBe("/acme/connect?way=assistant");
  // Two lines: what the assistant will do, then the command alone.
  await user.click(screen.getByRole("menuitem", { name: /^Fix with AI.*\/mcp__pulseward__fix WEB-42 acme/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("/mcp__pulseward__fix WEB-42 acme"));
  expect(await screen.findByText(/Paste it into Claude Code/)).toBeTruthy();
  await user.click(screen.getByRole("button", { name: /Fix with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /Prompt for other assistants/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(expect.stringMatching(/^Investigate and fix "WEB-42" from Pulseward in the organization "acme"/)));
  await user.click(screen.getByRole("button", { name: /Fix with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /^Analyze with AI/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("/mcp__pulseward__analyze WEB-42 acme"));
  expect(mcpCheckCommand("acme")).toBe("/mcp__pulseward__check acme");
  expect(mcpCheckCommand("acme", "web")).toBe("/mcp__pulseward__check acme web");
});

it("analyzes the current page with its filters by default", async () => {
  const user = userEvent.setup();
  const writeText = renderMenu(<AiActions org="acme" prompt="analyze" />, "/acme/security/events?type=auth.*&q=a b");
  await user.click(screen.getByRole("button", { name: /Analyze with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /^Analyze with AI/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(`/mcp__pulseward__analyze ${window.location.origin}/acme/security/events?type=auth.*&q=a%20b acme`));
});

it("drops the filters when the page URL is too long for the server", async () => {
  const user = userEvent.setup();
  const writeText = renderMenu(<AiActions org="acme" prompt="analyze" />, `/acme/observe/logs?q=${"x".repeat(2100)}`);
  await user.click(screen.getByRole("button", { name: /Analyze with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /^Analyze with AI/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(`/mcp__pulseward__analyze ${window.location.origin}/acme/observe/logs acme`));
});

it("copies the check command for the inbox", async () => {
  const user = userEvent.setup();
  const writeText = renderMenu(<AiActions org="acme" prompt="check" project="web" />);
  await user.click(screen.getByRole("button", { name: /Work through with AI/ }));
  await user.click(await screen.findByRole("menuitem", { name: /Prompt for other assistants/ }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(expect.stringMatching(/^Check Pulseward in the organization "acme", project "web" for open work/)));
});

it("uses the server name chosen for this instance in the MCP commands and snippets", () => {
  localStorage.setItem("pulseward:mcp-name", "pulseward-prod");
  try {
    expect(mcpCheckCommand("acme")).toBe("/mcp__pulseward-prod__check acme");
    expect(mcpSnippets("https://p.example", "pwt_x").claude).toBe('claude mcp add --transport http pulseward-prod https://p.example/mcp --header "Authorization: Bearer pwt_x"');
    localStorage.setItem("pulseward:mcp-name", "bad name");
    expect(mcpCheckCommand("acme")).toBe("/mcp__pulseward__check acme");
  } finally {
    localStorage.removeItem("pulseward:mcp-name");
  }
});
