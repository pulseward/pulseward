import { useState } from "react";
import { Link } from "react-router";
import { Bot, KeyRound, Plug } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { CopyField } from "@a31labs/rax/copy-field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Tabs, TabPanel } from "@a31labs/rax/tabs";
import { CopyForAI } from "@/kernel/copy-for-ai";
import prompt from "@a31labs/pulseward-security/INTEGRATION_PROMPT.md?raw";
import { useSecurity } from "./lib";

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
      <Panel
        icon={<Bot />}
        title="Integrate with an AI assistant"
        description="Paste this prompt into the coding assistant working in your Next.js app. It finds the sign-in flows, permission checks, admin actions and API routes, wires the SDK in monitor mode, adds tests and reports what it changed."
        actions={<CopyForAI size="sm" label="Copy prompt" getText={() => text} />}
      >
        <div className="max-h-[32rem] overflow-y-auto">
          <CodeBlock title="INTEGRATION_PROMPT.md" language="markdown" code={text} wrap />
        </div>
      </Panel>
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
