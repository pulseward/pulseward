// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { KeyRound } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { McpSnippets } from "@/kernel/mcp-snippets";
import { useReauth } from "./reauth";
import { MAINTAIN_SCOPES, SETUP_SCOPES } from "./scopes";

/** Days a setup token lives: long enough for one setup, short because it sits in the assistant's config. */
export const SETUP_TOKEN_DAYS = 7;
/** Days a token for an assistant that maintains the apps lives: the token dialog's default. */
const ASSISTANT_TOKEN_DAYS = 90;

/**
 * One click to a personal API token for an AI assistant setting up `org` over MCP: the "App setup"
 * scopes (no security actions, members, org security or deleting the org) within that organization only, and
 * never more than the user may do there, 7 days, then the client commands with the token filled in. Opting in to
 * maintenance adds the triage scopes (`MAINTAIN_SCOPES`) for the fix and check prompts.
 * With `assistant` (the setup is done already) it is an "AI assistant" token right away: `MAINTAIN_SCOPES`, 90 days.
 * Shown once; revoked in Account > API tokens.
 */
export function SetupToken({ org, assistant }: { org: { slug: string; name: string }; assistant?: boolean }) {
  const [secret, setSecret] = useState<string | null>(null);
  const [maintain, setMaintain] = useState(!!assistant);
  const days = assistant ? ASSISTANT_TOKEN_DAYS : SETUP_TOKEN_DAYS;
  const act = useAction();
  const reauth = useReauth();
  const create = () =>
    act.run(() =>
      reauth.guard(async () => {
        const res = await api<{ secret: string }>("/api/v1/account/tokens", {
          method: "POST",
          body: { name: `${maintain ? "AI assistant" : "AI setup"} (${org.slug})`, org: org.slug, expiresInDays: days, scopes: maintain ? MAINTAIN_SCOPES : SETUP_SCOPES },
        });
        setSecret(res.secret);
      }),
    );
  if (secret) {
    return (
      <div className="flex flex-col gap-3">
        <Alert tone="warn">Copy the command now: the token is shown only once. Run it in your own terminal, never paste the token into the chat.</Alert>
        <McpSnippets token={secret} />
      </div>
    );
  }
  return (
    <div className="flex flex-col items-start gap-2">
      {reauth.dialog}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      {!assistant && (
        <div className="flex flex-col gap-1">
          <Checkbox label="Also let the assistant maintain your apps" checked={maintain} onCheckedChange={setMaintain} />
          <span className="text-sm text-ink-2">Triage errors, security findings and uptime incidents with the fix and check prompts. Without it the token sets up and can analyze (read and explain), but changes nothing afterwards.</span>
        </div>
      )}
      <Button variant="primary" onClick={() => void create()} loading={act.busy}>
        <KeyRound aria-hidden /> {assistant ? "Create AI assistant token" : "Create setup token"}
      </Button>
      <p className="m-0 text-sm text-ink-2">
        Acts as you in {org.name} only, for {days} days, with the {maintain ? "“AI assistant”" : "“App setup”"} access: it can create projects, keys, channels, monitors and alert rules{maintain ? " and triage issues, findings and incidents" : ""}, but no security actions, Security policy changes, members, or deleting projects or the organization. Revoke it any time in Account &gt; API tokens.
      </p>
    </div>
  );
}
