// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { useAction } from "../lib";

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
          <Field label="Email" hint="The email address cannot be changed yet.">
            <Input type="email" value={user.email} readOnly />
          </Field>
          <div>
            <Button type="submit" variant="primary" loading={a.busy}>
              Save
            </Button>
          </div>
        </form>
      </Panel>
    </div>
  );
}
