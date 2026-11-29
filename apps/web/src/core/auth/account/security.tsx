// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import QRCode from "qrcode";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useAction } from "../lib";
import { useReauth } from "./reauth";

export function SecurityPage() {
  const [codes, setCodes] = useState<string[] | null>(null);
  return (
    <>
      <PasswordPanel />
      {codes ? <RecoveryCodes codes={codes} onDone={() => setCodes(null)} /> : <TwoFactorPanel onCodes={setCodes} />}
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
        <Field label="Current password" hint="Leave empty if you only signed in with a linked account so far." error={a.fields.currentPassword}>
          <Input type="password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
        </Field>
        <Field label="New password" hint="12 to 256 characters." error={a.fields.newPassword}>
          <Input type="password" autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
        </Field>
        {(user?.twoFactorEnabled || a.fields.code) && (
          <Field label="Authenticator or recovery code" hint="Needed when you set a password for the first time." error={a.fields.code}>
            <Input autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} />
          </Field>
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
  return (
    <Panel
      title="Two-factor authentication"
      description="Ask for a code from an authenticator app at every sign-in, also with linked accounts."
      actions={enabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Off</Badge>}
    >
      {enabled ? <ManageTwoFactor onCodes={onCodes} /> : <EnableTwoFactor onCodes={onCodes} />}
    </Panel>
  );
}

function EnableTwoFactor({ onCodes }: { onCodes: (c: string[]) => void }) {
  const session = useSession();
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
      onCodes(r.recoveryCodes);
      await session.refresh();
    });
  }

  if (!setup) {
    return (
      <div className="flex flex-col gap-4">
        {reauth.dialog}
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <div>
          <Button variant="primary" loading={a.busy} onClick={start}>
            Set up two-factor authentication
          </Button>
        </div>
      </div>
    );
  }
  return (
    <form onSubmit={enable} className="flex flex-col gap-5" noValidate>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <p className="text-ink-2">Scan the QR code with your authenticator app, or enter the key by hand. Then enter the 6-digit code it shows. Enabling it signs out your other sessions.</p>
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

function ManageTwoFactor({ onCodes }: { onCodes: (c: string[]) => void }) {
  const session = useSession();
  const [confirm, setConfirm] = useState(false);
  const [code, setCode] = useState("");
  const a = useAction();
  const reauth = useReauth();

  const regenerate = () =>
    reauth.guard(async () => {
      const r = await api<{ recoveryCodes: string[] }>("/api/v1/account/2fa/recovery-codes", { method: "POST" });
      onCodes(r.recoveryCodes);
    });

  function disable(e: FormEvent) {
    e.preventDefault();
    a.run(async () => {
      await api("/api/v1/account/2fa/disable", { method: "POST", body: { code } });
      await session.refresh();
    });
  }

  return (
    <div className="flex flex-col gap-6">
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
      <form onSubmit={disable} className="flex flex-col gap-5" noValidate>
        <p className="font-semibold text-ink">Disable two-factor authentication</p>
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <Field label="Authenticator or recovery code" error={a.fields.code}>
          <Input autoComplete="one-time-code" value={code} onChange={(e) => setCode(e.target.value)} />
        </Field>
        <div>
          <Button type="submit" variant="danger" loading={a.busy}>
            Disable two-factor authentication
          </Button>
        </div>
      </form>
    </div>
  );
}

function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  const text = codes.join("\n");
  function download() {
    const url = URL.createObjectURL(new Blob([`Pulseward recovery codes\n\n${text}\n`], { type: "text/plain" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = "pulseward-recovery-codes.txt";
    link.click();
    URL.revokeObjectURL(url);
  }
  return (
    <Panel
      title="Recovery codes"
      footer={
        <>
          <Button onClick={download}>Download</Button>
          <Button variant="primary" onClick={onDone}>
            I stored them safely
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        <Alert tone="warn">These codes are shown only once. Each one signs you in a single time when you cannot use your authenticator app.</Alert>
        <CodeBlock code={text} title="Recovery codes" />
      </div>
    </Panel>
  );
}
