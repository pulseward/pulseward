// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { MCP_NAME_RE, mcpServerName, mcpSnippets, setMcpServerName } from "./mcp";

/**
 * The MCP client commands for this server with `token` (or a placeholder), under a server name the user may
 * change for a second instance; the name is remembered and used by the copied prompt commands too.
 */
export function McpSnippets({ token }: { token: string }) {
  const [name, setName] = useState(mcpServerName);
  const valid = MCP_NAME_RE.test(name);
  const s = mcpSnippets(window.location.origin, token, valid ? name : mcpServerName());
  return (
    <div className="flex flex-col gap-3">
      <Field
        label="Name in your MCP client"
        hint="Connecting several Pulseward instances? Give each its own name, e.g. pulseward-prod. Fix and check commands copied here use it."
        error={valid ? undefined : "Letters, digits, - and _ only (max. 40)."}
      >
        <Input
          className="w-full sm:w-48"
          value={name}
          onChange={(e) => {
            setName(e.target.value);
            if (MCP_NAME_RE.test(e.target.value)) setMcpServerName(e.target.value);
          }}
        />
      </Field>
      <CodeBlock title="Claude Code (run in your terminal, then restart Claude Code)" language="bash" code={s.claude} wrap />
      <CodeBlock title="Cursor, Codex and other MCP clients (add to the client's MCP config)" language="json" code={s.json} />
    </div>
  );
}
