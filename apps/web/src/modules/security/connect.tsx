// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link } from "react-router";
import { textLink } from "@/kernel/entity-link";
import { Code, KeyRound, ListChecks, Plug, RefreshCw } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { IconButton } from "@a31labs/rax/icon-button";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Steps } from "@a31labs/rax/steps";
import { Tabs, TabPanel } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import { ConnectStatus } from "@/kernel/setup-guide";
import { ConnectKey, useConnectKey } from "@/kernel/connect-key";
import { security } from ".";
import prompt from "@pulseward/security/INTEGRATION_PROMPT.md?raw";
import { fmt, LoadError, SdkNotice, useApi, useSecurity, type Sec } from "./lib";
import type { Coverage, CoverageCheck } from "./types";

const KEY = "<your security ingest key>";

/** The integration prompt with this server's ingest endpoint filled in. */
export const integrationPrompt = (endpoint: string) => prompt.replaceAll("{{ENDPOINT}}", endpoint);

export function snippets(endpoint: string, key = KEY) {
  return {
    env: `PULSEWARD_SECURITY_ENDPOINT=${endpoint}
PULSEWARD_SECURITY_KEY=${key}`,
    next: `pnpm add @pulseward/security   # or: npm install / yarn add

// src/lib/security.ts: one client per process
import "server-only";
import { createSecurity, type Security } from "@pulseward/security";

const g = globalThis as { __pulsewardSecurity?: Security };
export const security = (g.__pulsewardSecurity ??= createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "my-app",
  environment: process.env.NODE_ENV,
  mode: "monitor",                  // until the policy arrives; Block is set per rule in Pulseward
  clientIp: { trustedProxies: 1 },  // match your deployment (README: Client IP)
  // country: { header: "cf-ipcountry" }, // behind Cloudflare: countries for the policy's blocked countries
}));

// proxy.ts (Next 16) or middleware.ts
import { securityProxy } from "@pulseward/security/next";
const guardApp = securityProxy(security, {
  match: (p) => !p.startsWith("/api/health"),
  // the signed-in user, so account blocks and "Require new sign-in" reach live sessions
  user: async (req) => { const s = await getSession(req); return s && { userId: s.user.id, email: s.user.email, sessionCreatedAt: s.session.createdAt }; },
  // a blocked account or "Require new sign-in": end the sessions server-side, clear the cookies
  signOut: async (req, user) => { await revokeAllSessions(user.userId); return redirectToSignInClearingCookies(req); },
});

export async function proxy(request: Request) {
  const denied = await guardApp(request);  // signOut's answer, 403 blocklist/country, 429 rule, else undefined
  if (denied) return denied;                // also reports scanner paths (/.env, /.git/) on every path
  // ... your logic
}

// Sign-in route handler
import { guard, requestInfo } from "@pulseward/security/next";

const d = await guard(security, request, { email });   // local blocks + policy, fails open
if (d.response) return d.response;
const info = requestInfo(request, security.clientIp, security.country);
if (!user) void security.loginFailed({ ...info, email, reason: exists ? "bad_password" : "unknown_user" });
else void security.loginSucceeded({ ...info, userId: user.id, email }); // makes this IP known: lockout protection

// Password reset: count requests, refuse floods (mail bombing) only here
const r = await security.check({ ip: info.ip, email, rules: ["reset_flood"] });
if (r.allowed) await sendResetMail(email);
void security.passwordResetRequested({ ...info, email, ...(!exists && { reason: "unknown_user" }) });`,
    express: `pnpm add @pulseward/security   # or: npm install / yarn add

// security.ts: one client per process
import { createSecurity } from "@pulseward/security";
export const security = createSecurity({
  endpoint: process.env.PULSEWARD_SECURITY_ENDPOINT,
  key: process.env.PULSEWARD_SECURITY_KEY,
  service: "my-api",
  mode: "monitor",
  clientIp: { trustedProxies: 1 },  // behind a proxy; unset: req.ip (Express "trust proxy")
});

// app.ts: scanners reported and blocked on every path, /api guarded, 401/403/429 answers reported
import { deny, guard, requestFields, securityMiddleware } from "@pulseward/security/express";
app.use(securityMiddleware(security, {
  match: (p) => p.startsWith("/api/"),
  // the signed-in user, so account blocks and "Require new sign-in" reach live sessions
  user: (req) => req.user && { userId: req.user.id, email: req.user.email, sessionCreatedAt: req.session.createdAt },
  signOut: async (req, res, user) => { await revokeAllSessions(user.userId); res.status(401).json({ error: "Signed out" }); },
}));

app.post("/api/login", async (req, res) => {
  const { email, password } = req.body;
  const d = await guard(security, req, { email });
  if (!d.allowed) return deny(res, d);   // 403 or 429 with Retry-After
  const user = await verify(email, password);
  if (!user) {
    void security.loginFailed({ ...requestFields(security, req), email, reason: exists ? "bad_password" : "unknown_user" });
    return res.status(401).json({ error: "Invalid credentials" });
  }
  void security.loginSucceeded({ ...requestFields(security, req), userId: user.id, email });
  // ...
});`,
    fastify: `// Fastify: onRequest guard + onResponse reporting on every route
import { deny, guard, requestFields, securityPlugin } from "@pulseward/security/fastify";
await app.register(securityPlugin(security, {
  match: (p) => p.startsWith("/api/"),
  user: (req) => req.user && { userId: req.user.id, email: req.user.email, sessionCreatedAt: req.session.createdAt },
  signOut: async (req, reply, user) => { await revokeAllSessions(user.userId); return reply.code(401).send({ error: "Signed out" }); },
}));

app.post("/api/login", async (request, reply) => {
  const d = await guard(security, request, { email: request.body.email });
  if (!d.allowed) return deny(reply, d);
  // ... security.loginFailed({ ...requestFields(security, request), email, reason })
});

// Hono (Node.js, Bun, Deno, Cloudflare Workers)
import { guard, requestFields, securityMiddleware } from "@pulseward/security/hono";
// Workers behind Cloudflare: createSecurity({ ..., clientIp: { header: "cf-connecting-ip" } })
app.use(securityMiddleware(security, {
  match: (p) => p.startsWith("/api/"),
  user: (c) => { const u = c.get("user"); return u && { userId: u.id, email: u.email, sessionCreatedAt: u.sessionCreatedAt }; },
  signOut: async (c, user) => { await revokeAllSessions(user.userId); return c.json({ error: "Signed out" }, 401); },
}));

app.post("/api/login", async (c) => {
  const { email } = await c.req.json();
  const d = await guard(security, c, { email });
  if (d.response) return d.response;
  // ... security.loginFailed({ ...requestFields(security, c), email, reason })
});`,
    php: `<?php
// Pulseward.php: queue security events, send them in one request after the response.
final class Pulseward
{
    private static array $events = [];

    public static function event(string $type, array $f = []): void
    {
        if (!self::$events) register_shutdown_function([self::class, 'flush']);
        self::$events[] = array_filter([
            'id' => self::uuid(),
            'type' => $type,
            'timestamp' => gmdate('Y-m-d\\TH:i:s\\Z'),
            'actor' => array_filter([
                'id' => $f['userId'] ?? null,
                // only the SHA-256 of the trimmed, lowercased email leaves the app
                'emailHash' => isset($f['email']) ? hash('sha256', strtolower(trim($f['email']))) : null,
            ]) ?: null,
            'ip' => $f['ip'] ?? $_SERVER['REMOTE_ADDR'] ?? null, // behind a proxy: your framework's trusted client IP
            'userAgent' => $_SERVER['HTTP_USER_AGENT'] ?? null,
            'route' => strtok($_SERVER['REQUEST_URI'] ?? '', '?') ?: null, // never the query string
            'method' => $_SERVER['REQUEST_METHOD'] ?? null,
            'service' => 'my-app',
            'attributes' => $f['attributes'] ?? null,
        ], fn ($v) => $v !== null);
    }

    public static function flush(): void
    {
        if (function_exists('fastcgi_finish_request')) fastcgi_finish_request(); // answer the user first
        $ch = curl_init(getenv('PULSEWARD_SECURITY_ENDPOINT') . '/v1/events');
        curl_setopt_array($ch, [
            CURLOPT_POST => true, CURLOPT_TIMEOUT => 3, CURLOPT_RETURNTRANSFER => true,
            CURLOPT_HTTPHEADER => ['Content-Type: application/json', 'Authorization: Bearer ' . getenv('PULSEWARD_SECURITY_KEY')],
            CURLOPT_POSTFIELDS => json_encode(['events' => self::$events]),
        ]);
        curl_exec($ch); // errors are ignored: reporting never breaks the app
        self::$events = [];
    }

    private static function uuid(): string
    {
        $b = random_bytes(16);
        $b[6] = chr(ord($b[6]) & 0x0f | 0x40);
        $b[8] = chr(ord($b[8]) & 0x3f | 0x80);
        return vsprintf('%s%s-%s-%s-%s-%s%s%s', str_split(bin2hex($b), 4));
    }
}

// Sign-in
if (!$user) Pulseward::event('auth.login.failed', ['email' => $email, 'attributes' => ['reason' => $exists ? 'bad_password' : 'unknown_user']]);
else Pulseward::event('auth.login.succeeded', ['userId' => $user->id, 'email' => $email]);`,
    http: `# Any language: POST events (JSON, at most 500 events and 1 MB per request)
curl -X POST "$PULSEWARD_SECURITY_ENDPOINT/v1/events" \\
  -H "Authorization: Bearer $PULSEWARD_SECURITY_KEY" -H "Content-Type: application/json" \\
  -d '{"events":[{"id":"<uuid v4>","type":"auth.login.failed","timestamp":"2026-11-24T10:00:00Z",
       "ip":"203.0.113.7","actor":{"emailHash":"<sha256 of the trimmed, lowercased email>"},
       "route":"/login","method":"POST","attributes":{"reason":"bad_password"}}]}'
# -> {"accepted":1,"duplicates":0,"rejected":[]}  (resending an id is harmless; retry 429/5xx later)

# Pull the policy: cache it, poll every refreshSeconds with If-None-Match (304 = unchanged)
curl "$PULSEWARD_SECURITY_ENDPOINT/v1/policy" -H "Authorization: Bearer $PULSEWARD_SECURITY_KEY"
# -> {"blocklist":[{"kind":"ip","value":"203.0.113.7"}],"allowlist":[],"stepUp":[],"blockCountries":[],...}
# In a middleware: allowlist wins; refuse blocklisted IPs, CIDRs and accounts with 403, except
# account entries with "exceptKnownIps" for an IP the account signed in from before; also refuse
# IPs in "blockReputation" ranges, countries outside a non-empty "allowCountries" and user
# agents of the AI agent categories in "blockAgents" (tokens in the SDK's src/agents.ts).
# A blocked account also loses its sessions; "stepUp" entries ("Require new sign-in") end the
# account's sessions created before their "since".`,
  };
}

