// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Code, FileCode, KeyRound, MessageSquareText, Plug } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { TabPanel, Tabs } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import { ConnectStatus } from "@/kernel/setup-guide";
import { ConnectKey, useConnectKey } from "@/kernel/connect-key";
import { errors } from ".";
import prompt from "./INTEGRATION_PROMPT.md?raw";

/** The integration prompt with this server's URL filled in. */
export const integrationPrompt = (origin: string) => prompt.replaceAll("{{ORIGIN}}", origin);

/** The DSN of an ingest key (same format as the ModuleDef's `ingest.connection`). */
export const dsnFor = (key: string, origin: string) => `${origin.replace("://", `://${key}@`)}/ingest/errors/1`;

/** The app's env vars: the DSN for server and browser, environment and release. */
export const envFile = (dsn: string) => `SENTRY_DSN=${dsn}
# Browser bundles: the same value in a public variable (VITE_SENTRY_DSN for Vite)
NEXT_PUBLIC_SENTRY_DSN=${dsn}
SENTRY_ENVIRONMENT=production
# The git SHA or version of the deploy; source maps are uploaded for the same value
SENTRY_RELEASE=`;

/** CI only (the upload key is a secret): sentry-cli and the Sentry bundler plugins read these (source maps, releases, deploys). */
export const uploadEnv = (origin: string, key: string, org: string, project: string) => `SENTRY_URL=${origin}
SENTRY_AUTH_TOKEN=${key}
SENTRY_ORG=${org}
SENTRY_PROJECT=${project}

# Without a bundler plugin (withSentryConfig, @sentry/vite-plugin) upload after the build:
npx @sentry/cli sourcemaps inject ./dist
npx @sentry/cli sourcemaps upload --release "$SENTRY_RELEASE" ./dist

# Release with its commits (the bundler plugins create and finalize it themselves):
npx @sentry/cli releases new "$SENTRY_RELEASE"
npx @sentry/cli releases set-commits "$SENTRY_RELEASE" --local
npx @sentry/cli releases finalize "$SENTRY_RELEASE"
# After each deploy:
npx @sentry/cli releases deploys "$SENTRY_RELEASE" new -e production`;

// Minimal setups reading the env vars above. No tracesSampleRate: Pulseward keeps errors, not traces.
const SNIPPETS = [
  {
    value: "next",
    label: "Next.js",
    code: `npm install @sentry/nextjs

// instrumentation.ts
import * as Sentry from "@sentry/nextjs";

export function register() {
  Sentry.init({
    dsn: process.env.SENTRY_DSN,
    environment: process.env.SENTRY_ENVIRONMENT,
    release: process.env.SENTRY_RELEASE,
  });
}
export const onRequestError = Sentry.captureRequestError;

// instrumentation-client.ts
import * as Sentry from "@sentry/nextjs";

Sentry.init({ dsn: process.env.NEXT_PUBLIC_SENTRY_DSN });

// next.config.ts: uploads source maps when SENTRY_AUTH_TOKEN is set (CI)
import { withSentryConfig } from "@sentry/nextjs";

export default withSentryConfig(nextConfig, {
  org: process.env.SENTRY_ORG,
  project: process.env.SENTRY_PROJECT,
  sentryUrl: process.env.SENTRY_URL,
  authToken: process.env.SENTRY_AUTH_TOKEN,
  silent: !process.env.CI,
});`,
  },
  {
    value: "node",
    label: "Node.js",
    code: `npm install @sentry/node

// instrument.js, loaded before anything else (node --import ./instrument.js app.js)
import * as Sentry from "@sentry/node";

Sentry.init({
  dsn: process.env.SENTRY_DSN,
  environment: process.env.SENTRY_ENVIRONMENT,
  release: process.env.SENTRY_RELEASE,
});`,
  },
  {
    value: "browser",
    label: "Browser",
    code: `npm install @sentry/browser

import * as Sentry from "@sentry/browser";

Sentry.init({
  dsn: import.meta.env.VITE_SENTRY_DSN,
  environment: import.meta.env.MODE,
  release: import.meta.env.VITE_SENTRY_RELEASE,
});`,
  },
  {
    value: "python",
    label: "Python",
    code: `pip install sentry-sdk

import sentry_sdk

# Reads SENTRY_DSN, SENTRY_ENVIRONMENT and SENTRY_RELEASE from the environment.
sentry_sdk.init()`,
  },
];

