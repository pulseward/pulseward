// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useRef, useState, type FormEvent } from "react";
import QRCode from "qrcode";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { useAction } from "../lib";
import { createPasskey, passkeysAvailable } from "../passkeys";
import { RecoveryCodes } from "../recovery-codes";
import { useReauth } from "./reauth";

export function SecurityPage() {
  const [codes, setCodes] = useState<string[] | null>(null);
  return (
    <>
      <PasswordPanel />
      {codes ? <RecoveryCodes codes={codes} onDone={() => setCodes(null)} /> : <TwoFactorPanel onCodes={setCodes} />}
      <PasskeysPanel onCodes={setCodes} />
    </>
  );
}

function PasswordPanel() {
  const { user } = useSession();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [code, setCode] = useState("");
  const toast = useToast();
  const a = useAction();
  const reauth = useReauth();
  function submit(e: FormEvent) {
    e.preventDefault();
    // A first password without 2FA asks a stale session to confirm first.
    a.run(() =>
      reauth.guard(async () => {
        await api("/api/v1/account/password", {
          method: "POST",
          body: { currentPassword: current || undefined, newPassword: next, code: code || undefined },
        });
        setCurrent("");
        setNext("");
        setCode("");
        toast.show({ title: "Password changed", description: "Other sessions were signed out.", tone: "ok" });
      }),
    );
  }
  return (
    <Panel title="Password" description="Changing the password signs out all your other sessions.">
      {reauth.dialog}
      <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <Field label="Current password" hint="Leave empty if your account has no password yet." error={a.fields.currentPassword}>
          <Input type="password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
        </Field>
        <Field label="New password" hint="12 to 256 characters." error={a.fields.newPassword}>
          <Input type="password" autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
        </Field>
        {(user?.totpEnabled || a.fields.code) && (
          <div className="flex flex-col gap-2">
            <Field label="Authenticator code" hint="Needed when you set a password for the first time." error={a.fields.code}>
              <Input autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} />
            </Field>
            <p className="text-ink-2">One of your recovery codes works too.</p>
          </div>
        )}
        <div>
          <Button type="submit" variant="primary" loading={a.busy}>
            Change password
          </Button>
        </div>
      </form>
    </Panel>
  );
}

function TwoFactorPanel({ onCodes }: { onCodes: (c: string[]) => void }) {
  const session = useSession();
  const enabled = session.user?.twoFactorEnabled ?? false;
  const totp = session.user?.totpEnabled ?? false;
  const panel = useRef<HTMLElement>(null);
  return (
    <Panel
      ref={panel}
      tabIndex={-1}
      title="Two-factor authentication"
      description={
        session.user?.hasPasskey
          ? "Ask for a passkey or a code from an authenticator app after a password or linked-account sign-in."
          : "Ask for a code from an authenticator app at every sign-in, also with linked accounts."
      }
      actions={enabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Off</Badge>}
    >
      <div className="flex flex-col gap-6">
        {enabled && <RegenerateCodes onCodes={onCodes} />}
        {totp ? <RemoveTotp onRemoved={() => panel.current?.focus()} /> : <EnableTwoFactor onCodes={onCodes} onAdded={() => panel.current?.focus()} />}
      </div>
    </Panel>
  );
}

