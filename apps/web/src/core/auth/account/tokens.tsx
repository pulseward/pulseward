// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { KeyRound } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { MultiSelect, Select } from "@a31labs/rax/select";
import { TileGroup } from "@a31labs/rax/tile-group";
import { api } from "@/kernel/api";
import { useAction, useApi } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { McpSnippets } from "@/kernel/mcp-snippets";
import { useReauth } from "./reauth";
import { MAINTAIN_SCOPES, SECURITY_AGENT_SCOPES, SETUP_SCOPES, TRIAGE_SCOPES } from "./scopes";

type Token = {
  id: string;
  name: string;
  prefix: string;
  scopes: string[];
  orgId: string | null;
  expiresAt: string | null;
  createdAt: string;
  lastUsedAt: string | null;
};
type Org = { id: string; slug: string; name: string };
type Catalog = { modules: { id: string; label: string }[]; permissions: { key: string; label: string; module: string }[] };

export type Access = "ai" | "setup" | "triage" | "security" | "read" | "full" | "custom";
export type ModuleAccess = "none" | "read" | "full";

/** The scope patterns for the form's choice (server: kernel.ScopeMatch); `exact` adds single permissions to Custom. */
export function scopesFor(access: Access, perModule: Record<string, ModuleAccess>, exact: string[] = []): string[] {
  if (access === "full") return ["*"];
  if (access === "read") return ["*.*.view"];
  if (access === "ai") return MAINTAIN_SCOPES;
  if (access === "setup") return SETUP_SCOPES;
  if (access === "triage") return TRIAGE_SCOPES;
  if (access === "security") return SECURITY_AGENT_SCOPES;
  const areas = Object.entries(perModule).flatMap(([id, a]) => (a === "full" ? [`${id}.*`] : a === "read" ? [`${id}.*.view`] : []));
  return [...areas, ...exact.filter((k) => !areas.includes(k))];
}

/** Scopes as people read them. */
export function scopeLabel(s: string): string {
  if (s === "*") return "Full access";
  if (s === "*.*.view") return "Read only";
  const read = s.match(/^([a-z_]+)\.\*\.view$/);
  if (read) return `${read[1]}: read`;
  const full = s.match(/^([a-z_]+)\.\*$/);
  if (full) return `${full[1]}: full`;
  return s;
}

const sameSet = (a: string[], b: string[]) => a.length === b.length && a.every((x) => b.includes(x));

/** A token's access as badges: the preset's name, else each scope. */
export function accessLabels(scopes: string[]): string[] {
  if (sameSet(scopes, SETUP_SCOPES)) return ["App setup"];
  if (sameSet(scopes, TRIAGE_SCOPES)) return ["Triage"];
  if (sameSet(scopes, SECURITY_AGENT_SCOPES)) return ["Security agent"];
  if (sameSet(scopes, MAINTAIN_SCOPES)) return ["AI assistant"];
  return scopes.map(scopeLabel);
}

