// SPDX-License-Identifier: AGPL-3.0-only

/** The MCP client setup for this server; `token` may be a placeholder. */
export function mcpSnippets(origin: string, token: string) {
  return {
    claude: `claude mcp add --transport http pulseward ${origin}/mcp --header "Authorization: Bearer ${token}"`,
    json: JSON.stringify({ mcpServers: { pulseward: { type: "http", url: `${origin}/mcp`, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
  };
}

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
 * `target`: an Errors short ID (WEB-42), `trace:<id>`, `finding:<id>`, `monitor:<id>` or `incident:<id>`.
 */
export const mcpFixCommand = (target: string, org: string) => `/mcp__pulseward__fix ${target} ${org}`;
export const mcpCheckCommand = (org: string, project?: string) => `/mcp__pulseward__check ${org}${project ? ` ${project}` : ""}`;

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
