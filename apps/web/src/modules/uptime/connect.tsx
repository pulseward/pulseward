// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Globe, HeartPulse, Plug, Upload } from "lucide-react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { TabPanel, Tabs } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import { ConnectStatus } from "@/kernel/setup-guide";
import { ImportDialog } from "./import";
import { uptime } from ".";
import prompt from "./INTEGRATION_PROMPT.md?raw";
import { useUptime } from "./lib";

/** The integration prompt with this server's URL filled in. */
export const integrationPrompt = (origin: string) => prompt.replaceAll("{{ORIGIN}}", origin);

/** The env var of one job (its push URL) and ways to ping it. */
export function snippets(origin: string) {
  return {
    env: `# One per job: the push URL from the heartbeat monitor's page
PULSEWARD_HEARTBEAT_NIGHTLY_BACKUP_URL=${origin}/api/v1/uptime/heartbeat/<token>`,
    shell: `# Cron line or script: /start marks the run, /<exit code> ends it (0 = success)
URL="$PULSEWARD_HEARTBEAT_NIGHTLY_BACKUP_URL"
curl -fsS -m 10 "$URL/start" > /dev/null
/usr/local/bin/backup.sh
curl -fsS -m 10 --retry 3 "$URL/$?" > /dev/null`,
    node: `// Never throws and never delays the job by more than 5 s.
export async function heartbeat(url: string | undefined, what: "start" | "success" | "fail", message?: string) {
  if (!url) return;
  try {
    await fetch(what === "success" ? url : \`\${url}/\${what}\`, {
      method: message ? "POST" : "GET",
      body: message, // kept with the ping (first 10 KB); no secrets
      signal: AbortSignal.timeout(5000),
    });
  } catch {
    // Pulseward unreachable: the job goes on.
  }
}

await heartbeat(process.env.PULSEWARD_HEARTBEAT_NIGHTLY_BACKUP_URL, "start");`,
    kuma: `# Uptime Kuma push URLs keep working (monitors imported from a Kuma backup keep their tokens):
${origin}/api/push/<token>?status=up&msg=OK&ping=`,
  };
}

const TABS = [
  { value: "shell", label: "Shell / cron" },
  { value: "node", label: "Node.js" },
  { value: "kuma", label: "Uptime Kuma" },
] as const;

export function ConnectPage() {
  const u = useUptime();
  const origin = window.location.origin;
  const s = snippets(origin);
  const canManage = u.can("uptime.monitors.manage");
  const [tab, setTab] = useState<string>("shell");
  const [importing, setImporting] = useState(false);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <ConnectStatus module={uptime}>
        <Panel
          icon={<Globe />}
          title="1. Check your app from outside"
          description="Monitors live in Pulseward, nothing to install. Checks run from this server and reach only public addresses. Point an HTTP monitor at a health endpoint without authentication that answers 200 when the app can serve requests and 503 otherwise."
        >
          {canManage ? (
            <div className="flex flex-wrap gap-2">
              <ButtonLink href={u.href("/monitors/new", { type: "http" })} variant="primary">
                New HTTP monitor
              </ButtonLink>
              <Button onClick={() => setImporting(true)}>
                <Upload aria-hidden size={16} /> Import monitors
              </Button>
            </div>
          ) : (
            <p className="m-0 text-sm text-ink-2">Ask a project member to create monitors for you.</p>
          )}
        </Panel>
        <Panel
          icon={<HeartPulse />}
          title="2. Heartbeats for scheduled jobs"
          description="Create a heartbeat monitor per job; its page shows the push URL. The job calls it when it succeeds, and the monitor goes down when no ping arrives in time."
          actions={
            canManage && (
              <ButtonLink size="sm" href={u.href("/monitors/new", { type: "heartbeat" })}>
                New heartbeat monitor
              </ButtonLink>
            )
          }
        >
          <div className="flex flex-col gap-4">
            <CodeBlock title="Set in the job's environment (.env)" language="shell" code={s.env} />
            <Tabs value={tab} onValueChange={setTab} items={TABS.map((t) => ({ value: t.value, label: t.label }))}>
              {TABS.map((t) => (
                <TabPanel key={t.value} value={t.value} className="pt-4">
                  <CodeBlock code={s[t.value]} title={t.label} language={t.value === "node" ? "ts" : "shell"} />
                </TabPanel>
              ))}
            </Tabs>
          </div>
        </Panel>
        <AiPromptPanel
          description="Or copy a prompt for the coding assistant working in your app (Claude Code, Cursor, Codex, ...). It adds a health endpoint, wires heartbeats into every scheduled job and writes pulseward-monitors.json for you to import here."
          text={integrationPrompt(origin)}
        />
      </ConnectStatus>
      {importing && <ImportDialog onClose={() => setImporting(false)} onDone={() => undefined} />}
    </div>
  );
}