export function TokensPage() {
  const tokens = useApi<{ tokens: Token[] }>("/api/v1/account/tokens");
  const orgList = useApi<{ orgs: Org[] }>("/api/v1/orgs");
  const orgs = orgList.data?.orgs ?? [];
  const [creating, setCreating] = useState(false);
  const [revoking, setRevoking] = useState<Token | null>(null);

  const orgName = (id: string | null) => (id ? (orgs.find((o) => o.id === id)?.name ?? "Former organization") : "All");

  const columns: Column<Token>[] = [
    { id: "name", header: "Name", cell: (t) => t.name, sortValue: (t) => t.name },
    { id: "prefix", header: "Token", hideable: true, hideBelow: "sm", cell: (t) => <Copyable value={t.prefix} what="token prefix" mono display={<code className="font-mono">{t.prefix}…</code>} /> },
    {
      id: "scopes",
      header: "Access",
      hideable: true,
      hideBelow: "md",
      sortValue: (t) => accessLabels(t.scopes).join(", "),
      cell: (t) => (
        <span className="flex flex-wrap gap-1">
          {accessLabels(t.scopes).map((s) => (
            <Badge key={s} tone={s === "Full access" ? "warn" : "neutral"}>
              {s}
            </Badge>
          ))}
        </span>
      ),
    },
    { id: "org", header: "Organization", hideable: true, hideBelow: "lg", cell: (t) => orgName(t.orgId), sortValue: (t) => orgName(t.orgId) },
    { id: "expires", header: "Expires", hideable: true, hideBelow: "md", cell: (t) => (t.expiresAt ? <RelativeTime date={t.expiresAt} /> : "Never"), sortValue: (t) => t.expiresAt ?? "9" },
    { id: "used", header: "Last used", hideable: true, hideBelow: "sm", cell: (t) => (t.lastUsedAt ? <RelativeTime date={t.lastUsedAt} /> : "Never"), sortValue: (t) => t.lastUsedAt, firstSort: "desc" },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (t) => (
        <div className="flex justify-end">
          <Button size="sm" variant="ghost" onClick={() => setRevoking(t)}>
            Revoke
          </Button>
        </div>
      ),
    },
  ];

  return (
    <>
      <DataTable
        title="API tokens"
        description="Tokens let scripts and AI assistants use the Pulseward API as you, limited to the access you choose. They can never do more than your account. Changing or resetting your password revokes all of them."
        label="API tokens"
        rows={tokens.data?.tokens ?? []}
        columns={columns}
        getRowId={(t) => t.id}
        state={tokens.error || orgList.error ? "error" : tokens.data && orgList.data ? "ready" : "loading"}
        error={(tokens.error ?? orgList.error)?.message}
        onRetry={() => {
          tokens.reload();
          orgList.reload();
        }}
        empty={{ title: "No API tokens", description: "Create one to connect an AI assistant over MCP or to script the API." }}
        actions={
          <Button variant="primary" onClick={() => setCreating(true)}>
            <KeyRound aria-hidden size={16} /> New token
          </Button>
        }
      />
      <Panel
        title="Connect an AI assistant (MCP)"
        description="With a token, an assistant working in your app can set Pulseward up for it: create the project, API keys, uptime monitors and alert rules, and wire the app with the integration guides. Then ask it to “set up Pulseward for this app”."
      >
        <div className="flex flex-col gap-4">
          <CopyField showLabel label="MCP endpoint (Streamable HTTP)" value={`${window.location.origin}/mcp`} />
          <McpSnippets token="<your token>" />
        </div>
      </Panel>
      {creating && (
        <CreateTokenDialog
          orgs={orgs}
          onClose={() => {
            setCreating(false);
            tokens.reload();
          }}
        />
      )}
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(o) => !o && setRevoking(null)}
        title={`Revoke ${revoking?.name ?? "token"}?`}
        description="Scripts and assistants using this token are rejected immediately. This cannot be undone."
        confirmLabel="Revoke token"
        onConfirm={async () => {
          if (!revoking) return;
          await api(`/api/v1/account/tokens/${revoking.id}`, { method: "DELETE" });
          setRevoking(null);
          tokens.reload();
        }}
      />
    </>
  );
}

const EXPIRY = [
  { value: "30", label: "30 days" },
  { value: "90", label: "90 days" },
  { value: "365", label: "1 year" },
  { value: "0", label: "Never" },
];

