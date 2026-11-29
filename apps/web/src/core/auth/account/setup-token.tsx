// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { KeyRound } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { mcpSnippets } from "@/kernel/mcp";
import { useReauth } from "./reauth";
import { SETUP_SCOPES } from "./scopes";

/** Days a setup token lives: long enough for one setup, short because it sits in the assistant's config. */
export const SETUP_TOKEN_DAYS = 7;

/**
 * One click to a personal API token for an AI assistant setting up `org` over MCP: the "App setup"
 * scopes (no security actions, members, org security or deleting the org) within that organization only, and
 * never more than the user may do there, 7 days, then the client commands with the token filled in.
 * Shown once; revoked in Account > API tokens.
 */
export function SetupToken({ org }: { org: { slug: string; name: string } }) {
  const [secret, setSecret] = useState<string | null>(null);
  const act = useAction();
  const reauth = useReauth();
  const create = () =>
    act.run(() =>
      reauth.guard(async () => {
        const res = await api<{ secret: string }>("/api/v1/account/tokens", {
          method: "POST",
          body: { name: `AI setup (${org.slug})`, org: org.slug, expiresInDays: SETUP_TOKEN_DAYS, scopes: SETUP_SCOPES },
        });
        setSecret(res.secret);
      }),
    );
  if (secret) {
    const s = mcpSnippets(window.location.origin, secret);
    return (
      <div className="flex flex-col gap-3">
        <Alert tone="warn">Copy the command now: the token is shown only once. Run it in your own terminal, never paste the token into the chat.</Alert>
        <CodeBlock title="Claude Code (run in your terminal, then restart Claude Code)" language="bash" code={s.claude} wrap />
        <CodeBlock title="Cursor, Codex and other MCP clients (add to the client's MCP config)" language="json" code={s.json} />
      </div>
    );
  }
  return (
    <div className="flex flex-col items-start gap-2">
      {reauth.dialog}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      <Button variant="primary" onClick={() => void create()} loading={act.busy}>
        <KeyRound aria-hidden /> Create setup token
      </Button>
      <p className="m-0 text-sm text-ink-2">
        Acts as you in {org.name} only, for {SETUP_TOKEN_DAYS} days, with the “App setup” access: it can create projects, keys, channels, monitors and alert rules, but no security actions, Security policy changes, members, or deleting projects or the organization. Revoke it any time in Account &gt; API tokens.
      </p>
    </div>
  );
}
