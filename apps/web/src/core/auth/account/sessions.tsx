import { useCallback, useEffect, useState } from "react";
import { useNavigate } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";

type Session = { id: string; current: boolean; createdAt: string; lastSeenAt: string; userAgent: string; method: string };

/** "password" / "oauth:google" as shown to people; "" for sessions from before methods were recorded. */
export const methodLabel = (m: string) => (m === "password" ? "Password" : m.startsWith("oauth:") ? m.slice(6) : "Unknown");

export function SessionsPage() {
  const session = useSession();
  const navigate = useNavigate();
  const [rows, setRows] = useState<Session[]>([]);
  const [state, setState] = useState<"loading" | "ready" | "error">("loading");
  const [busy, setBusy] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setRows((await api<{ sessions: Session[] }>("/api/v1/account/sessions")).sessions);
      setState("ready");
    } catch {
      setState("error");
    }
  }, []);
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- initial fetch; setState runs after the await
    load();
  }, [load]);

  async function revoke(s: Session) {
    setBusy(s.id);
    try {
      await api(`/api/v1/account/sessions/${s.id}`, { method: "DELETE" });
      if (s.current) {
        await session.refresh();
        navigate("/login", { replace: true });
        return;
      }
      await load();
    } finally {
      setBusy(null);
    }
  }

  const columns: Column<Session>[] = [
    {
      id: "device",
      header: "Device",
      cell: (r) => (
        <span className="flex flex-wrap items-center gap-2">
          <span className="break-all">{r.userAgent || "Unknown device"}</span>
          {r.current && <Badge tone="accent">This device</Badge>}
        </span>
      ),
      sortValue: (r) => r.userAgent,
    },
    { id: "method", header: "Signed in with", cell: (r) => methodLabel(r.method), sortValue: (r) => methodLabel(r.method), hideable: true },
    { id: "lastSeen", header: "Last active", cell: (r) => <RelativeTime date={r.lastSeenAt} />, sortValue: (r) => r.lastSeenAt, firstSort: "desc", hideable: true },
    { id: "created", header: "Signed in", cell: (r) => <RelativeTime date={r.createdAt} />, sortValue: (r) => r.createdAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "",
      cell: (r) => (
        <Button size="sm" variant="ghost" loading={busy === r.id} onClick={() => revoke(r)}>
          {r.current ? "Sign out" : "Revoke"}
        </Button>
      ),
    },
  ];

  return (
    <DataTable
      title="Sessions"
      description="Devices signed in to your account. Revoke any you do not recognise."
      label="Sessions"
      rows={rows}
      columns={columns}
      getRowId={(r) => r.id}
      state={state}
      error="Could not load sessions."
      onRetry={load}
    />
  );
}
