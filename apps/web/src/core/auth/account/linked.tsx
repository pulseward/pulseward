// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { useApi } from "@/kernel/data";
import { oauthStart, type Provider } from "../lib";
import { useReauth } from "./reauth";

type Identity = { id: string; provider: string; email: string; createdAt: string };

const linkErrors: Record<string, string> = {
  identity_in_use: "That account is already linked to another Pulseward user.",
  oauth_failed: "Linking failed. Try again.",
};

export function LinkedAccountsPage() {
  const [params] = useSearchParams();
  const ids = useApi<{ identities: Identity[] }>("/api/v1/account/identities");
  const prov = useApi<{ providers: Provider[] }>("/api/v1/auth/providers");
  const providers = prov.data?.providers ?? [];
  const [removing, setRemoving] = useState<Identity | null>(null);
  const reauth = useReauth();
  // The server sends a stale session back with ?error=reauth_required; ?link names the provider to retry.
  const link = (id: string) => window.location.assign(oauthStart(id, { link: "1", redirect: `/account/linked?link=${encodeURIComponent(id)}` }));
  const retry = params.get("error") === "reauth_required" ? params.get("link") : null;
  useEffect(() => {
    if (retry) void reauth.ask(async () => link(retry));
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per redirect back
  }, [retry]);

  const label = (id: string) => providers.find((p) => p.id === id)?.label ?? id;
  const columns: Column<Identity>[] = [
    { id: "provider", header: "Provider", cell: (r) => label(r.provider), sortValue: (r) => label(r.provider) },
    { id: "email", header: "Email", cell: (r) => r.email || "–", sortValue: (r) => r.email || null, hideable: true },
    { id: "created", header: "Linked", cell: (r) => <RelativeTime date={r.createdAt} />, sortValue: (r) => r.createdAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (r) => (
        <Button size="sm" variant="ghost" onClick={() => setRemoving(r)}>
          Unlink
        </Button>
      ),
    },
  ];
  const error = retry ? null : params.get("error");

  return (
    <>
      {reauth.dialog}
      {error && <Alert tone="danger">{linkErrors[error] ?? "Linking failed."}</Alert>}
      <DataTable
        title="Linked accounts"
        description="Sign in with these providers instead of your password."
        label="Linked accounts"
        rows={ids.data?.identities ?? []}
        columns={columns}
        getRowId={(r) => r.id}
        state={ids.error || prov.error ? "error" : ids.data && prov.data ? "ready" : "loading"}
        error={(ids.error ?? prov.error)?.message}
        onRetry={() => {
          ids.reload();
          prov.reload();
        }}
        empty={{ title: "No linked accounts", description: "Link a provider below to sign in with it." }}
      />
      {providers.length > 0 && (
        <Panel title="Link an account">
          <div className="flex flex-wrap gap-2">
            {providers.map((p) => (
              <Button key={p.id} onClick={() => link(p.id)}>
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
          ids.reload();
        }}
      />
    </>
  );
}
