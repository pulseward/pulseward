import { useState, type FormEvent } from "react";
import { ButtonLink } from "@/kernel/button-link";
import { Link } from "react-router";
import { Code, Plug, Settings } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { CopyField } from "@a31labs/rax/copy-field";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { TabPanel, Tabs } from "@a31labs/rax/tabs";
import { api, ApiError, projectPath } from "@/kernel/api";
import { errors } from "./index";
import { useProjectErrors } from "./lib";

/** The DSN for a key, as the errors ModuleDef defines it. */
const dsnFor = (key: string) => errors.ingest?.connection?.(key, window.location.origin).find((c) => c.label === "DSN")?.value ?? "";

const SNIPPETS = [
  {
    value: "browser",
    label: "Browser",
    title: "JavaScript (browser)",
    code: (dsn: string) => `npm install @sentry/browser

import * as Sentry from "@sentry/browser";

Sentry.init({
  dsn: "${dsn}",
  environment: "production",
  release: "my-app@1.0.0",
});`,
  },
  {
    value: "node",
    label: "Node.js",
    title: "JavaScript (Node.js)",
    code: (dsn: string) => `npm install @sentry/node

// instrument.js, loaded before anything else
const Sentry = require("@sentry/node");

Sentry.init({
  dsn: "${dsn}",
  environment: "production",
  release: "my-app@1.0.0",
});`,
  },
  {
    value: "python",
    label: "Python",
    title: "Python",
    code: (dsn: string) => `pip install sentry-sdk

import sentry_sdk

sentry_sdk.init(
    dsn="${dsn}",
    environment="production",
    release="my-app@1.0.0",
)`,
  },
  {
    value: "go",
    label: "Go",
    title: "Go",
    code: (dsn: string) => `go get github.com/getsentry/sentry-go

import "github.com/getsentry/sentry-go"

err := sentry.Init(sentry.ClientOptions{
	Dsn:         "${dsn}",
	Environment: "production",
	Release:     "my-app@1.0.0",
})
if err != nil {
	log.Fatalf("sentry.Init: %s", err)
}
defer sentry.Flush(2 * time.Second)`,
  },
  {
    value: "csp",
    label: "CSP reports",
    title: "Content Security Policy violation reports (HTTP header)",
    code: (dsn: string) => {
      const u = new URL(dsn);
      return `Content-Security-Policy: default-src 'self'; report-uri ${u.origin}/ingest/errors/api/1/security/?sentry_key=${decodeURIComponent(u.username)}`;
    },
  },
  {
    value: "feedback",
    label: "User feedback",
    title: "User feedback widget (browser)",
    code: (dsn: string) => `import * as Sentry from "@sentry/browser";

Sentry.init({
  dsn: "${dsn}",
  integrations: [Sentry.feedbackIntegration({ colorScheme: "system" })],
});

// Or ask after an error: the crash report dialog.
Sentry.showReportDialog({ eventId: Sentry.lastEventId() });`,
  },
];

export function SettingsPage() {
  const e = useProjectErrors();
  const canKeys = e.can("tenancy.keys.manage");
  const [name, setName] = useState("Sentry SDK");
  const [dsn, setDsn] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | Error | null>(null);
  const [tab, setTab] = useState(SNIPPETS[0]!.value);

  const create = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await api<{ secret: string }>(`${projectPath(e.org.slug, e.project.slug)}/keys`, { method: "POST", body: { name, module: "errors" } });
      setDsn(dsnFor(res.secret));
    } catch (err) {
      setError(err as Error);
    } finally {
      setBusy(false);
    }
  };
  const nameError = error instanceof ApiError ? error.fields.name : undefined;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Settings />} title="Settings" />
      <Panel
        icon={<Plug />}
        title="Connect your app"
        description="Pulseward speaks the Sentry protocol: keep the official Sentry SDK in your app and only point its DSN at Pulseward."
      >
        <div className="flex flex-col gap-5">
          <p className="m-0">
            A DSN (data source name) is the URL the SDK sends errors to. It contains an API key of this project that can only send errors, never read
            anything. Create one key per app or server, so you can revoke it on its own.
          </p>
          {dsn ? (
            <div className="flex flex-col gap-4">
              <Alert tone="warn">Copy the DSN now. It is shown only once and cannot be recovered.</Alert>
              <CopyField label="DSN" value={dsn} />
            </div>
          ) : canKeys ? (
            <form onSubmit={(ev) => void create(ev)} className="flex flex-col items-start gap-4">
              <Field label="Key name" hint="Where the key is used, e.g. the app or server." error={nameError} className="w-full max-w-md">
                <Input value={name} onChange={(ev) => setName(ev.target.value)} required maxLength={100} />
              </Field>
              <Button variant="primary" type="submit" loading={busy}>
                Create key and DSN
              </Button>
            </form>
          ) : (
            <Alert tone="info">You cannot create API keys in this project. Ask an admin for a DSN.</Alert>
          )}
          {error && !nameError && <Alert tone="danger">{error.message}</Alert>}
          {canKeys && (
            <div>
              <ButtonLink to={e.projectHref("/settings/keys")}>
                Manage API keys
              </ButtonLink>
            </div>
          )}
        </div>
      </Panel>
      <Panel icon={<Code />} title="Set up the SDK" description={dsn ? "Your DSN is filled in." : "Replace the placeholder with your DSN."}>
        <Tabs value={tab} onValueChange={setTab} items={SNIPPETS.map(({ value, label }) => ({ value, label }))}>
          {SNIPPETS.map((s) => (
            <TabPanel key={s.value} value={s.value} className="pt-4">
              <CodeBlock title={s.title} code={s.code(dsn ?? dsnFor("<key>"))} />
            </TabPanel>
          ))}
        </Tabs>
      </Panel>
    </div>
  );
}
