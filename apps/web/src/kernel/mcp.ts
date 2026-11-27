/** The MCP client setup for this server; `token` may be a placeholder. */
export function mcpSnippets(origin: string, token: string) {
  return {
    claude: `claude mcp add --transport http pulseward ${origin}/mcp --header "Authorization: Bearer ${token}"`,
    json: JSON.stringify({ mcpServers: { pulseward: { type: "http", url: `${origin}/mcp`, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
  };
}

/**
 * The request that starts the setup over MCP. The server offers the same text as its `setup` prompt
 * (core/mcp/mcp.go setupRequest): change both together.
 */
export function mcpSetupPrompt(org?: string, project?: string) {
  const where = org ? ` in the organization "${org}"${project ? `, project "${project}"` : ""}` : "";
  const args = org ? ` with org "${org}"${project ? ` and project "${project}"` : ""}` : "";
  return (
    `Set up Pulseward for the app in this repository${where}, using the Pulseward MCP tools. Call get_setup_guide${args}` +
    " first and follow it: integrate the app and configure Pulseward (environments, API keys, a notification channel, uptime monitors, alert rules)." +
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
