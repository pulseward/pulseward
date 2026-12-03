// SPDX-License-Identifier: AGPL-3.0-only

const NAME_KEY = "pulseward:mcp-name";
/** Names MCP clients accept for a server (Claude Code: letters, digits, `-` and `_`). */
export const MCP_NAME_RE = /^[A-Za-z0-9_-]{1,40}$/;

/**
 * The name this instance has in the user's MCP client: "pulseward" unless changed (several instances need
 * one each, e.g. `pulseward-prod`). Kept per browser in localStorage, which is per origin, so each instance
 * remembers its own. It names the server in the client snippets and the prompt commands (`/mcp__<name>__fix`).
 */
export function mcpServerName(): string {
  try {
    const v = localStorage.getItem(NAME_KEY);
    if (v && MCP_NAME_RE.test(v)) return v;
  } catch {
    // ponytail: no storage (private window), the default name
  }
  return "pulseward";
}

export function setMcpServerName(name: string) {
  try {
    if (name === "pulseward") localStorage.removeItem(NAME_KEY);
    else localStorage.setItem(NAME_KEY, name);
  } catch {
    // not remembered; the snippets on screen still use it
  }
}

/** The MCP client setup for this server; `token` may be a placeholder. */
export function mcpSnippets(origin: string, token: string, name = mcpServerName()) {
  return {
    claude: `claude mcp add --transport http ${name} ${origin}/mcp --header "Authorization: Bearer ${token}"`,
    json: JSON.stringify({ mcpServers: { [name]: { type: "http", url: `${origin}/mcp`, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
  };
}

/** Claude Code's command for one of the server's MCP prompts (`setup`, `fix`, `check`). */
export const mcpPromptCommand = (prompt: string) => `/mcp__${mcpServerName()}__${prompt}`;

/**
 * The request that starts the setup over MCP. The server offers the same text as its `setup` prompt
 * (core/mcp/mcp.go setupRequest): change both together; core/mcp/testdata/requests.json pins both.
 */
export function mcpSetupPrompt(org?: string, project?: string) {
  const where = org ? ` in the organization "${org}"${project ? `, project "${project}"` : ""}` : "";
  const args = org ? ` with org "${org}"${project ? ` and project "${project}"` : ""}` : "";
  return (
    `Set up Pulseward for the app in this repository${where}, using the Pulseward MCP tools. Call get_setup_guide${args}` +
    " first and follow it (it lists the products; fetch each product's integration prompt with get_setup_guide products when you need it):" +
    " integrate the app and configure Pulseward (environments, API keys, a notification channel, uptime monitors, alert rules)." +
    " Propose a plan and ask me before you create or change anything; ask me whatever you cannot find out yourself."
  );
}

/** The server's prompts that take a target or a scope (core/mcp/mcp.go). */
export type McpPrompt = "fix" | "analyze" | "check";

/**
 * Claude Code commands of the server's `fix`, `analyze` and `check` prompts (core/mcp/mcp.go
 * fixRequest, analyzeRequest, checkRequest): arguments are positional in the prompts' order, so keep
 * both in sync. fix and analyze take (target, org), check (org, project?).
 * `target`: an Errors short ID (WEB-42), `trace:<id>`, `finding:<id>`, `event:<id>` (security event),
 * `monitor:<id>`, `incident:<id>` or a dashboard URL (analyze: a filtered list too), see mcpTarget.
 */
export const mcpCommand = (prompt: McpPrompt, ...args: (string | undefined)[]) =>
  [mcpPromptCommand(prompt), ...args.filter(Boolean)].join(" ");
export const mcpFixCommand = (target: string, org: string) => mcpCommand("fix", target, org);
export const mcpCheckCommand = (org: string, project?: string) => mcpCommand("check", org, project);

/**
 * A dashboard URL as a prompt target: the server takes only `[A-Za-z0-9:/._?=&%#+*,@~!()-]` (no
 * spaces or quotes, so a target cannot carry text into the request; mcp.go targetRe: change both
 * together), so every other character is percent-encoded. The server drops longer targets than
 * MAX_TARGET.
 */
export const MAX_TARGET = 2000;

export function mcpTarget(url: string) {
  return url.replace(/[^A-Za-z0-9:/._?=&%#+*,@~!()-]/gu, (c) =>
    c.length === 1 && c.charCodeAt(0) < 128 ? `%${c.charCodeAt(0).toString(16).toUpperCase().padStart(2, "0")}` : encodeURIComponent(c),
  );
}

/**
 * The texts of the server's prompts (core/mcp/mcp.go fixRequest, analyzeRequest, checkRequest, pinned
 * by core/mcp/testdata/requests.json), for assistants without slash commands: pasted as a message.
 */
export function mcpFixRequest(target: string, org: string) {
  return (
    `Investigate and fix "${target}" from Pulseward in the organization "${org}" in this repository, using the Pulseward MCP tools.` +
    ' Call get_api_reference with topic "debug" first and follow its "Fix one problem" steps: find the root cause in Pulseward\'s data and the code,' +
    " fix it with a test, then propose the Pulseward side (comment, resolve) and apply it after my OK."
  );
}

export function mcpAnalyzeRequest(target: string, org: string) {
  return (
    `Analyze "${target}" from Pulseward in the organization "${org}", using the Pulseward MCP tools.` +
    ' Call get_api_reference with topic "debug" first and follow its "Analyze" steps: read what it shows, explain what happened and what matters most,' +
    " and recommend what to do. Change nothing in Pulseward or the code until I say which of it to do."
  );
}

export function mcpCheckRequest(org: string, project?: string) {
  return (
    `Check Pulseward in the organization "${org}"${project ? `, project "${project}"` : ""} for open work, using the Pulseward MCP tools.` +
    ' Call get_api_reference with topic "debug" first and follow its "Check for open work" steps: list what is open in every product and what to do about it,' +
    " then work through it: fix code problems in this repository one by one, and apply the Pulseward changes after my OK on the list."
  );
}
