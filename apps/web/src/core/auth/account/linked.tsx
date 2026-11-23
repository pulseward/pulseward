import { useCallback, useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { oauthStart, type Provider } from "../lib";

type Identity = { id: string; provider: string; email: string; createdAt: string };

const linkErrors: Record<string, string> = {
  identity_in_use: "That account is already linked to another Pulseward user.",
  oauth_failed: "Linking failed. Try again.",
};

export function LinkedAccountsPage() {
  const [params] = useSearchParams();
  const [identities, setIdentities] = useState<Identity[]>([]);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [state, setState] = useState<"loading" | "ready" | "error">("loading");
  const [removing, setRemoving] = useState<Identity | null>(null);

  const load = useCallback(async () => {
    try {
      const [i, p] = await Promise.all([
        api<{ identities: Identity[] }>("/api/v1/account/identities"),
        api<{ providers: Provider[] }>("/api/v1/auth/providers"),
      ]);
      setIdentities(i.identities);
      setProviders(p.providers);
      setState("ready");
    } catch {
      setState("error");
    }
  }, []);
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- initial fetch; setState runs after the await
    load();
  }, [load]);

  const label = (id: string) => providers.find((p) => p.id === id)?.label ?? id;
  const columns: Column<Identity>[] = [
    { id: "provider", header: "Provider", cell: (r) => label(r.provider), sortValue: (r) => label(r.provider) },
    { id: "email", header: "Email", cell: (r) => r.email || "–", sortValue: (r) => r.email || null, hideable: true },
    { id: "created", header: "Linked", cell: (r) => <RelativeTime date={r.createdAt} />, sortValue: (r) => r.createdAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "",
      cell: (r) => (
        <Button size="sm" variant="ghost" onClick={() => setRemoving(r)}>
          Unlink
        </Button>
      ),
    },
  ];
  const error = params.get("error");

  return (
    <>
      {error && <Alert tone="danger">{linkErrors[error] ?? "Linking failed."}</Alert>}
      <DataTable
        title="Linked accounts"
        description="Sign in with these providers instead of your password."
        label="Linked accounts"
        rows={identities}
        columns={columns}
        getRowId={(r) => r.id}
        state={state}
        error="Could not load linked accounts."
        onRetry={load}
        empty={{ title: "No linked accounts", description: "Link a provider below to sign in with it." }}
      />
      {providers.length > 0 && (
        <Panel title="Link an account">
          <div className="flex flex-wrap gap-2">
            {providers.map((p) => (
              <Button key={p.id} onClick={() => window.location.assign(oauthStart(p.id, { link: "1", redirect: "/account/linked" }))}>
                Link {p.label}
              </Button>
            ))}
          </div>
        </Panel>
      )}
      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(o) => !o && setRemoving(null)}
        title={`Unlink ${removing ? label(removing.provider) : ""}?`}
        description="You can no longer sign in with this account. You can link it again later."
        confirmLabel="Unlink account"
        onConfirm={async () => {
          if (!removing) return;
          await api(`/api/v1/account/identities/${removing.id}`, { method: "DELETE" });
          setRemoving(null);
          await load();
        }}
      />
    </>
  );
}
