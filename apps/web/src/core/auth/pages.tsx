// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent, type ReactNode } from "react";
import { Link, Navigate, Outlet, useNavigate, useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { Separator } from "@a31labs/rax/separator";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { Logo } from "@/core/shell/logo";
import { oauthStart, safeRedirect, useAction, type Provider } from "./lib";

/** Standalone centered layout for the public auth pages (no app shell). */
export function AuthLayout() {
  return (
    <div className="min-h-dvh bg-bg flex flex-col items-center justify-center gap-6 px-4 py-10">
      <div className="fixed top-3 right-3">
        <ThemeToggle />
      </div>
      <Logo size={28} />
      <div className="w-full max-w-md">
        <Outlet />
      </div>
    </div>
  );
}

function AuthForm({ title, description, onSubmit, children }: { title: string; description?: string; onSubmit: () => void; children: ReactNode }) {
  function submit(e: FormEvent) {
    e.preventDefault();
    onSubmit();
  }
  return (
    <Panel title={title} description={description}>
      <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
        {children}
      </form>
    </Panel>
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

/** GET /api/v1/auth/providers: sign-in providers, and whether "Forgot password?" works (SMTP configured). */
function useAuthOptions() {
  return useApi<{ providers: Provider[]; passwordReset?: boolean }>("/api/v1/auth/providers").data;
}

function ProviderButtons({ params }: { params: Record<string, string> }) {
  const providers = useAuthOptions()?.providers ?? [];
  if (providers.length === 0) return null;
  return (
    <>
      <Separator />
      <div className="flex flex-col gap-2">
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
  const passwordReset = useAuthOptions()?.passwordReset ?? false;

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
        <Button type="submit" variant="primary" loading={a.busy}>
          Sign in
        </Button>
        <ProviderButtons params={{ redirect }} />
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
  const expired = a.error?.code === "two_factor_expired";

  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/login/2fa", { method: "POST", body: { code } });
      await session.refresh();
      navigate(redirect, { replace: true });
    });

  return (
    <AuthForm title="Two-factor authentication" description="Enter the 6-digit code from your authenticator app, or one of your recovery codes." onSubmit={submit}>
      {a.message && (
        <Alert tone="danger">
          {a.message}{" "}
          {expired && (
            <Link to={`/login?${new URLSearchParams({ redirect })}`} className="underline">
              Back to sign-in
            </Link>
          )}
        </Alert>
      )}
      <Field label="Code" error={a.fields.code}>
        <Input autoComplete="one-time-code" inputMode="text" autoFocus required value={code} onChange={(e) => setCode(e.target.value)} />
      </Field>
      <Button type="submit" variant="primary" loading={a.busy}>
        Verify
      </Button>
    </AuthForm>
  );
}

function SignupFields({ a, v, set }: { a: ReturnType<typeof useAction>; v: { name: string; email: string; password: string }; set: (k: "name" | "email" | "password", val: string) => void }) {
  return (
    <>
      {a.message && <Alert tone="danger">{a.message}</Alert>}
      <Field label="Name" error={a.fields.name}>
        <Input autoComplete="name" autoFocus required value={v.name} onChange={(e) => set("name", e.target.value)} />
      </Field>
      <Field label="Email" error={a.fields.email}>
        <Input type="email" autoComplete="email" required value={v.email} onChange={(e) => set("email", e.target.value)} />
      </Field>
      <Field label="Password" hint="12 to 256 characters." error={a.fields.password}>
        <Input type="password" autoComplete="new-password" required value={v.password} onChange={(e) => set("password", e.target.value)} />
      </Field>
    </>
  );
}

function useSignupForm() {
  const [v, setV] = useState({ name: "", email: "", password: "" });
  return { v, set: (k: "name" | "email" | "password", val: string) => setV((s) => ({ ...s, [k]: val })) };
}

export function SetupPage() {
  const navigate = useNavigate();
  const session = useSession();
  const f = useSignupForm();
  const a = useAction();
  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/setup", { method: "POST", body: f.v });
      await session.refresh();
      navigate("/", { replace: true });
    });
  // Once a user exists the server refuses setup (409): send visitors on (sign-in or their org).
  if (!session.needsSetup) return <Navigate to="/" replace />;
  return (
    <AuthForm title="Set up Pulseward" description="Create the first account. It becomes the instance administrator." onSubmit={submit}>
      <SignupFields a={a} v={f.v} set={f.set} />
      <Button type="submit" variant="primary" loading={a.busy}>
        Create account
      </Button>
    </AuthForm>
  );
}

export function RegisterPage() {
  const [params] = useSearchParams();
  const invite = params.get("invite") ?? "";
  const navigate = useNavigate();
  const session = useSession();
  const f = useSignupForm();
  const a = useAction();
  // After an invited sign-up the tenancy area accepts the invitation at /invite/:token.
  const next = params.get("redirect") ? safeRedirect(params.get("redirect")) : invite ? `/invite/${encodeURIComponent(invite)}` : "/";
  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/register", { method: "POST", body: { ...f.v, ...(invite && { invite }) } });
      await session.refresh();
      navigate(next, { replace: true });
    });
  return (
    <AuthForm title="Create your account" description={invite ? "Use the email address the invitation was sent to." : undefined} onSubmit={submit}>
      <SignupFields a={a} v={f.v} set={f.set} />
      <Button type="submit" variant="primary" loading={a.busy}>
        Create account
      </Button>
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
      <Panel title="Check your email">
        <div className="flex flex-col gap-4">
          <p className="text-ink-2">
            If an account exists for {email}, we sent it an email with a link to choose a new password. The link is valid for 30 minutes. Check your spam folder if
            nothing arrives within a few minutes.
          </p>
          <Link to="/login" className="underline">
            Back to sign-in
          </Link>
        </div>
      </Panel>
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
  const submit = () =>
    a.run(async () => {
      await api("/api/v1/auth/reset-password", { method: "POST", body: { token, password } });
      setDone(true);
    });
  if (done) {
    return (
      <Panel title="Password changed">
        <div className="flex flex-col gap-4">
          <p className="text-ink-2">Your password was changed and all sessions were signed out.</p>
          <Link to="/login" className="underline">
            Sign in
          </Link>
        </div>
      </Panel>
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
    <Panel title={done ? "Email address verified" : "Verify your email address"}>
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
    </Panel>
  );
}
