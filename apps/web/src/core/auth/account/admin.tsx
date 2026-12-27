// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { Panel } from "@a31labs/rax/panel";
import { PasswordInput } from "@a31labs/rax/password-input";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Select } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { Send } from "lucide-react";
import { api, ApiError } from "@/kernel/api";
import { useAction, useApi } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { useSession } from "@/kernel/context";
import { textLink } from "@/kernel/entity-link";
import { fmtDateTime } from "@/kernel/format";
import { OrgLimitsTable } from "@/core/usage/admin";
import { StoragePanel } from "@/core/usage/storage";
import { useReauth } from "./reauth";
import { SettingsPanels } from "./settings";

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

type MailSettings = {
  enabled: boolean;
  env: boolean;
  host: string;
  port: number;
  username: string;
  hasPassword: boolean;
  from: string;
  tls: string;
  openSignup?: boolean;
};

const tlsItems = [
  { value: "", label: "Automatic (TLS on 465, else STARTTLS)" },
  { value: "starttls", label: "STARTTLS" },
  { value: "tls", label: "TLS" },
  { value: "none", label: "None (local relay only)" },
];

type InstanceSettings = { instanceName: { value: string; updatedAt: string | null; updatedBy: string | null } };

/** The instance's own name, to tell several installed instances apart. */
function NamePanel() {
  const res = useApi<InstanceSettings>("/api/v1/auth/admin/settings");
  const name = res.data?.instanceName;
  return (
    <Panel title="Instance name" description="The name of the installed app and in the browser tab, to tell several instances apart. The sign-in page shows it too.">
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {!name && !res.error && <Skeleton width="100%" className="h-24" />}
      {name && <NameForm key={name.updatedAt} name={name} onSaved={res.reload} />}
    </Panel>
  );
}

function NameForm({ name, onSaved }: { name: InstanceSettings["instanceName"]; onSaved: () => void }) {
  const [value, setValue] = useState(name.value);
  const act = useAction();
  const toast = useToast();
  const save = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await api("/api/v1/auth/admin/settings", { method: "PUT", body: { instanceName: value } });
      toast.show({ title: "Instance name saved", description: "Reload the page to see it. An app that is already installed may need to be installed again.", tone: "ok" });
      onSaved();
    });
  };
  return (
    <form onSubmit={save} className="flex flex-col gap-4" noValidate>
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      <Field label="Name" error={act.field("instanceName")} hint="Phones cut long names under the icon, often after about 12 characters. Empty: Pulseward.">
        <Input value={value} onChange={(e) => setValue(e.target.value)} maxLength={40} placeholder="Pulseward" autoComplete="off" />
      </Field>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-sm text-ink-2">
          {name.updatedAt && (
            <>
              Changed <RelativeTime date={name.updatedAt} />
              {name.updatedBy && ` by ${name.updatedBy}`}
            </>
          )}
        </span>
        <Button variant="primary" type="submit" loading={act.busy} disabled={value.trim() === name.value}>
          Save
        </Button>
      </div>
    </form>
  );
}

/**
 * The instance's SMTP server: set here, or by PULSEWARD_SMTP_* (then read-only, for automated
 * rollouts). Test email to the admin's own address.
 */
function EmailPanel({ email }: { email: string }) {
  const res = useApi<MailSettings>("/api/v1/auth/admin/mail");
  const mail = res.data;
  return (
    <Panel title="Email" description="Invitations, password reset links, address verification and Email notification channels go out through this SMTP server.">
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {!mail && !res.error && <Skeleton width="100%" className="h-48" />}
      {mail && <EmailForm key={JSON.stringify(mail)} mail={mail} email={email} onSaved={res.reload} />}
    </Panel>
  );
}

