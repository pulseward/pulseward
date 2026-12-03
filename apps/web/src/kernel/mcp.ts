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

/**
 * Claude Code commands of the server's `fix` and `check` prompts (core/mcp/mcp.go fixRequest,
 * checkRequest): arguments are positional in the prompts' order, so keep both in sync.
 * `target`: an Errors short ID (WEB-42), `trace:<id>`, `finding:<id>`, `event:<id>` (security event), `monitor:<id>` or `incident:<id>`.
 */
export const mcpFixCommand = (target: string, org: string) => `${mcpPromptCommand("fix")} ${target} ${org}`;
export const mcpCheckCommand = (org: string, project?: string) => `${mcpPromptCommand("check")} ${org}${project ? ` ${project}` : ""}`;

/**
 * The text of the server's `fix` prompt (core/mcp/mcp.go fixRequest, pinned by
 * core/mcp/testdata/requests.json), for assistants without slash commands: pasted as a message.
 */
export function mcpFixRequest(target: string, org: string) {
  return (
    `Investigate and fix "${target}" from Pulseward in the organization "${org}" in this repository, using the Pulseward MCP tools.` +
    ' Call get_api_reference with topic "debug" first and follow its "Fix one problem" steps: find the root cause in Pulseward\'s data and the code,' +
    " fix it with a test, then propose the Pulseward side (comment, resolve) and apply it after my OK."
  );
}
