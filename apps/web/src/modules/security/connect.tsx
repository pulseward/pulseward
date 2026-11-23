import { useState } from "react";
import { Link } from "react-router";
import { KeyRound, ListChecks, Plug, RefreshCw } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { CopyField } from "@a31labs/rax/copy-field";
import { IconButton } from "@a31labs/rax/icon-button";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Steps } from "@a31labs/rax/steps";
import { Tabs, TabPanel } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import prompt from "@a31labs/pulseward-security/INTEGRATION_PROMPT.md?raw";
import { fmt, LoadError, useApi, useSecurity, type Sec } from "./lib";
import type { Coverage, CoverageCheck } from "./types";

const KEY = "<your security ingest key>";

/** The integration prompt with this server's ingest endpoint filled in. */
export const integrationPrompt = (endpoint: string) => prompt.replaceAll("{{ENDPOINT}}", endpoint);

export function snippets(endpoint: string) {
  return {
    env: `PULSEWARD_SECURITY_ENDPOINT=${endpoint}
PULSEWARD_SECURITY_KEY=${KEY}`,
    client: `// src/lib/security.ts: one client per process
import "server-only";
import { createSecurity, type Security } from "@a31labs/pulseward-security";

const g = globalThis as { __pulsewardSecurity?: Security };
export const security = (g.__pulsewardSecurity ??= createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "my-app",
  environment: process.env.NODE_ENV,
  mode: "monitor",                  // the Pulseward policy can switch it to enforce
  clientIp: { trustedProxies: 1 },  // match your deployment (README: Client IP)
}));`,
    auth: `// Sign-in flow (route handler, server action or auth hook)
import { security } from "@/lib/security";
import { clientIp } from "@a31labs/pulseward-security/next";

const ip = clientIp(request, security.clientIp);
const d = await security.check({ ip, email });   // local blocks + policy, fails open
if (!d.allowed) return Response.json({ error: "Too many attempts" }, { status: 429 });

if (!ok) void security.loginFailed({ email, ip, reason: "bad_password" });
else void security.loginSucceeded({ userId: user.id, email, ip });`,
    proxy: `// proxy.ts (Next 16) or middleware.ts
import { securityProxy } from "@a31labs/pulseward-security/next";
import { security } from "@/lib/security";

const guard = securityProxy(security, { match: (p) => p.startsWith("/api/") });

export async function proxy(request: Request) {
  const denied = await guard(request);   // 403 blocklist, 429 rule, else undefined
  if (denied) return denied;
  // ... your logic
}`,
  };
}

const TABS = [
  { value: "env", label: "Environment" },
  { value: "client", label: "Client" },
  { value: "auth", label: "Auth events" },
  { value: "proxy", label: "Proxy" },
] as const;

export function ConnectPage() {
  const s = useSecurity();
  const endpoint = `${window.location.origin}/ingest/security`;
  const code = snippets(endpoint);
  const [tab, setTab] = useState<string>("env");
  const text = integrationPrompt(endpoint);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <Panel
        icon={<KeyRound />}
        title="Endpoint and key"
        description="Apps send security events with the Pulseward security SDK (@a31labs/pulseward-security), which also detects and blocks locally and pulls the policy from here."
      >
        <div className="flex flex-col gap-4">
          {s.project && s.can("tenancy.keys.manage") ? (
            <div>
              <Link to={s.settingsHref(s.project.slug, "/settings/keys")} className="rax-btn rax-btn--secondary">
                Create a Security key for {s.project.name}
              </Link>
            </div>
          ) : (
            <p className="m-0 text-sm text-ink-2">
              {s.project ? "Ask a project admin for an API key for the Security product." : "Select a project to create its Security ingest key (project settings, API keys)."}
            </p>
          )}
          <CopyField label="Endpoint (PULSEWARD_SECURITY_ENDPOINT)" value={endpoint} />
          <p className="m-0 text-sm text-ink-2">
            The SDK posts batches to /v1/events and polls /v1/policy every minute. Without endpoint and key it runs local-only: detection and blocking still work.
          </p>
        </div>
      </Panel>
      <CoveragePanel s={s} />
      <AiPromptPanel
        description="Paste this prompt into the coding assistant working in your Next.js app. It finds the sign-in flows, permission checks, admin actions and API routes, wires the SDK in monitor mode, adds tests and reports what it changed."
        text={text}
      />
      <Panel title="Manual setup">
        <Tabs value={tab} onValueChange={setTab} items={TABS.map((t) => ({ value: t.value, label: t.label }))}>
          {TABS.map((t) => (
            <TabPanel key={t.value} value={t.value} className="pt-4">
              <CodeBlock code={code[t.value]} title={t.label} language={t.value === "env" ? "shell" : "ts"} />
            </TabPanel>
          ))}
        </Tabs>
      </Panel>
    </div>
  );
}

/** A check of the coverage list: done once its events arrived, linked to exactly those events. */
function checkItem(s: Sec, slug: string, c: CoverageCheck) {
  const seen = c.lastSeen !== null;
  return {
    status: seen ? ("done" as const) : ("todo" as const),
    label: (
      <span>
        {c.label}
        {c.optional && <span className="font-normal text-ink-2"> (if your app has it)</span>}
      </span>
    ),
    description: (
      <span>
        {c.hint}{" "}
        {seen ? (
          <Link to={s.href("/events", { project: slug, type: c.type || null, range: "7d" })} className="text-accent-text underline underline-offset-2">
            {fmt(c.count)} in 7 days, last <RelativeTime date={c.lastSeen!} />
          </Link>
        ) : (
          "Not seen in 7 days."
        )}
      </span>
    ),
  };
}

/**
 * Which event classes of the integration prompt's catalog arrived per project: the check that the
 * integration (often done by a coding assistant) is complete. Trigger each flow once, then refresh.
 */
export function CoveragePanel({ s }: { s: Sec }) {
  const res = useApi<Coverage>(s.api("/coverage"));
  const all = res.data?.projects ?? [];
  // Unfiltered: only projects that send anything; a selected project always shows.
  const shown = s.project ? all : all.filter((p) => p.checks.some((c) => c.lastSeen));
  return (
    <Panel
      icon={<ListChecks />}
      title="Integration coverage"
      description="What your app reported in the last 7 days. Trigger each flow once (a wrong password, a sign-up, a password reset, a forbidden page), then refresh."
      actions={<IconButton label="Refresh" icon={<RefreshCw aria-hidden />} onClick={res.reload} />}
    >
      {res.error ? (
        <LoadError title="Could not load coverage" error={res.error} retry={res.reload} />
      ) : !res.data ? null : shown.length === 0 ? (
        <p className="m-0 text-sm text-ink-2">No security events from any project in the last 7 days yet.</p>
      ) : (
        <div className="flex flex-col gap-6">
          {shown.map((p) => {
            const required = p.checks.filter((c) => !c.optional);
            const done = required.filter((c) => c.lastSeen).length;
            return (
              <section key={p.project} className="flex flex-col gap-3">
                {!s.project && <h3 className="m-0 text-base font-semibold">{p.project}</h3>}
                <p className="m-0 text-sm text-ink-2">
                  {done} of {required.length} required event classes seen.
                </p>
                <Steps orientation="vertical" items={p.checks.map((c) => checkItem(s, p.project, c))} />
              </section>
            );
          })}
        </div>
      )}
    </Panel>
  );
}