const TABS = [
  { value: "next", label: "Next.js", language: "ts" },
  { value: "express", label: "Express", language: "ts" },
  { value: "fastify", label: "Fastify / Hono", language: "ts" },
  { value: "php", label: "PHP", language: "php" },
  { value: "http", label: "Any language (HTTP)", language: "shell" },
] as const;

export function ConnectPage() {
  const s = useSecurity();
  const k = useConnectKey("security");
  const endpoint = `${window.location.origin}/ingest/security`;
  const code = snippets(endpoint, k.secret() ?? KEY);
  const [tab, setTab] = useState<string>("next");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <ConnectStatus module={security}>
        <Panel
          icon={<KeyRound />}
          title="1. Get a Security key"
          description="Node.js apps (Next.js, Express, Fastify, Hono on Node, Bun, Deno or Workers) send security events with the Pulseward security SDK (@pulseward/security), which also detects and blocks locally and pulls the policy from here. Other backends (PHP, Python, Go, ...) post the same events over HTTP. The key is a secret: server side only, never in a browser app."
        >
          <div className="flex flex-col gap-4">
            <ConnectKey k={k} label="Security key" defaultName="Security SDK" value={(key) => key} />
            <CodeBlock title="2. Set these in your app (.env)" language="shell" code={code.env} />
            <p className="m-0 text-sm text-ink-2">
              The SDK posts batches to /v1/events and polls /v1/policy every minute. Without endpoint and key it runs local-only: detection and blocking still work. Browser apps (Angular, React, Vue) report from their backend.
            </p>
          </div>
        </Panel>
        <Panel icon={<Code />} title="3. Wire it into your app">
          <Tabs value={tab} onValueChange={setTab} items={TABS.map((t) => ({ value: t.value, label: t.label }))}>
            {TABS.map((t) => (
              <TabPanel key={t.value} value={t.value} className="pt-4">
                <CodeBlock code={code[t.value]} title={t.label} language={t.language} />
              </TabPanel>
            ))}
          </Tabs>
        </Panel>
      </ConnectStatus>
      <CoveragePanel s={s} />
      <AiPromptPanel
        description="Or copy a prompt for the coding assistant working in your app (Claude Code, Cursor, Codex, ...): the SDK for Node.js apps, plain HTTP for PHP, Python, Go and others. It finds the sign-in flows, permission checks, admin actions and API routes, wires the reporting in monitor mode, adds tests and reports what it changed."
        text={integrationPrompt(endpoint)}
      />
    </div>
  );
}

