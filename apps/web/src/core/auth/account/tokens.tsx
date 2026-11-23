import { useCallback, useEffect, useState, type FormEvent } from "react";
import { KeyRound } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { TileGroup } from "@a31labs/rax/tile-group";
import { api, ApiError } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";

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
type Catalog = { modules: { id: string; label: string }[] };

export type Access = "full" | "read" | "custom";
export type ModuleAccess = "none" | "read" | "full";

/** The scope patterns for the form's choice (server: kernel.ScopeMatch). */
export function scopesFor(access: Access, perModule: Record<string, ModuleAccess>): string[] {
  if (access === "full") return ["*"];
  if (access === "read") return ["*.*.view"];
  return Object.entries(perModule).flatMap(([id, a]) => (a === "full" ? [`${id}.*`] : a === "read" ? [`${id}.*.view`] : []));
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

/** The MCP client setup for this server; `token` may be a placeholder. */
export function mcpSnippets(origin: string, token: string) {
  return {
    claude: `claude mcp add --transport http pulseward ${origin}/mcp --header "Authorization: Bearer ${token}"`,
    json: JSON.stringify({ mcpServers: { pulseward: { type: "http", url: `${origin}/mcp`, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
  };
}

export function TokensPage() {
  const [rows, setRows] = useState<Token[]>([]);
  const [orgs, setOrgs] = useState<Org[]>([]);
  const [state, setState] = useState<"loading" | "ready" | "error">("loading");
  const [creating, setCreating] = useState(false);
  const [revoking, setRevoking] = useState<Token | null>(null);

  const load = useCallback(async () => {
    try {
      const [t, o] = await Promise.all([api<{ tokens: Token[] }>("/api/v1/account/tokens"), api<{ orgs: Org[] }>("/api/v1/orgs")]);
      setRows(t.tokens);
      setOrgs(o.orgs);
      setState("ready");
    } catch {
      setState("error");
    }
  }, []);
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- initial fetch; setState runs after the await
    load();
  }, [load]);

  const orgName = (id: string | null) => (id ? (orgs.find((o) => o.id === id)?.name ?? "Former organization") : "All");
  const snippets = mcpSnippets(window.location.origin, "<your token>");

  const columns: Column<Token>[] = [
    { id: "name", header: "Name", cell: (t) => t.name, sortValue: (t) => t.name },
    { id: "prefix", header: "Token", hideable: true, cell: (t) => <Copyable value={t.prefix} what="token prefix" mono display={<code className="font-mono">{t.prefix}…</code>} /> },
    {
      id: "scopes",
      header: "Access",
      hideable: true,
      sortValue: (t) => t.scopes.map(scopeLabel).join(", "),
      cell: (t) => (
        <span className="flex flex-wrap gap-1">
          {t.scopes.map((s) => (
            <Badge key={s} tone={s === "*" ? "warn" : "neutral"}>
              {scopeLabel(s)}
            </Badge>
          ))}
        </span>
      ),
    },
    { id: "org", header: "Organization", hideable: true, cell: (t) => orgName(t.orgId), sortValue: (t) => orgName(t.orgId) },
    { id: "expires", header: "Expires", hideable: true, cell: (t) => (t.expiresAt ? <RelativeTime date={t.expiresAt} /> : "Never"), sortValue: (t) => t.expiresAt ?? "9" },
    { id: "used", header: "Last used", hideable: true, cell: (t) => (t.lastUsedAt ? <RelativeTime date={t.lastUsedAt} /> : "Never"), sortValue: (t) => t.lastUsedAt, firstSort: "desc" },
    {
      id: "actions",
      header: "",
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
        rows={rows}
        columns={columns}
        getRowId={(t) => t.id}
        state={state}
        error="Could not load API tokens."
        onRetry={load}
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
          <CopyField label="MCP endpoint (Streamable HTTP)" value={`${window.location.origin}/mcp`} />
          <CodeBlock title="Claude Code" language="bash" code={snippets.claude} wrap />
          <CodeBlock title="Other MCP clients" language="json" code={snippets.json} />
        </div>
      </Panel>
      {creating && (
        <CreateTokenDialog
          orgs={orgs}
          onClose={() => {
            setCreating(false);
            load();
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
          await load();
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
  const [access, setAccess] = useState<Access>("full");
  const [perModule, setPerModule] = useState<Record<string, ModuleAccess>>({});
  const [catalog, setCatalog] = useState<Catalog | null>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | null>(null);

  useEffect(() => {
    api<Catalog>("/api/v1/account/tokens/scopes").then(setCatalog, setError);
  }, []);

  const field = (f: string) => (error instanceof ApiError ? error.fields[f] : undefined);
  const message = error && !(error instanceof ApiError && Object.keys(error.fields).length > 0) ? error.message : undefined;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await api<{ secret: string }>("/api/v1/account/tokens", {
        method: "POST",
        body: { name, org, expiresInDays: Number(expiry), scopes: scopesFor(access, perModule) },
      });
      setSecret(res.secret);
    } catch (err) {
      setError(err instanceof Error ? err : new Error(String(err)));
    } finally {
      setBusy(false);
    }
  };

  const snippets = secret ? mcpSnippets(window.location.origin, secret) : null;
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="New API token"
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
      {snippets && secret ? (
        <div className="flex flex-col gap-5">
          <Alert tone="warn">Copy the token now. It is shown only once and cannot be recovered.</Alert>
          <CopyField label="API token" value={secret} />
          <CodeBlock title="Claude Code" language="bash" code={snippets.claude} wrap />
          <CodeBlock title="Other MCP clients" language="json" code={snippets.json} />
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
              { value: "full", label: "Full access", description: "Everything you may do, e.g. for an assistant setting up a project." },
              { value: "read", label: "Read only", description: "View data and settings, change nothing." },
              { value: "custom", label: "Custom", description: "Choose per area." },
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
          {field("scopes") && <Alert tone="danger">{field("scopes")}</Alert>}
        </form>
      )}
    </Dialog>
  );
}
