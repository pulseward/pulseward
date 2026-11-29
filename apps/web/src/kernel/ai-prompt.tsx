// SPDX-License-Identifier: AGPL-3.0-only

import { Link } from "react-router";
import { Bot } from "lucide-react";
import { Panel } from "@a31labs/rax/panel";
import { useTenant } from "./context";
import { CopyForAI } from "./copy-for-ai";

/**
 * An integration prompt for the coding assistant working in the user's app: what it does and a copy
 * button, plus the pointer to MCP (the assistant then also creates keys and monitors itself). The
 * prompt itself is not shown; it is long and only useful pasted.
 */
export function AiPromptPanel({ description, text }: { description: string; text: string }) {
  const { org, project } = useTenant();
  return (
    <Panel icon={<Bot />} title="Let your AI assistant do it">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <p className="m-0 min-w-0 text-sm text-ink-2">{description}</p>
        <div className="shrink-0">
          <CopyForAI label="Copy setup prompt" prompt getText={() => text} />
        </div>
      </div>
      <p className="m-0 mt-3 text-sm text-ink-2">
        Or connect your assistant to Pulseward over MCP: it then also creates the keys, monitors and alert rules itself.{" "}
        <Link to={`/${org.slug}/connect?way=mcp${project ? `&project=${project.slug}` : ""}`} className="text-accent-text hover:underline">
          Set up with MCP
        </Link>
      </p>
    </Panel>
  );
}
