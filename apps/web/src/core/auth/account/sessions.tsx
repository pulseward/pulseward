// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useAction, useApi } from "@/kernel/data";

type Session = { id: string; current: boolean; createdAt: string; lastSeenAt: string; userAgent: string; device: string; method: string };

/** "password" / "passkey" / "oauth:google" as shown to people; "" for sessions from before methods were recorded. */
const methodLabel = (m: string) => (m === "password" ? "Password" : m === "passkey" ? "Passkey" : m.startsWith("oauth:") ? m.slice(6) : "Unknown");

export function SessionsPage() {
  const session = useSession();
  const navigate = useNavigate();
  const res = useApi<{ sessions: Session[] }>("/api/v1/account/sessions");
  const act = useAction();
  const toast = useToast();

  const revoke = (s: Session) =>
    void act.run(async () => {
      await api(`/api/v1/account/sessions/${s.id}`, { method: "DELETE" });
      if (s.current) {
        await session.refresh();
        navigate("/login", { replace: true });
        return;
      }
      res.reload();
    }, s.id);

  const others = (res.data?.sessions ?? []).filter((s) => !s.current).length;
  const revokeOthers = () =>
    void act.run(async () => {
      await api("/api/v1/account/sessions", { method: "DELETE" });
      toast.show({ title: "Other sessions signed out", tone: "ok", duration: 4000 });
      res.reload();
    }, "others");

  const columns: Column<Session>[] = [
    {
      id: "device",
      header: "Device",
      wrap: true,
      cell: (r) => (
        <span className="flex flex-wrap items-center gap-2">
          <span title={r.userAgent || undefined}>{r.device || "Unknown device"}</span>
          {r.current && <Badge tone="accent">This device</Badge>}
        </span>
      ),
      sortValue: (r) => r.device,
    },
    { id: "method", header: "Signed in with", cell: (r) => methodLabel(r.method), sortValue: (r) => methodLabel(r.method), hideable: true, hideBelow: "md" },
    { id: "lastSeen", header: "Last active", cell: (r) => <RelativeTime date={r.lastSeenAt} />, sortValue: (r) => r.lastSeenAt, firstSort: "desc", hideable: true },
    { id: "created", header: "Signed in", cell: (r) => <RelativeTime date={r.createdAt} />, sortValue: (r) => r.createdAt, firstSort: "desc", hideable: true, hideBelow: "md" },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (r) => (
        <Button size="sm" variant="ghost" loading={act.running === r.id} onClick={() => revoke(r)}>
          {r.current ? "Sign out" : "Revoke"}
        </Button>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-3">
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      <DataTable
      title="Sessions"
      description="Devices signed in to your account. Revoke any you do not recognise."
      label="Sessions"
      actions={
        others > 0 && (
          <Button loading={act.running === "others"} onClick={revokeOthers}>
            Sign out all other sessions
          </Button>
        )
      }
      rows={res.data?.sessions ?? []}
      columns={columns}
      getRowId={(r) => r.id}
      state={res.state}
      error={res.error?.message}
      onRetry={res.reload}
      />
    </div>
  );
}
