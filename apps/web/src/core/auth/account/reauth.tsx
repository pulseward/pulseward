// SPDX-License-Identifier: AGPL-3.0-only

import { useRef, useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Spinner } from "@a31labs/rax/spinner";
import { api, ApiError } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { oauthStart, useAction, type Provider } from "../lib";
import { getPasskey, passkeysAvailable } from "../passkeys";

/**
 * Sensitive account changes (authenticator, recovery codes, linked accounts) answer 403
 * `reauth_required` when the session did not sign in or confirm in the last minutes.
 * `guard(fn)` runs fn; on that error it asks to confirm (passkey or 2FA code, else password, else
 * a new sign-in with a linked account) and runs fn again, so fn must hold a whole passkey ceremony. It settles with that second run, so its error
 * shows where the first one's would; cancelling ends it quietly. Render `dialog` once.
 */
export function useReauth() {
  const [open, setOpen] = useState(false);
  const settle = useRef<((confirmed: boolean) => void) | null>(null);

  const ask = async (retry: () => Promise<unknown>) => {
    const confirmed = await new Promise<boolean>((resolve) => {
      settle.current = resolve;
      setOpen(true);
    });
    if (confirmed) await retry();
  };
  const guard = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
    } catch (e) {
      if (!(e instanceof ApiError && e.code === "reauth_required")) throw e;
      await ask(fn);
    }
  };
  const close = (confirmed: boolean) => {
    setOpen(false);
    settle.current?.(confirmed);
  };
  const dialog = (
    <ReauthDialog
      open={open}
      onClose={() => close(false)}
      onConfirmed={() => close(true)}
    />
  );
  return { guard, ask, dialog };
}

/** Where a new sign-in returns to: this page without its `error`, which would ask to confirm again. */
export function returnPath({ pathname, search }: { pathname: string; search: string }) {
  const q = new URLSearchParams(search);
  q.delete("error");
  const s = q.toString();
  return s ? `${pathname}?${s}` : pathname;
}

function ReauthDialog({ open, onClose, onConfirmed }: { open: boolean; onClose: () => void; onConfirmed: () => void }) {
  const { user } = useSession();
  const [value, setValue] = useState("");
  const a = useAction();
  const byCode = user?.twoFactorEnabled ?? false;
  const byPassword = !byCode && (user?.hasPassword ?? false);
  const providers = useApi<{ providers: Provider[]; passkeyOrigin?: string }>(
    open && (user?.hasPasskey || (!byCode && !byPassword)) ? "/api/v1/auth/providers" : null,
  );
  const byPasskey = !!user?.hasPasskey && passkeysAvailable(providers.data?.passkeyOrigin);

  // Wait for the answer before showing the form: the code field must not take focus from the passkey.
  const loading = open && !!user?.hasPasskey && providers.state === "loading";

  const confirmWithPasskey = () =>
    a.run(async () => {
      const passkey = await getPasskey("/api/v1/account/reauth/options");
      await api("/api/v1/account/reauth", { method: "POST", body: { passkey } });
      setValue("");
      onConfirmed();
    }, "passkey");

  function submit(e: FormEvent) {
    e.preventDefault();
    void a.run(async () => {
      await api("/api/v1/account/reauth", { method: "POST", body: byCode ? { code: value } : { password: value } });
      setValue("");
      onConfirmed();
    });
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => !o && onClose()}
      title="Confirm it's you"
      description={
        byCode || byPassword
          ? `This is a sensitive change to your account. Confirm it to continue.${byCode && user?.totpEnabled ? " One of your recovery codes works too." : ""}`
          : "This is a sensitive change to your account. Sign in again with a linked account to continue."
      }
      footer={
        byCode || byPassword ? (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant={byPasskey || loading ? "secondary" : "primary"} type="submit" form="reauth" loading={a.running === "run"} aria-disabled={a.busy || loading}>
              Confirm
            </Button>
          </>
        ) : (
          <Button onClick={onClose}>Cancel</Button>
        )
      }
    >
      {loading ? (
        <Spinner />
      ) : byCode || byPassword ? (
        <form id="reauth" onSubmit={submit} className="flex flex-col gap-4" noValidate>
          {a.message && <Alert tone="danger">{a.message}</Alert>}
          {byPasskey && (
            <div>
              <Button autoFocus variant="primary" onClick={confirmWithPasskey} loading={a.running === "passkey"} aria-disabled={a.busy}>
                Use your passkey
              </Button>
            </div>
          )}
          {byCode ? (
            <Field label={user?.totpEnabled ? "Authenticator code" : "Recovery code"} error={a.fields.code}>
              <Input autoFocus={!byPasskey} autoComplete="one-time-code" value={value} onChange={(e) => setValue(e.target.value)} />
            </Field>
          ) : (
            <Field label="Password" error={a.fields.password}>
              <Input autoFocus type="password" autoComplete="current-password" value={value} onChange={(e) => setValue(e.target.value)} />
            </Field>
          )}
        </form>
      ) : (
        <div className="flex flex-wrap gap-2">
          {(providers.data?.providers ?? []).map((p) => (
            <Button key={p.id} onClick={() => window.location.assign(oauthStart(p.id, { redirect: returnPath(window.location) }))}>
              Sign in with {p.label}
            </Button>
          ))}
        </div>
      )}
    </Dialog>
  );
}