function EnableTwoFactor({ onCodes, onAdded }: { onCodes: (c: string[]) => void; onAdded: () => void }) {
  const session = useSession();
  const toast = useToast();
  const enabled = session.user?.twoFactorEnabled ?? false;
  const [setup, setSetup] = useState<{ secret: string; qr: string } | null>(null);
  const [code, setCode] = useState("");
  const a = useAction();
  const reauth = useReauth();

  const start = () =>
    a.run(() =>
      reauth.guard(async () => {
        const r = await api<{ secret: string; otpauthUrl: string }>("/api/v1/account/2fa/setup", { method: "POST" });
        setSetup({ secret: r.secret, qr: await QRCode.toDataURL(r.otpauthUrl, { margin: 1, width: 192 }) });
      }),
    );

  function enable(e: FormEvent) {
    e.preventDefault();
    a.run(async () => {
      const r = await api<{ recoveryCodes: string[] }>("/api/v1/account/2fa/enable", { method: "POST", body: { code } });
      // Empty when a passkey already turned two-factor authentication on.
      if (r.recoveryCodes.length) onCodes(r.recoveryCodes);
      await session.refresh();
      if (!r.recoveryCodes.length) {
        // This form goes away and the badge does not change: say so, and keep focus on the panel.
        toast.show({ title: "Authenticator app added", tone: "ok", duration: 4000 });
        onAdded();
      }
    });
  }

  if (!setup) {
    return (
      <div className="flex flex-col gap-4">
        {reauth.dialog}
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <div>
          <Button variant={enabled ? "secondary" : "primary"} loading={a.busy} onClick={start}>
            {enabled ? "Add an authenticator app" : "Set up two-factor authentication"}
          </Button>
        </div>
      </div>
    );
  }
  return (
    <form onSubmit={enable} className="flex flex-col gap-5" noValidate>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <p className="text-ink-2">Scan the QR code with your authenticator app, or enter the key by hand. Then enter the 6-digit code it shows.{!session.user?.twoFactorEnabled && " Enabling it signs out your other sessions."}</p>
      <img src={setup.qr} alt="QR code for your authenticator app" width={192} height={192} className="rounded-ctl bg-surface" />
      <CopyField showLabel label="Setup key" value={setup.secret} />
      <Field label="Code" error={a.fields.code}>
        <Input autoComplete="one-time-code" inputMode="numeric" maxLength={6} value={code} onChange={(e) => setCode(e.target.value)} />
      </Field>
      <div>
        <Button type="submit" variant="primary" loading={a.busy}>
          Enable
        </Button>
      </div>
    </form>
  );
}

function RegenerateCodes({ onCodes }: { onCodes: (c: string[]) => void }) {
  const [confirm, setConfirm] = useState(false);
  const reauth = useReauth();

  const regenerate = () =>
    reauth.guard(async () => {
      const r = await api<{ recoveryCodes: string[] }>("/api/v1/account/2fa/recovery-codes", { method: "POST" });
      onCodes(r.recoveryCodes);
    });

  return (
    <div className="flex flex-wrap items-center gap-3">
      {reauth.dialog}
      <Button onClick={() => setConfirm(true)}>Generate new recovery codes</Button>
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title="Generate new recovery codes?"
        description="Your current recovery codes stop working. Store the new ones somewhere safe."
        confirmLabel="Generate codes"
        onConfirm={regenerate}
      />
    </div>
  );
}

function RemoveTotp({ onRemoved }: { onRemoved: () => void }) {
  const session = useSession();
  const toast = useToast();
  const [code, setCode] = useState("");
  const a = useAction();
  // With a passkey left, two-factor authentication stays on.
  const hasPasskey = session.user?.hasPasskey;
  const title = hasPasskey ? "Remove authenticator app" : "Disable two-factor authentication";

  function disable(e: FormEvent) {
    e.preventDefault();
    a.run(async () => {
      await api("/api/v1/account/2fa/disable", { method: "POST", body: { code } });
      await session.refresh();
      // This form goes away: say what happened, and keep focus on the panel.
      toast.show({ title: hasPasskey ? "Authenticator app removed" : "Two-factor authentication disabled", tone: "ok", duration: 4000 });
      onRemoved();
    });
  }

  return (
    <form onSubmit={disable} className="flex flex-col gap-5" noValidate>
      <h3 className="font-semibold text-ink">{title}</h3>
      <p className="text-ink-2">Enter a code from your authenticator app, or one of your recovery codes.</p>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <Field label="Authenticator code" error={a.fields.code}>
        <Input autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} />
      </Field>
      <div>
        <Button type="submit" variant="danger" loading={a.busy}>
          {title}
        </Button>
      </div>
    </form>
  );
}

type Passkey = { id: string; name: string; createdAt: string; lastUsedAt: string | null };

function PasskeysPanel({ onCodes }: { onCodes: (c: string[]) => void }) {
  const providers = useApi<{ passkeyOrigin?: string }>("/api/v1/auth/providers");
  return passkeysAvailable(providers.data?.passkeyOrigin) ? <Passkeys onCodes={onCodes} /> : null;
}

