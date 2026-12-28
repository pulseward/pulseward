// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, type ComponentProps, type FormEvent, type ReactNode } from "react";
import { Link, Navigate, Outlet, useNavigate, useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { Separator } from "@a31labs/rax/separator";
import { Spinner } from "@a31labs/rax/spinner";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { instanceName } from "@/kernel/instance";
import { Logo } from "@/core/shell/logo";
import { oauthStart, safeRedirect, useAction, type Provider } from "./lib";
import { createPasskey, getPasskey, passkeysAvailable } from "./passkeys";
import { RecoveryCodes } from "./recovery-codes";

/** Standalone centered layout for the public auth pages (no app shell). */
export function AuthLayout() {
  return (
    <main className="min-h-dvh bg-bg flex flex-col items-center justify-center gap-6 px-4 py-10">
      <div className="fixed top-3 right-3">
        <ThemeToggle />
      </div>
      <h1 className="flex">
        <Logo size={28} />
      </h1>
      <div className="w-full max-w-md">
        <Outlet />
      </div>
    </main>
  );
}

/** Names the browser tab after the step, as the app shell does for its pages. */
function PageTitle({ title }: { title: string }) {
  useEffect(() => {
    document.title = `${title} - ${instanceName}`;
    return () => void (document.title = instanceName);
  }, [title]);
  return null;
}

/** A panel that is the whole page. */
function PagePanel({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <Panel title={title} description={description}>
      <PageTitle title={title} />
      {children}
    </Panel>
  );
}

function AuthForm({ title, description, onSubmit, children }: { title: string; description?: string; onSubmit: () => void; children: ReactNode }) {
  function submit(e: FormEvent) {
    e.preventDefault();
    onSubmit();
  }
  return (
    <PagePanel title={title} description={description}>
      <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
        {children}
      </form>
    </PagePanel>
  );
}

const loginErrors: Record<string, string> = {
  account_exists: "An account with this email already exists. Sign in with your password, then link the provider under Account.",
  signup_closed: "Sign-up needs an invitation. Ask an administrator to invite you.",
  account_disabled: "This account is disabled. Ask an administrator of this Pulseward instance.",
  email_unverified: "The provider did not confirm your email address.",
  oauth_failed: "Sign-in with the provider failed. Try again.",
  unknown_provider: "This sign-in provider is not configured.",
};

/** GET /api/v1/auth/providers: sign-in providers, whether "Forgot password?" works (SMTP configured), and where passkeys work. */
function useAuthOptions() {
  return useApi<{ providers: Provider[]; passwordReset?: boolean; passkeyOrigin?: string }>("/api/v1/auth/providers");
}

function usePasskeys() {
  return passkeysAvailable(useAuthOptions().data?.passkeyOrigin);
}

function ProviderButtons({ params, children }: { params: Record<string, string>; children?: ReactNode }) {
  const providers = useAuthOptions().data?.providers ?? [];
  if (!children && providers.length === 0) return null;
  return (
    <>
      <Separator />
      <div className="flex flex-col gap-2">
        {children}
        {providers.map((p) => (
          <Button key={p.id} onClick={() => window.location.assign(oauthStart(p.id, params))}>
            Continue with {p.label}
          </Button>
        ))}
      </div>
    </>
  );
}

export function LoginPage() {
  const [params] = useSearchParams();
  const redirect = safeRedirect(params.get("redirect"));
  const navigate = useNavigate();
  const session = useSession();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const a = useAction();
  const urlError = params.get("error");
  const passwordReset = useAuthOptions().data?.passwordReset ?? false;
  const passkeys = usePasskeys();

  const submit = () =>
    a.run(async () => {
      const r = await api<{ status: string }>("/api/v1/auth/login", { method: "POST", body: { email, password } });
      if (r.status === "two_factor_required") {
        navigate(`/login/2fa?${new URLSearchParams({ redirect })}`);
        return;
      }
      await session.refresh();
      navigate(redirect, { replace: true });
    });
  const withPasskey = () =>
    a.run(async () => {
      const passkey = await getPasskey("/api/v1/auth/passkey/options");
      await api("/api/v1/auth/passkey", { method: "POST", body: { passkey } });
      await session.refresh();
      navigate(redirect, { replace: true });
    }, "passkey");

  return (
    <div className="flex flex-col gap-4">
      {urlError && <Alert tone="danger">{loginErrors[urlError] ?? "Sign-in failed. Try again."}</Alert>}
      <AuthForm title="Sign in" onSubmit={submit}>
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        <Field label="Email" error={a.fields.email}>
          <Input type="email" autoComplete="username" autoFocus required value={email} onChange={(e) => setEmail(e.target.value)} />
        </Field>
        <Field label="Password" error={a.fields.password}>
          <Input type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        {passwordReset && (
          <p className="-mt-3 text-sm">
            <Link to={`/forgot-password${email ? `?${new URLSearchParams({ email })}` : ""}`} className="underline">
              Forgot password?
            </Link>
          </p>
        )}
        <Button type="submit" variant="primary" loading={a.running === "run"} aria-disabled={a.busy}>
          Sign in
        </Button>
        <ProviderButtons params={{ redirect }}>
          {passkeys && (
            <Button onClick={withPasskey} loading={a.running === "passkey"} aria-disabled={a.busy}>
              Sign in with a passkey
            </Button>
          )}
        </ProviderButtons>
      </AuthForm>
    </div>
  );
}

export function TwoFactorPage() {
  const [params] = useSearchParams();
  const redirect = safeRedirect(params.get("redirect"));
  const navigate = useNavigate();
  const session = useSession();
  const [code, setCode] = useState("");
  const a = useAction();
  const options = useAuthOptions();
  const step = useApi<{ totp: boolean; passkey: boolean }>("/api/v1/auth/login/2fa");
  const stepExpired = step.error && "code" in step.error && step.error.code === "two_factor_expired" ? step.error.message : undefined;
  const expired = stepExpired !== undefined || a.error?.code === "two_factor_expired";
  const message = a.message ?? stepExpired;
  // If the question fails the page asks for a code as it always did.
  const totp = step.data?.totp ?? true;
  const byPasskey = !!step.data?.passkey && passkeysAvailable(options.data?.passkeyOrigin);
  // Wait before showing the form: it must not ask for, or focus, the wrong factor first.
  const loading = step.state === "loading" || (!!step.data?.passkey && options.state === "loading");

  const verify = async (body: { code: string } | { passkey: unknown }) => {
    await api("/api/v1/auth/login/2fa", { method: "POST", body });
    await session.refresh();
    navigate(redirect, { replace: true });
  };
  const submit = () => a.run(() => verify({ code }));
  const withPasskey = () => a.run(async () => verify({ passkey: await getPasskey("/api/v1/auth/login/2fa/options") }), "passkey");

  if (loading) {
    return (
      <PagePanel title="Two-factor authentication">
        <Spinner />
      </PagePanel>
    );
  }
  const description = byPasskey
    ? `Use your passkey, or enter ${totp ? "a code from your authenticator app or a recovery code" : "a recovery code"}.`
    : totp
      ? "Enter the 6-digit code from your authenticator app, or one of your recovery codes."
      : "Enter one of your recovery codes.";
  return (
    <AuthForm title="Two-factor authentication" description={description} onSubmit={submit}>
      {message && (
        <Alert tone="danger">
          {message}{" "}
          {expired && (
            <Link to={`/login?${new URLSearchParams({ redirect })}`} className="underline">
              Back to sign-in
            </Link>
          )}
        </Alert>
      )}
      {byPasskey && (
        <Button autoFocus variant="primary" onClick={withPasskey} loading={a.running === "passkey"} aria-disabled={a.busy}>
          Use your passkey
        </Button>
      )}
      <Field label={totp ? "Code" : "Recovery code"} error={a.fields.code}>
        <Input autoComplete="one-time-code" inputMode="text" autoFocus={!byPasskey} required value={code} onChange={(e) => setCode(e.target.value)} />
      </Field>
      <Button type="submit" variant={byPasskey ? "secondary" : "primary"} loading={a.running === "run"} aria-disabled={a.busy}>
        Verify
      </Button>
    </AuthForm>
  );
}

/** The setup and sign-up forms: with a password, or with a passkey and then the recovery codes. */
function useSignup(path: "/api/v1/auth/setup" | "/api/v1/auth/register", next: string, invite = "") {
  const navigate = useNavigate();
  const session = useSession();
  const [v, setV] = useState({ name: "", email: "", password: "" });
  const [chosePasskey, setChosePasskey] = useState(false);
  const [codes, setCodes] = useState<string[]>();
  const available = usePasskeys();
  const passkey = available && chosePasskey;
  const a = useAction();
  const finish = async () => {
    await session.refresh();
    navigate(next, { replace: true });
  };
  const submit = () =>
    a.run(async () => {
      const extra = invite ? { invite } : {};
      if (!passkey) {
        await api(path, { method: "POST", body: { ...v, ...extra } });
        await finish();
        return;
      }
      const identity = { name: v.name, email: v.email, ...extra };
      const credential = await createPasskey(`${path}/options`, identity);
      const r = await api<{ recoveryCodes: string[] }>(path, { method: "POST", body: { ...identity, passkey: credential } });
      setCodes(r.recoveryCodes);
    });
  const toggle = () => {
    a.reset();
    setChosePasskey(!passkey);
  };
  return { a, v, set: (k: keyof typeof v, val: string) => setV((s) => ({ ...s, [k]: val })), available, passkey, toggle, submit, codes, finish };
}

function SignupFields({ f }: { f: ReturnType<typeof useSignup> }) {
  const { a, v, set } = f;
  return (
    <>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <Field label="Name" error={a.fields.name}>
        <Input autoComplete="name" autoFocus required value={v.name} onChange={(e) => set("name", e.target.value)} />
      </Field>
      <Field label="Email" error={a.fields.email}>
        <Input type="email" autoComplete="email" required value={v.email} onChange={(e) => set("email", e.target.value)} />
      </Field>
      {!f.passkey && (
        <Field label="Password" hint="12 to 256 characters." error={a.fields.password}>
          <Input type="password" autoComplete="new-password" required value={v.password} onChange={(e) => set("password", e.target.value)} />
        </Field>
      )}
      <Button type="submit" variant="primary" loading={a.busy}>
        {f.passkey ? "Create account with a passkey" : "Create account"}
      </Button>
      {f.available && (
        <Button variant="ghost" onClick={f.toggle} aria-disabled={a.busy}>
          {f.passkey ? "Use a password instead" : "Use a passkey instead"}
        </Button>
      )}
    </>
  );
}

function SignupCodes(props: ComponentProps<typeof RecoveryCodes>) {
  return (
    <>
      <PageTitle title="Recovery codes" />
      <RecoveryCodes {...props} />
    </>
  );
}

export function SetupPage() {
  const session = useSession();
  const f = useSignup("/api/v1/auth/setup", "/");
  // Before the redirect: the account exists now, but the codes are shown only once.
  if (f.codes) {
    // The first account has no administrator to ask, and "Forgot password?" needs email.
    const hint = (
      <>
        If you lose your passkey, run <code className="wrap-anywhere">docker compose exec pulseward docker-entrypoint.sh admin reset {f.v.email}</code> on the server
        (without Docker: <code className="wrap-anywhere">pulseward admin reset {f.v.email}</code>), or use Forgot password once email is configured, to set a password. Then
        enter one of these codes.
      </>
    );
    return <SignupCodes codes={f.codes} hint={hint} onDone={f.finish} />;
  }
  // Once a user exists the server refuses setup (409): send visitors on (sign-in or their org).
  if (!session.needsSetup) return <Navigate to="/" replace />;
  return (
    <AuthForm title="Set up Pulseward" description="Create the first account. It becomes the instance administrator." onSubmit={f.submit}>
      <SignupFields f={f} />
    </AuthForm>
  );
}

export function RegisterPage() {
  const [params] = useSearchParams();
  const invite = params.get("invite") ?? "";
  // After an invited sign-up the tenancy area accepts the invitation at /invite/:token.
  const next = params.get("redirect") ? safeRedirect(params.get("redirect")) : invite ? `/invite/${encodeURIComponent(invite)}` : "/";
  const f = useSignup("/api/v1/auth/register", next, invite);
  if (f.codes) {
    const hint = "If you lose your passkey, first set a password with a reset link (Forgot password, or from your administrator), then enter one of these codes.";
    return <SignupCodes codes={f.codes} hint={hint} onDone={f.finish} />;
  }
  return (
    <AuthForm title="Create your account" description={invite ? "Use the email address the invitation was sent to." : undefined} onSubmit={f.submit}>
      <SignupFields f={f} />
      <ProviderButtons params={invite ? { redirect: next, invite } : { redirect: next }} />
      <p className="text-sm text-ink-2">
        Already have an account?{" "}
        <Link to={`/login?${new URLSearchParams({ redirect: next })}`} className="underline">
          Sign in
        </Link>
      </p>
    </AuthForm>
  );
}

/** /forgot-password: requests a reset link by email. The answer is the same whether or not the account exists. */
export function ForgotPasswordPage() {
  const [params] = useSearchParams();
  const [email, setEmail] = useState(params.get("email") ?? "");
  const [sent, setSent] = useState(false);
  const a = useAction();
  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/forgot-password", { method: "POST", body: { email } });
      setSent(true);
    });
  if (sent) {
    return (
      <PagePanel title="Check your email">
        <div className="flex flex-col gap-4">
          <p className="text-ink-2">
            If an account exists for {email}, we sent it an email with a link to choose a new password. The link is valid for 30 minutes. Check your spam folder if
            nothing arrives within a few minutes.
          </p>
          <Link to="/login" className="underline">
            Back to sign-in
          </Link>
        </div>
      </PagePanel>
    );
  }
  return (
    <AuthForm title="Reset your password" description="Enter the email address of your account. We send you a link to choose a new password." onSubmit={submit}>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <Field label="Email" error={a.fields.email}>
        <Input type="email" autoComplete="username" autoFocus required value={email} onChange={(e) => setEmail(e.target.value)} />
      </Field>
      <Button type="submit" variant="primary" loading={a.busy}>
        Send reset link
      </Button>
      <p className="text-sm text-ink-2">
        <Link to="/login" className="underline">
          Back to sign-in
        </Link>
      </p>
    </AuthForm>
  );
}

