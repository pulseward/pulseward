// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { useAction } from "../lib";
import { useReauth } from "./reauth";

/** Shown while the address is unverified and email is configured: the sign-up link, sent again on request. */
function VerifyEmailNotice({ email }: { email: string }) {
  const providers = useApi<{ emailVerification?: boolean }>("/api/v1/auth/providers");
  const [sent, setSent] = useState(false);
  const a = useAction();
  if (!providers.data?.emailVerification) return null;
  const resend = () =>
    a.run(async () => {
      await api("/api/v1/account/verify-email", { method: "POST" });
      setSent(true);
    });
  return (
    <Alert tone="warn" title="Verify your email address">
      <div className="flex flex-col gap-3">
        <p>
          We sent a link to {email}. Open it to verify the address: you need a verified address to accept invitations to organizations. The link is valid for 24
          hours.
        </p>
        {a.message && <p className="text-danger-ink">{a.message}</p>}
        {sent ? (
          <p>A new link is on its way. Check your inbox and spam folder.</p>
        ) : (
          <div>
            <Button size="sm" onClick={resend} loading={a.busy}>
              Send the link again
            </Button>
          </div>
        )}
      </div>
    </Alert>
  );
}

export function ProfilePage() {
  const session = useSession();
  const user = session.user;
  const [name, setName] = useState(user?.name ?? "");
  const toast = useToast();
  const a = useAction();
  if (!user) return null;

  function submit(e: FormEvent) {
    e.preventDefault();
    a.run(async () => {
      await api("/api/v1/account", { method: "PATCH", body: { name } });
      await session.refresh();
      toast.show({ title: "Profile saved", tone: "ok", duration: 4000 });
    });
  }

  return (
    <div className="flex flex-col gap-6">
      {user.emailVerified === false && <VerifyEmailNotice email={user.email} />}
      <Panel title="Profile">
        <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
          {a.message && <Alert tone="danger">{a.message}</Alert>}
          <Field label="Name" error={a.fields.name}>
            <Input autoComplete="name" value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <div>
            <Button type="submit" variant="primary" loading={a.busy}>
              Save
            </Button>
          </div>
        </form>
      </Panel>
      <EmailPanel email={user.email} />
      <DeletePanel email={user.email} />
    </div>
  );
}

/** With SMTP the new address counts once its link is opened, without it at once. */
function EmailPanel({ email }: { email: string }) {
  const session = useSession();
  const [next, setNext] = useState("");
  const [sentTo, setSentTo] = useState("");
  const toast = useToast();
  const a = useAction();
  const reauth = useReauth();

  function submit(e: FormEvent) {
    e.preventDefault();
    void a.run(() =>
      reauth.guard(async () => {
        const r = await api<{ status: "sent" | "changed" }>("/api/v1/account/email", { method: "POST", body: { email: next } });
        setSentTo(r.status === "sent" ? next : "");
        setNext("");
        if (r.status === "changed") {
          await session.refresh();
          toast.show({ title: "Email address changed", tone: "ok", duration: 4000 });
        }
      }),
    );
  }

  return (
    <Panel title="Email address" description="You sign in with it and get account emails there.">
      {reauth.dialog}
      <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        {sentTo && (
          <Alert tone="info" title="Confirm the new address">
            Open the link we sent to {sentTo} within 24 hours. Until then your address stays {email}.
          </Alert>
        )}
        <Field label="Current email">
          <Input type="email" value={email} readOnly />
        </Field>
        <Field label="New email" error={a.fields.email}>
          <Input type="email" autoComplete="email" value={next} onChange={(e) => setNext(e.target.value)} placeholder="you@example.com" />
        </Field>
        <div>
          <Button type="submit" loading={a.busy}>
            Change email
          </Button>
        </div>
      </form>
    </Panel>
  );
}

function DeletePanel({ email }: { email: string }) {
  const session = useSession();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [confirm, setConfirm] = useState("");
  const a = useAction();
  const reauth = useReauth();
  const matches = confirm.trim().toLowerCase() === email.toLowerCase();

  function submit(e: FormEvent) {
    e.preventDefault();
    if (!matches) return;
    setOpen(false); // errors and the confirmation of who you are show on the page
    void a.run(() =>
      reauth.guard(async () => {
        await api("/api/v1/account", { method: "DELETE", body: { confirm } });
        await session.refresh();
        navigate("/login", { replace: true });
      }),
    );
  }

  return (
    <Panel title="Delete account" description="Deletes your account, sessions, API tokens and memberships for good. Comments you wrote stay, without your name.">
      {reauth.dialog}
      <div className="flex flex-col items-start gap-4">
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <Button
          variant="danger"
          loading={a.busy}
          onClick={() => {
            setConfirm("");
            setOpen(true);
          }}
        >
          Delete account
        </Button>
      </div>
      <Dialog
        open={open}
        onOpenChange={setOpen}
        title="Delete your account?"
        description="This cannot be undone. Organizations and their data stay."
        footer={
          <>
            <Button onClick={() => setOpen(false)}>Cancel</Button>
            <Button variant="danger" type="submit" form="delete-account" disabled={!matches}>
              Delete my account
            </Button>
          </>
        }
      >
        <form id="delete-account" onSubmit={submit} noValidate>
          <Field label={`Type ${email} to confirm`}>
            <Input autoFocus autoComplete="off" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </Field>
        </form>
      </Dialog>
    </Panel>
  );
}
