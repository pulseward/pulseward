import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Send } from "lucide-react";
import { api } from "@/kernel/api";
import { useAction, useApi } from "@/kernel/data";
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

/** The instance's SMTP server (PULSEWARD_SMTP_*): host and sender, and a test email to the admin's own address. */
function EmailPanel({ email }: { email: string }) {
  const res = useApi<{ enabled: boolean; host: string; from: string; openSignup?: boolean }>("/api/v1/auth/admin/mail");
  const [result, setResult] = useState<{ ok: boolean; error?: string } | null>(null);
  const act = useAction();
  const mail = res.data;
  const send = () => void act.run(async () => setResult(await api<{ ok: boolean; error?: string }>("/api/v1/auth/admin/mail/test", { method: "POST" })));
  return (
    <Panel
      title="Email"
      description="Invitations, password reset links and Email notification channels go out through this SMTP server."
      actions={
        mail?.enabled && (
          <Button size="sm" onClick={send} loading={act.busy}>
            <Send aria-hidden /> Send test email
          </Button>
        )
      }
    >
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {mail && !mail.enabled && mail.openSignup && (
        <Alert tone="warn" title="Open sign-up cannot verify addresses" className="mb-4">
          PULSEWARD_OPEN_SIGNUP is on, but without email nobody can prove an address is theirs: anyone can register someone else&apos;s address and accept the
          invitations sent to it, also past an organization&apos;s allowed email domains. Configure SMTP (then invitations need a verified address) or turn open
          sign-up off.
        </Alert>
      )}
      {mail && !mail.enabled && (
        <p className="text-ink-2">
          Not configured. Set PULSEWARD_SMTP_HOST and PULSEWARD_SMTP_FROM (plus username and password for your provider, see .env.example) and restart. Until then
          invitations show a link to pass on, "Forgot password?" is hidden and Email notification channels are not offered.
        </p>
      )}
      {mail?.enabled && (
        <div className="flex flex-col gap-4">
          <KeyValueList
            items={[
              { key: "SMTP server", value: mail.host, mono: true },
              { key: "Sender", value: mail.from },
            ]}
          />
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          {result && (
            <Alert tone={result.ok ? "ok" : "danger"} title={result.ok ? "Test email sent" : "Test email failed"}>
              {result.ok ? `Check the inbox of ${email}.` : result.error}
            </Alert>
          )}
        </div>
      )}
    </Panel>
  );
}

/** /account/admin: for instance admins, the SMTP status with a test email and the instance's users (disable, enable, password reset link). */
export function InstanceAdminPage() {
  const { user } = useSession();
  const res = useApi<{ users: AdminUser[]; truncated: boolean }>(user?.instanceAdmin ? "/api/v1/auth/admin/users" : null);
  const version = useApi<{ version: string }>(user?.instanceAdmin ? "/api/v1/version" : null).data?.version;
  const data = res.data;
  const [query, setQuery] = useState("");
  const [toggling, setToggling] = useState<AdminUser | null>(null);
  const [reset, setReset] = useState<{ user: AdminUser; url?: string; error?: string } | null>(null);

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
      sortValue: (u) => u.name,
    },
    { id: "email", header: "Email", cell: (u) => <Copyable value={u.email} what="email" />, sortValue: (u) => u.email, hideable: true },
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
      header: "Actions",
      actions: true,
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
        {version && ` Pulseward version ${version}.`}
      </p>
      <EmailPanel email={user.email} />
      {data?.truncated && <Alert tone="warn">Showing the newest 1000 users.</Alert>}
      <DataTable
        label="Users"
        title="Users"
        rows={data?.users ?? []}
        columns={columns}
        getRowId={(u) => u.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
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
          res.reload();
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
        {reset?.url && <CopyField showLabel label="Reset link" value={reset.url} />}
        {reset?.user.disabledAt && <Alert tone="warn">This user is disabled. Enable them in the list so they can sign in.</Alert>}
      </Dialog>
    </div>
  );
}