export function ResetPasswordPage() {
  const { token = "" } = useParams();
  const [password, setPassword] = useState("");
  const [done, setDone] = useState(false);
  const a = useAction();
  const passkeys = usePasskeys();
  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/reset-password", { method: "POST", body: { token, password } });
      setDone(true);
    });
  if (done) {
    return (
      <PagePanel title="Password changed">
        <div className="flex flex-col gap-4">
          <p className="text-ink-2">Your password was changed and all sessions were signed out.</p>
          {passkeys && <p className="text-ink-2">Passkeys still work. If you did not expect this reset, check them under Account &gt; Security.</p>}
          <Link to="/login" className="underline">
            Sign in
          </Link>
        </div>
      </PagePanel>
    );
  }
  return (
    <AuthForm title="Choose a new password" onSubmit={submit}>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <Field label="New password" hint="12 to 256 characters." error={a.fields.password}>
        <Input type="password" autoComplete="new-password" autoFocus required value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <Button type="submit" variant="primary" loading={a.busy}>
        Change password
      </Button>
    </AuthForm>
  );
}

/** /verify-email/:token: the link from the verification email. A button, not an automatic POST, so
 * link scanners that open the page do not use the link. Works signed out (any browser). */
export function VerifyEmailPage() {
  const { token = "" } = useParams();
  const session = useSession();
  const [done, setDone] = useState<"" | "ok" | "changed">("");
  const a = useAction();
  const verify = () =>
    a.run(async () => {
      const r = await api<{ status: "ok" | "changed" }>("/api/v1/auth/verify-email", { method: "POST", body: { token } });
      setDone(r.status);
      if (session.user) await session.refresh();
    });
  return (
    <PagePanel title={done ? "Email address verified" : "Verify your email address"}>
      <div className="flex flex-col gap-4">
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        {done ? (
          <>
            <p className="text-ink-2">{done === "changed" ? "Your account now uses this address. Sign in with it from now on." : "Thanks. You can now accept invitations to organizations."}</p>
            <Link to={session.user ? "/" : "/login"} className="underline">
              {session.user ? "Continue to Pulseward" : "Sign in"}
            </Link>
          </>
        ) : (
          <>
            <p className="text-ink-2">Confirm that this email address belongs to your Pulseward account.</p>
            <div>
              <Button variant="primary" loading={a.busy} onClick={verify}>
                Verify email address
              </Button>
            </div>
          </>
        )}
      </div>
    </PagePanel>
  );
}
