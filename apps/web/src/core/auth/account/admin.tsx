import { useEffect, useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { useSession } from "@/kernel/context";

export type AdminUser = {
  id: string;
  email: string;
  name: string;
  avatarUrl: string | null;
  instanceAdmin: boolean;
  twoFactorEnabled: boolean;
  hasPassword: boolean;
  createdAt: string;
  lastSeenAt: string | null;
  disabledAt: string | null;
};

/** /account/admin: the instance's users for instance admins (disable, enable, password reset link). */
export function InstanceAdminPage() {
  const { user } = useSession();
  const [data, setData] = useState<{ users: AdminUser[]; truncated: boolean }>();
  const [error, setError] = useState<string>();
  const [n, setN] = useState(0);
  const [query, setQuery] = useState("");
  const [toggling, setToggling] = useState<AdminUser | null>(null);
  const [reset, setReset] = useState<{ user: AdminUser; url?: string; error?: string } | null>(null);

  useEffect(() => {
    if (!user?.instanceAdmin) return;
    const ac = new AbortController();
    api<{ users: AdminUser[]; truncated: boolean }>("/api/v1/auth/admin/users", { signal: ac.signal }).then(setData, (e: Error) => {
      if (!ac.signal.aborted) setError(e.message);
    });
    return () => ac.abort();
  }, [user?.instanceAdmin, n]);

  if (!user?.instanceAdmin) return <Alert tone="danger">Only instance administrators can see this page.</Alert>;

  const createLink = async (u: AdminUser) => {
    setReset({ user: u });
    try {
      const r = await api<{ url: string }>(`/api/v1/auth/admin/users/${u.id}/reset-link`, { method: "POST" });
      setReset({ user: u, url: r.url });
    } catch (e) {
      setReset({ user: u, error: (e as Error).message });
    }
  };

  const columns: Column<AdminUser>[] = [
    {
      id: "user",
      header: "User",
      cell: (u) => (
        <span className="flex flex-wrap items-center gap-2">
          <span>{u.id === user.id ? `${u.name} (you)` : u.name}</span>
          {u.instanceAdmin && <Badge tone="accent">Admin</Badge>}
        </span>
      ),
      subtitle: (u) => <Copyable value={u.email} what="email" />,
      sortValue: (u) => `${u.name} ${u.email}`,
    },
    {
      id: "status",
      header: "Status",
      cell: (u) => (u.disabledAt ? <Badge tone="danger">Disabled</Badge> : <Badge tone="ok">Active</Badge>),
      sortValue: (u) => (u.disabledAt ? 1 : 0),
      hideable: true,
    },
    {
      id: "2fa",
      header: "Two-factor",
      cell: (u) => (u.twoFactorEnabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Off</Badge>),
      sortValue: (u) => (u.twoFactorEnabled ? 1 : 0),
      hideable: true,
    },
    {
      id: "seen",
      header: "Last active",
      cell: (u) => (u.lastSeenAt ? <RelativeTime date={u.lastSeenAt} /> : <span className="text-ink-3">Never</span>),
      sortValue: (u) => u.lastSeenAt,
      firstSort: "desc",
      hideable: true,
    },
    { id: "created", header: "Created", cell: (u) => <RelativeTime date={u.createdAt} />, sortValue: (u) => u.createdAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "",
      cell: (u) => (
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={() => void createLink(u)}>
            Reset link
          </Button>
          {u.id !== user.id && (
            <Button size="sm" variant="ghost" onClick={() => setToggling(u)}>
              {u.disabledAt ? "Enable" : "Disable"}
            </Button>
          )}
        </div>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-4">
      <p className="text-ink-2">
        Every user of this Pulseward instance. Disabling signs a user out everywhere and blocks sign-in; their organization memberships stay.
        What happened to a member's account shows up in each organization's audit log.
      </p>
      {data?.truncated && <Alert tone="warn">Showing the newest 1000 users.</Alert>}
      <DataTable
        label="Users"
        title="Users"
        rows={data?.users ?? []}
        columns={columns}
        getRowId={(u) => u.id}
        state={error ? "error" : data ? "ready" : "loading"}
        error={error}
        onRetry={() => {
          setError(undefined);
          setN((x) => x + 1);
        }}
        globalFilter={query}
        toolbar={<FilterBar query={query} onQueryChange={setQuery} placeholder="Search name or email" />}
      />
      <ConfirmDialog
        open={toggling !== null}
        onOpenChange={(o) => !o && setToggling(null)}
        title={toggling?.disabledAt ? `Enable ${toggling.name}?` : `Disable ${toggling?.name ?? "user"}?`}
        description={
          toggling?.disabledAt
            ? "They can sign in again with their existing methods."
            : "They are signed out on every device and cannot sign in until you enable them again."
        }
        confirmLabel={toggling?.disabledAt ? "Enable user" : "Disable user"}
        onConfirm={async () => {
          if (!toggling) return;
          await api(`/api/v1/auth/admin/users/${toggling.id}/${toggling.disabledAt ? "enable" : "disable"}`, { method: "POST" });
          setToggling(null);
          setN((x) => x + 1);
        }}
      />
      <Dialog
        open={reset !== null}
        onOpenChange={(o) => !o && setReset(null)}
        title={`Password reset link for ${reset?.user.name ?? ""}`}
        description="Single use, valid for one hour. Setting a password signs them out everywhere. Send it over a channel you trust."
        footer={
          <Button variant="primary" onClick={() => setReset(null)}>
            Done
          </Button>
        }
      >
        {reset?.error && <Alert tone="danger">{reset.error}</Alert>}
        {reset?.url && <CopyField label="Reset link" value={reset.url} />}
        {reset?.user.disabledAt && <Alert tone="warn">This user is disabled. Enable them in the list so they can sign in.</Alert>}
      </Dialog>
    </div>
  );
}