function CreateTokenDialog({ orgs, onClose }: { orgs: Org[]; onClose: () => void }) {
  const [name, setName] = useState("");
  const [org, setOrg] = useState(orgs.length === 1 ? orgs[0]!.slug : "");
  const [expiry, setExpiry] = useState("90");
  const [access, setAccess] = useState<Access>("ai");
  const [perModule, setPerModule] = useState<Record<string, ModuleAccess>>({});
  const [exact, setExact] = useState<string[]>([]);
  const scopes = useApi<Catalog>("/api/v1/account/tokens/scopes");
  const catalog = scopes.data;
  const [secret, setSecret] = useState<string | null>(null);
  const act = useAction();
  const { busy, field } = act;
  const message = act.message ?? scopes.error?.message;
  const reauth = useReauth();

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(() =>
      reauth.guard(async () => {
        const res = await api<{ secret: string }>("/api/v1/account/tokens", {
          method: "POST",
          body: { name, org, expiresInDays: Number(expiry), scopes: scopesFor(access, perModule, exact) },
        });
        setSecret(res.secret);
      }),
    );
  };

  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="New API token"
      className="w-[min(760px,calc(100vw-32px))]"
      footer={
        secret ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant="primary" type="submit" form="token-form" loading={busy}>
              Create token
            </Button>
          </>
        )
      }
    >
      {reauth.dialog}
      {secret ? (
        <div className="flex flex-col gap-5">
          <Alert tone="warn">Copy the token now. It is shown only once and cannot be recovered.</Alert>
          <CopyField showLabel label="API token" value={secret} />
          <McpSnippets token={secret} />
        </div>
      ) : (
        <form id="token-form" onSubmit={submit} className="flex flex-col gap-5">
          {message && <Alert tone="danger">{message}</Alert>}
          <Field label="Name" hint="Where the token is used, e.g. “Claude Code on my laptop”." error={field("name")}>
            <Input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} />
          </Field>
          <Field label="Organization" hint="Limit the token to one organization, or allow all of yours." error={field("org")}>
            <Select value={org} onValueChange={setOrg} items={[{ value: "", label: "All my organizations" }, ...orgs.map((o) => ({ value: o.slug, label: o.name }))]} />
          </Field>
          <Field label="Expires" error={field("expiresInDays")}>
            <Select value={expiry} onValueChange={setExpiry} items={EXPIRY} />
          </Field>
          <TileGroup
            label="Access"
            value={access}
            onValueChange={setAccess}
            columns={3}
            items={[
              { value: "ai", label: "AI assistant", description: "An assistant setting up and maintaining your apps: App setup plus resolving and commenting on issues, triaging findings and incidents. No security actions, Security policy, members or project deletion." },
              { value: "setup", label: "App setup", description: "An assistant setting up an app: projects, keys, channels, monitors, alert rules. No security actions, Security policy, members or project deletion." },
              { value: "triage", label: "Triage", description: "Read everything; resolve and comment on issues, triage findings, assign incidents." },
              { value: "security", label: "Security agent", description: "An agent that assesses security findings: read everything, comment on findings, and block their IP or account for up to 24 hours where the Security policy allows it." },
              { value: "read", label: "Read only", description: "View data and settings, change nothing." },
              { value: "full", label: "Full access", description: "Everything you may do, including deletes, members and security actions." },
              { value: "custom", label: "Custom", description: "Choose per area or single permissions." },
            ]}
          />
          {access === "custom" && <Alert>Most tasks also need Organizations: Read (to find projects and environments).</Alert>}
          {access === "custom" && (
            <div className="grid gap-4 sm:grid-cols-2">
              {(catalog?.modules ?? []).map((m) => (
                <Field key={m.id} label={m.label}>
                  <Select
                    value={perModule[m.id] ?? "none"}
                    onValueChange={(v) => setPerModule((p) => ({ ...p, [m.id]: v as ModuleAccess }))}
                    items={[
                      { value: "none", label: "No access" },
                      { value: "read", label: "Read" },
                      { value: "full", label: "Read and write" },
                    ]}
                  />
                </Field>
              ))}
            </div>
          )}
          {access === "custom" && (
            <Field label="Single permissions" hint="Advanced: add exact permissions on top of the areas, e.g. only creating API keys.">
              <MultiSelect
                value={exact}
                onValueChange={setExact}
                placeholder="None"
                items={(catalog?.permissions ?? []).map((p) => ({ value: p.key, label: `${p.key}: ${p.label}` }))}
              />
            </Field>
          )}
          {field("scopes") && <Alert tone="danger">{field("scopes")}</Alert>}
        </form>
      )}
    </Dialog>
  );
}
