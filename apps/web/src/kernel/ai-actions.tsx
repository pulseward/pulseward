// SPDX-License-Identifier: AGPL-3.0-only

import { ListChecks, ScanSearch, Wrench } from "lucide-react";
import { useLocation } from "react-router";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import { useCopy } from "./copy";
import { clip } from "./format";
import { MAX_TARGET, mcpAnalyzeRequest, mcpCheckRequest, mcpCommand, mcpFixRequest, mcpTarget, type McpPrompt } from "./mcp";

const BUTTON: Record<McpPrompt, { label: string; title: string; icon: typeof Wrench }> = {
  fix: { label: "Fix with AI", title: "Let your coding assistant find and fix the cause in your repository", icon: Wrench },
  analyze: { label: "Analyze with AI", title: "Let your AI assistant read this view and explain what it shows", icon: ScanSearch },
  check: { label: "Work through with AI", title: "Let your coding assistant list the open work and work through it", icon: ListChecks },
};

/**
 * The AI menu of a page: copies the command of one of the server's MCP prompts, which the user's
 * assistant (connected to Pulseward over MCP) runs: it reads the data through the API itself, so
 * nothing is pasted and nothing is capped. The page's Copy for AI stays next to it for assistants
 * without MCP.
 * - `fix`: one problem with a likely cause in the code (`target`: see mcpCommand).
 * - `analyze`: read only; `target` defaults to the current page URL, filters and time range included.
 * - `check`: the open work of `project` or the whole org.
 * `alternate`: also offer the other of fix/analyze for the same target (detail pages where both fit).
 */
export function AiActions({ org, prompt, target, project, alternate, size }: { org: string; prompt: McpPrompt; target?: string; project?: string; alternate?: boolean; size?: "sm" }) {
  const copy = useCopy();
  const { pathname, search } = useLocation();
  // The page with its filters; without them when that is too long for the server (it would drop the target).
  const page = mcpTarget(window.location.origin + pathname + search);
  const t = target ?? (page.length <= MAX_TARGET ? page : mcpTarget(window.location.origin + pathname));
  const command = (p: McpPrompt) => (p === "check" ? mcpCommand(p, org, project) : mcpCommand(p, t, org));
  const request = prompt === "check" ? mcpCheckRequest(org, project) : prompt === "fix" ? mcpFixRequest(t, org) : mcpAnalyzeRequest(t, org);
  const other: McpPrompt = prompt === "fix" ? "analyze" : "fix";
  // Each item is named after what the assistant will do; its second line is the Claude Code command it copies.
  const copyCommand = (p: McpPrompt) => ({
    label: BUTTON[p].label,
    description: clip(command(p), 64),
    onSelect: () => void copy(command(p), "Copied. Paste it into Claude Code with Pulseward MCP connected"),
  });
  const { label, title, icon: Icon } = BUTTON[prompt];
  return (
    <Menu
      align="end"
      trigger={
        <Button size={size} title={title}>
          <Icon aria-hidden size={16} /> {label}
        </Button>
      }
      items={[
        copyCommand(prompt),
        ...(alternate && prompt !== "check" ? [copyCommand(other)] : []),
        {
          label: "Prompt for other assistants",
          description: "Cursor, Codex and others with Pulseward MCP: paste it as a message",
          onSelect: () => void copy(request, "Copied. Paste it into your assistant with Pulseward MCP connected"),
        },
        { label: "Connect your assistant (MCP)", description: "One token and one command", href: `/${org}/connect?way=assistant` },
      ]}
    />
  );
}
