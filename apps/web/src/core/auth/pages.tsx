import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Link, Outlet, useNavigate, useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { Separator } from "@a31labs/rax/separator";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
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

function useProviders() {
  const [providers, setProviders] = useState<Provider[]>([]);
  useEffect(() => {
    const ctl = new AbortController();
    api<{ providers: Provider[] }>("/api/v1/auth/providers", { signal: ctl.signal })
      .then((r) => setProviders(r.providers))
      .catch(() => {});
    return () => ctl.abort();
  }, []);
  return providers;
}

function ProviderButtons({ params }: { params: Record<string, string> }) {
  const providers = useProviders();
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
          <Input type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </Field>
        <Field label="Password" error={a.fields.password}>
          <Input type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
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
        <Input autoComplete="name" required value={v.name} onChange={(e) => set("name", e.target.value)} />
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
        <Input type="password" autoComplete="new-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <Button type="submit" variant="primary" loading={a.busy}>
        Change password
      </Button>
    </AuthForm>
  );
}