function EmailForm({ mail, email, onSaved }: { mail: MailSettings; email: string; onSaved: () => void }) {
  const [host, setHost] = useState(mail.host);
  const [port, setPort] = useState(mail.enabled ? String(mail.port) : "587");
  const [tls, setTls] = useState(mail.enabled ? mail.tls : "");
  const [username, setUsername] = useState(mail.username);
  const [password, setPassword] = useState("");
  const [from, setFrom] = useState(mail.from);
  const [result, setResult] = useState<{ ok: boolean; error?: string } | null>(null);
  const act = useAction();
  const test = useAction();
  const reauth = useReauth();
  const locked = mail.env;

  const save = (e: FormEvent) => {
    e.preventDefault();
    setResult(null);
    void act.run(() =>
      reauth.guard(async () => {
        await api("/api/v1/auth/admin/mail", { method: "PUT", body: { host, port: Number(port) || 0, tls, username, password, from } });
        onSaved();
      }),
    );
  };
  const send = () => void test.run(async () => setResult(await api<{ ok: boolean; error?: string }>("/api/v1/auth/admin/mail/test", { method: "POST" })));

  return (
    <form onSubmit={save} className="flex flex-col gap-4" noValidate>
      {locked && (
        <Alert tone="info" title="Set by the environment">
          This instance reads its SMTP server from the PULSEWARD_SMTP_* environment variables. Change them there and restart.
        </Alert>
      )}
      {!mail.enabled && mail.openSignup && (
        <Alert tone="warn" title="Open sign-up cannot verify addresses">
          PULSEWARD_OPEN_SIGNUP is on, but without email nobody can prove an address is theirs: anyone can register someone else&apos;s address and accept the
          invitations sent to it, also past an organization&apos;s allowed email domains. Configure SMTP (then invitations need a verified address) or turn open
          sign-up off.
        </Alert>
      )}
      {!mail.enabled && !locked && (
        <p className="text-ink-2">
          Not configured. Until it is, invitations show a link to pass on, &quot;Forgot password?&quot; is hidden and Email notification channels are not offered.
          Any SMTP provider works (Resend, Brevo, Postmark, Amazon SES, your own server); the sender must be verified there.
        </p>
      )}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
        <Field label="SMTP server" error={act.field("host")}>
          <Input value={host} onChange={(e) => setHost(e.target.value)} placeholder="smtp.example.com" disabled={locked} autoComplete="off" />
        </Field>
        <Field label="Port" error={act.field("port")}>
          <Input value={port} onChange={(e) => setPort(e.target.value)} inputMode="numeric" disabled={locked} />
        </Field>
      </div>
      <Field label="Encryption" error={act.field("tls")}>
        <Select value={tls} onValueChange={(v) => setTls(v)} items={tlsItems} disabled={locked} />
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Username" error={act.field("username")}>
          <Input value={username} onChange={(e) => setUsername(e.target.value)} disabled={locked} autoComplete="off" />
        </Field>
        <Field label="Password" error={act.field("password")} hint={mail.hasPassword && !locked ? "Stored. Leave empty to keep it." : undefined}>
          <PasswordInput value={password} onChange={(e) => setPassword(e.target.value)} disabled={locked} autoComplete="new-password" />
        </Field>
      </div>
      <Field label="Sender" error={act.field("from")} hint='"alerts@example.com" or "Pulseward <alerts@example.com>"'>
        <Input value={from} onChange={(e) => setFrom(e.target.value)} disabled={locked} />
      </Field>
      {test.message && <Alert tone="danger">{test.message}</Alert>}
      {result && (
        <Alert tone={result.ok ? "ok" : "danger"} title={result.ok ? "Test email sent" : "Test email failed"}>
          {result.ok ? `Check the inbox of ${email}.` : result.error}
        </Alert>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        {mail.enabled && (
          <Button onClick={send} loading={test.busy}>
            <Send aria-hidden /> Send test email
          </Button>
        )}
        {!locked && (
          <Button variant="primary" type="submit" loading={act.busy}>
            {host.trim() === "" && mail.enabled ? "Turn off email" : "Save"}
          </Button>
        )}
      </div>
      {reauth.dialog}
    </form>
  );
}

type GeoStatus = {
  mode: "download" | "env" | "off";
  databases: { type: string; built: string }[];
  checkedAt?: string;
  error?: string;
  running: boolean;
};

/** IP geolocation: DB-IP Lite downloaded monthly by default, or the files of PULSEWARD_GEOIP_DB (read-only here). */
function GeoPanel() {
  const res = useApi<GeoStatus>("/api/v1/auth/admin/geoip");
  const act = useAction();
  const geo = res.data;
  const check = () =>
    void act.run(async () => {
      await api("/api/v1/auth/admin/geoip/check", { method: "POST" });
      setTimeout(res.reload, 3000);
    });
  return (
    <Panel
      title="IP geolocation"
      description="Countries, cities and networks of client IPs in Errors, Security and on IP pages."
      actions={
        geo?.mode === "download" && (
          <Button size="sm" onClick={check} loading={act.busy || geo.running}>
            Check for update
          </Button>
        )
      }
    >
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      {!geo && !res.error && <Skeleton width="100%" className="h-24" />}
      {geo && (
        <div className="flex flex-col gap-4">
          {geo.mode === "download" && (
            <p className="text-ink-2">
              Pulseward downloads the free DB-IP Lite databases (CC BY 4.0) from db-ip.com and updates them monthly. Set PULSEWARD_GEOIP_DB=off to turn this off,
              or to your own .mmdb files (e.g. MaxMind GeoLite2) to use those.
            </p>
          )}
          {geo.mode === "env" && (
            <Alert tone="info" title="Set by the environment">
              This instance uses the databases named in PULSEWARD_GEOIP_DB. Update those files and restart to load new ones.
            </Alert>
          )}
          {geo.mode === "off" && <p className="text-ink-2">Turned off by PULSEWARD_GEOIP_DB=off. Geo fields stay empty.</p>}
          {geo.error && <Alert tone="warn" title="Last update failed">{geo.error}</Alert>}
          {geo.mode !== "off" && (
            <KeyValueList
              items={[
                ...(geo.databases.length
                  ? geo.databases.map((d) => ({ key: d.type || "Database", value: `Built ${fmtDateTime(d.built)}` }))
                  : [{ key: "Databases", value: geo.running ? "Downloading..." : "None loaded yet" }]),
                ...(geo.checkedAt ? [{ key: "Last check", value: <RelativeTime date={geo.checkedAt} /> }] : []),
              ]}
            />
          )}
        </div>
      )}
    </Panel>
  );
}

/** GET /api/v1/version as an instance admin sees it (core/shell's SidebarFooter reads the same). */
type VersionInfo = { version: string; latest?: string; latestUrl?: string; updateAvailable?: boolean };

/** /account/admin: for instance admins, the instance name, the products' instance settings, the SMTP settings with a test email and the instance's users (disable, enable, admin role, password reset link). */
export function InstanceAdminPage() {
  const { user, refresh } = useSession();
  const res = useApi<{ users: AdminUser[]; truncated: boolean }>(user?.instanceAdmin ? "/api/v1/auth/admin/users" : null);
  const versionInfo = useApi<VersionInfo>(user?.instanceAdmin ? "/api/v1/version" : null).data;
  const version = versionInfo?.version;
  const data = res.data;
  const [query, setQuery] = useState("");
  const [toggling, setToggling] = useState<AdminUser | null>(null);
  const [granting, setGranting] = useState<AdminUser | null>(null);
  const reauth = useReauth();
  const [reset, setReset] = useState<{ user: AdminUser; url?: string; error?: string } | null>(null);

  if (!user?.instanceAdmin) return <Alert tone="danger">Only instance administrators can see this page.</Alert>;

  const createLink = (u: AdminUser) =>
    reauth.guard(async () => {
      setReset({ user: u });
      try {
        const r = await api<{ url: string }>(`/api/v1/auth/admin/users/${u.id}/reset-link`, { method: "POST" });
        setReset({ user: u, url: r.url });
      } catch (e) {
        const confirm = e instanceof ApiError && e.code === "reauth_required";
        setReset(confirm ? null : { user: u, error: (e as Error).message });
        if (confirm) throw e; // the guard asks, then runs this again
      }
    });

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
    { id: "email", header: "Email", cell: (u) => <Copyable value={u.email} what="email" />, sortValue: (u) => u.email, hideable: true, hideBelow: "md" },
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
      hideBelow: "md",
    },
    {
      id: "seen",
      header: "Last active",
      cell: (u) => (u.lastSeenAt ? <RelativeTime date={u.lastSeenAt} /> : <span className="text-ink-3">Never</span>),
      sortValue: (u) => u.lastSeenAt,
      firstSort: "desc",
      hideable: true,
      hideBelow: "sm",
    },
    { id: "created", header: "Created", cell: (u) => <RelativeTime date={u.createdAt} />, sortValue: (u) => u.createdAt, firstSort: "desc", hideable: true, hideBelow: "lg" },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (u) => (
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={() => void createLink(u)}>
            Reset link
          </Button>
          <Button size="sm" variant="ghost" onClick={() => setGranting(u)}>
            {u.instanceAdmin ? "Remove admin" : "Make admin"}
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
      {versionInfo?.updateAvailable && versionInfo.latestUrl && (
        <Alert tone="info" title={`Pulseward ${versionInfo.latest} is available`}>
          This instance runs {version}.{" "}
          <a href={versionInfo.latestUrl} target="_blank" rel="noreferrer" className={textLink}>
            Read the release notes
          </a>{" "}
          before upgrading.
        </Alert>
      )}
      <div className="flex max-w-3xl flex-col gap-4">
        <NamePanel />
        <SettingsPanels />
        <EmailPanel email={user.email} />
        <GeoPanel />
      </div>
      <OrgLimitsTable />
      <StoragePanel />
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
      {reauth.dialog}
      <ConfirmDialog
        open={granting !== null}
        onOpenChange={(o) => !o && setGranting(null)}
        title={granting?.instanceAdmin ? `Remove ${granting.name} as instance admin?` : `Make ${granting?.name ?? "user"} an instance admin?`}
        description={
          granting?.instanceAdmin
            ? granting.id === user.id
              ? "You lose access to this page at once. Another instance admin can give it back."
              : "They lose access to this page at once. The last enabled admin cannot be removed."
            : "They can manage every user, the email settings and the organizations' limits of this instance."
        }
        confirmLabel={granting?.instanceAdmin ? "Remove admin" : "Make admin"}
        onConfirm={async () => {
          if (!granting) return;
          const target = granting;
          await reauth.guard(async () => {
            await api(`/api/v1/auth/admin/users/${target.id}/admin`, { method: "POST", body: { admin: !target.instanceAdmin } });
            if (target.id === user.id) await refresh();
            else res.reload();
          });
          setGranting(null);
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
        {reset && !reset.url && !reset.error && <Skeleton width="100%" className="h-10" />}
        {reset?.error && <Alert tone="danger">{reset.error}</Alert>}
        {reset?.url && <CopyField showLabel label="Reset link" value={reset.url} />}
        {reset?.user.disabledAt && <Alert tone="warn">This user is disabled. Enable them in the list so they can sign in.</Alert>}
      </Dialog>
    </div>
  );
}