function Passkeys({ onCodes }: { onCodes: (c: string[]) => void }) {
  const session = useSession();
  const list = useApi<{ passkeys: Passkey[] }>("/api/v1/account/passkeys");
  const [name, setName] = useState("");
  const [removing, setRemoving] = useState<Passkey | null>(null);
  const table = useRef<HTMLElement>(null);
  const removed = useRef(false);
  const toast = useToast();
  const a = useAction();
  const reauth = useReauth();
  // Once the dialog has closed: the button that opened it goes away with its row.
  useEffect(() => {
    if (removing || !removed.current) return;
    removed.current = false;
    table.current?.focus();
  }, [removing]);

  function add(e: FormEvent) {
    e.preventDefault();
    // The whole ceremony runs again after confirming: a passkey confirmation replaces the challenge cookie.
    a.run(() =>
      reauth.guard(async () => {
        const passkey = await createPasskey("/api/v1/account/passkeys/options", { name });
        const r = await api<{ recoveryCodes: string[] }>("/api/v1/account/passkeys", { method: "POST", body: { name, passkey } });
        setName("");
        list.reload();
        await session.refresh();
        if (r.recoveryCodes.length) onCodes(r.recoveryCodes);
        else toast.show({ title: "Passkey added", tone: "ok", duration: 4000 });
      }),
    );
  }

  const lastFactor = list.data?.passkeys.length === 1 && !session.user?.totpEnabled;
  const columns: Column<Passkey>[] = [
    { id: "name", header: "Name", wrap: true, cell: (r) => <span className="block max-w-xs wrap-anywhere">{r.name}</span>, sortValue: (r) => r.name },
    { id: "created", header: "Added", cell: (r) => <RelativeTime date={r.createdAt} />, sortValue: (r) => r.createdAt, firstSort: "desc", hideable: true, hideBelow: "md" },
    {
      id: "used",
      header: "Last used",
      cell: (r) => (r.lastUsedAt ? <RelativeTime date={r.lastUsedAt} /> : "Never"),
      sortValue: (r) => r.lastUsedAt,
      firstSort: "desc",
      hideable: true,
    },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (r) => (
        <Button size="sm" variant="ghost" onClick={() => setRemoving(r)}>
          Remove
        </Button>
      ),
    },
  ];

  return (
    <>
      {reauth.dialog}
      <DataTable
        ref={table}
        tabIndex={-1}
        title="Passkeys"
        description="Sign in with your device or password manager, or use it as your second factor."
        label="Passkeys"
        rows={list.data?.passkeys ?? []}
        columns={columns}
        getRowId={(r) => r.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        empty={{ title: "No passkeys", description: "Add one below." }}
      />
      <Panel title="Add a passkey">
        <form onSubmit={add} className="flex flex-col gap-5" noValidate>
          {a.message && <Alert tone="danger">{a.message}</Alert>}
          {!session.user?.twoFactorEnabled && (
            <p className="text-ink-2">
              Your first passkey turns on two-factor authentication: password and provider sign-ins then also ask for it. You get recovery codes, and your other
              sessions are signed out.
            </p>
          )}
          <Field label="Name" hint="To tell your passkeys apart, for example the device." error={a.fields.name}>
            <Input value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <div>
            <Button type="submit" variant="primary" loading={a.busy}>
              Add passkey
            </Button>
          </div>
        </form>
      </Panel>
      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(o) => !o && setRemoving(null)}
        title={`Remove ${removing?.name ?? ""}?`}
        description={
          lastFactor
            ? "You can no longer sign in with this passkey. It is your last second factor: two-factor authentication turns off and your recovery codes stop working."
            : "You can no longer sign in with this passkey."
        }
        confirmLabel="Remove passkey"
        onConfirm={() =>
          reauth.guard(async () => {
            await api(`/api/v1/account/passkeys/${removing!.id}`, { method: "DELETE" });
            list.reload();
            await session.refresh();
            removed.current = true;
            toast.show({ title: "Passkey removed", tone: "ok", duration: 4000 });
          })
        }
      />
    </>
  );
}