/** Optional extras of the official SDK: the user feedback widget and CSP violation reports. */
const EXTRAS = [
  {
    value: "feedback",
    label: "User feedback",
    title: "Feedback widget (browser)",
    code: () => `import * as Sentry from "@sentry/browser"; // or your framework's Sentry package

Sentry.init({
  dsn: process.env.NEXT_PUBLIC_SENTRY_DSN,
  integrations: [Sentry.feedbackIntegration({ colorScheme: "system", showBranding: false })],
});

// Or ask after an error: the crash report dialog.
Sentry.showReportDialog({ eventId: Sentry.lastEventId() });`,
  },
  {
    value: "csp",
    label: "CSP reports",
    title: "Content-Security-Policy header",
    code: (key: string, origin: string) => `Content-Security-Policy: default-src 'self'; report-uri ${origin}/ingest/errors/api/1/security/?sentry_key=${key}`,
  },
];

export function ConnectPage() {
  const k = useConnectKey("errors");
  const origin = window.location.origin;
  const [tab, setTab] = useState(SNIPPETS[0]!.value);
  const [extra, setExtra] = useState(EXTRAS[0]!.value);
  const ingest = k.secret("ingest");
  const upload = k.secret("upload");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <ConnectStatus module={errors}>
        <Panel
          icon={<KeyRound />}
          title="1. Get the DSN"
          description="Apps keep the official Sentry SDK for their platform; only the DSN points here. A DSN belongs to one project and may ship in a browser bundle: it can only send events."
        >
          <div className="flex flex-col gap-4">
            <ConnectKey k={k} label="DSN" defaultName="Sentry SDK" value={(key) => dsnFor(key, origin)} />
            <CodeBlock title="2. Set it in your app (.env)" language="shell" code={envFile(ingest ? dsnFor(ingest, origin) : dsnFor("<key>", origin))} />
          </div>
        </Panel>
        <Panel icon={<Code />} title="3. Initialize the SDK" description="Without a DSN the SDK stays disabled, so local runs and tests send nothing. Leave tracing off: traces belong in Observe.">
          <Tabs value={tab} onValueChange={setTab} items={SNIPPETS.map(({ value, label }) => ({ value, label }))}>
            {SNIPPETS.map((s) => (
              <TabPanel key={s.value} value={s.value} className="pt-4">
                <CodeBlock title={s.label} language={s.value === "python" ? "python" : "ts"} code={s.code} />
              </TabPanel>
            ))}
          </Tabs>
        </Panel>
        <Panel
          icon={<FileCode />}
          title="4. Source maps and releases (optional)"
          description="Source maps give readable stack traces of minified code; releases add commits and deploys to the release page and make 'Resolve in next release' work before the first event. An upload key is a secret: set it in CI only, never in the app or the repo."
        >
          <div className="flex flex-col gap-4">
            {k.project && <ConnectKey k={k} kind="upload" picker={false} label="upload key" defaultName="Source maps (CI)" value={(key) => key} />}
            <CodeBlock title="CI environment" language="shell" code={uploadEnv(origin, upload ?? "<upload key>", k.org.slug, k.project?.slug ?? "<project>")} />
          </div>
        </Panel>
        <Panel icon={<MessageSquareText />} title="5. More signals (optional)" description="Both arrive as Errors data: feedback on the Feedback page, CSP reports as issues.">
          <Tabs value={extra} onValueChange={setExtra} items={EXTRAS.map(({ value, label }) => ({ value, label }))}>
            {EXTRAS.map((s) => (
              <TabPanel key={s.value} value={s.value} className="pt-4">
                <CodeBlock title={s.title} language={s.value === "csp" ? "shell" : "ts"} code={s.code(ingest ?? "<key>", origin)} />
              </TabPanel>
            ))}
          </Tabs>
        </Panel>
        <AiPromptPanel
          description="Or copy a prompt for the coding assistant working in your app (Claude Code, Cursor, Codex, ...). It finds every runtime and error handler, sets up the official Sentry SDK with the DSN from an env var, wires releases and source maps, and reports what it changed."
          text={integrationPrompt(origin)}
        />
      </ConnectStatus>
    </div>
  );
}