/** A check of the coverage list: done once its events arrived, linked to exactly those events. */
// Checks read from the policy fetches, not from events: no event list to link to.
const FETCH_CHECKS = new Set(["policy", "guarded"]);

function checkItem(s: Sec, slug: string, c: CoverageCheck, testToken?: string) {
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
        {seen && FETCH_CHECKS.has(c.key) ? (
          <>
            Last <RelativeTime date={c.lastSeen!} />.
          </>
        ) : seen ? (
          <Link to={s.href("/events", { project: slug, type: c.type || null, range: "7d" })} className={textLink}>
            {fmt(c.count)} in 7 days, last <RelativeTime date={c.lastSeen!} />
          </Link>
        ) : (
          "Not seen in 7 days."
        )}
        {c.key === "block_test" && testToken && (
          // A one-column grid track of minmax(0, 1fr): the long command scrolls inside its block instead of widening the step.
          <span className="mt-2 grid grid-cols-[minmax(0,1fr)]">
            <CodeBlock title="Self-test (replace the URL with a guarded route of your app)" language="bash" code={`curl -i -H "X-Pulseward-Test: ${testToken}" https://your-app.example.com/api/me`} />
            <span className="mt-1 block text-sm">Expected: HTTP 403 with the header X-Pulseward-Test: blocked. Any other answer means the guard does not run on that route.</span>
          </span>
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
      description="What your app reported in the last 7 days. Trigger each flow once (a wrong password, a sign-in with an unknown email, a sign-up, a password reset, a forbidden page, an unknown URL), then refresh."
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
                <SdkNotice sdk={p.sdk} />
                <Steps orientation="vertical" items={p.checks.map((c) => checkItem(s, p.project, c, p.testToken))} />
              </section>
            );
          })}
        </div>
      )}
    </Panel>
  );
}
