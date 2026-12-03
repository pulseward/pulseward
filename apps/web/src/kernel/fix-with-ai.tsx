// SPDX-License-Identifier: AGPL-3.0-only

import { Wrench } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { Menu } from "@a31labs/rax/menu";
import { useCopy } from "./copy";
import { mcpFixCommand, mcpFixRequest } from "./mcp";

/**
 * "Fix with AI": copies the MCP `fix` command for one problem, which the user's coding assistant
 * (connected to Pulseward over MCP) runs in their repository: it reads the problem through the API
 * itself, so nothing is pasted and nothing is capped. Without MCP the menu leads to its setup; the
 * page's Copy for AI stays for assistants without it. `target`: see mcpFixCommand.
 */
export function FixWithAI({ org, target, size }: { org: string; target: string; size?: "sm" }) {
  const copy = useCopy();
  const command = mcpFixCommand(target, org);
  return (
    <Menu
      align="end"
      trigger={
        <Button size={size} title="Let your coding assistant find and fix the cause in your repository">
          <Wrench aria-hidden size={16} /> Fix with AI
        </Button>
      }
      items={[
        {
          label: "Copy fix command",
          description: `${command}: paste it into Claude Code with Pulseward MCP connected`,
          onSelect: () => void copy(command, "Copied fix command"),
        },
        {
          label: "Copy fix request",
          description: "The same request as plain text, for Cursor, Codex and other assistants with Pulseward MCP",
          onSelect: () => void copy(mcpFixRequest(target, org), "Copied fix request"),
        },
        { label: "Connect your assistant (MCP)", description: "One token and one command", href: `/${org}/connect?way=mcp` },
      ]}
    />
  );
}
