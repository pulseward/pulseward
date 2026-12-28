// SPDX-License-Identifier: AGPL-3.0-only

import { Bot, Plug } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { TabPanel, Tabs } from "@a31labs/rax/tabs";
import { SetupToken } from "@/core/auth/routes";
import { useTenant } from "@/kernel/context";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { mcpCheckCommand, mcpCheckRequest, mcpPromptCommand, mcpSetupPrompt } from "@/kernel/mcp";
import { SetupDone, SetupSteps, StepLink, type SetupStep } from "@/kernel/setup-guide";
import { useParam } from "@/kernel/url-state";
import { modules } from "@/modules";
import { visibleModules, withFilters } from "./routing";
import { setupPrompt } from "./setup-prompt";
import { AllKeys } from "./connect-keys";
import { FinishSetup, FinishSetupProjects, useFinishSetup } from "./finish-setup";

/** The ways to connect, as `?way=` (default mcp): three to set up, `assistant` for an app that is set up already. */
const WAYS = [
  { value: "mcp", label: "AI assistant with MCP" },
  { value: "prompt", label: "Copy a prompt" },
  { value: "manual", label: "By hand" },
  { value: "assistant", label: "Already set up" },
];

/** /:org/connect (?project=, ?way=): connect an app to every product the user may see, by AI assistant over MCP, with a copied prompt, or by hand; or only an AI assistant to a finished setup. */
export function ConnectPage() {
  const { org, project, can, moduleEnabled } = useTenant();
  const { params, set } = useParam();
  const way = WAYS.some((w) => w.value === params.get("way")) ? params.get("way")! : "mcp";
  const products = visibleModules(modules, can, moduleEnabled);
  const q = { project: project?.slug };
  const finish = useFinishSetup(products, project?.slug ?? null);
  const request = mcpSetupPrompt(org.slug, project?.slug);
  const manual: SetupStep[] = [
    project
      ? { label: `Project ${project.name}`, done: true, description: <>The app sends its data to this project. Its API keys are in the <StepLink to={`/${org.slug}/${project.slug}/settings/keys`}>project settings</StepLink>.</> }
      : { label: "Pick or create a project for the app", description: <>One project per app, in the <StepLink to={`/${org.slug}/settings/projects`}>organization settings</StepLink>.</> },
    ...products.map((m) => ({
      label: `Connect ${m.label}`,
      done: !!finish.status?.[m.id]?.data,
      description: (
        <>
          {m.description}{" "}
          <StepLink to={withFilters(`/${org.slug}/${m.id}${m.nav.some((n) => n.path === "connect") ? "/connect" : ""}`, q)}>Open its setup</StepLink>
        </>
      ),
    })),
    { label: "Finish setup", description: "A notification channel and the recommended alert rules, below." },
  ];
  const mcp: SetupStep[] = [
    { label: "Connect your assistant to Pulseward", description: <SetupToken org={org} /> },
    {
      label: "Paste this into your assistant",
      description: (
        <div className="flex flex-col items-start gap-2">
          <CodeBlock code={request} wrap />
          <CopyForAI label="Copy prompt" prompt getText={() => request} />
          <span>
            In Claude Code you can type <code className="font-mono">{mcpPromptCommand("setup")}</code> instead.
          </span>
        </div>
      ),
    },
    {
      label: "Answer its questions",
      description: "It looks at your app, proposes a plan and asks before it creates anything. Then it sets up one product at a time. Finish setup below shows what is still open.",
    },
    {
      label: "Later: let it work through what is open",
      description: (
        <div className="flex flex-col items-start gap-2">
          <span>
            In Claude Code, this command looks through every product for regressions, new errors, firing alerts, security findings and failing monitors, fixes the causes in your
            repository and asks once before it resolves or comments anything in Pulseward. &quot;Fix with AI&quot; on an issue, trace, monitor or incident does the same for one
            problem; &quot;Analyze with AI&quot; on lists, findings, events and overviews reads and explains the view, filters included, without changing anything. For regular use,
            create a longer-lived token under <StepLink to={`/${org.slug}/connect?way=assistant${project ? `&project=${project.slug}` : ""}`}>Already set up</StepLink>.
          </span>
          <CodeBlock code={mcpCheckCommand(org.slug, project?.slug)} />
        </div>
      ),
    },
  ];
  const check = mcpCheckRequest(org.slug, project?.slug);
  const assistant: SetupStep[] = [
    { label: "Connect your assistant to Pulseward", description: <SetupToken org={org} assistant /> },
    {
      label: "Let it work through what is open",
      description: (
        <div className="flex flex-col items-start gap-2">
          <span>Paste this into your assistant. It lists what is open in every product, fixes the causes in your repository and asks before it changes anything in Pulseward.</span>
          <CodeBlock code={check} wrap />
          <CopyForAI label="Copy prompt" prompt getText={() => check} />
          <span>
            In Claude Code you can type <code className="font-mono">{mcpCheckCommand(org.slug, project?.slug)}</code> instead.
          </span>
        </div>
      ),
    },
    {
      label: "Or start from a single problem",
      description: "“Fix with AI” on an issue, trace, monitor or incident and “Analyze with AI” on lists, findings and overviews copy the matching prompt.",
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Connect" icon={<Plug />} />
      <SetupDone
        done={finish.settled ? finish.open === 0 : null}
        title={`Setup complete${project ? ` for ${project.name}` : ""}`}
        description={
          project
            ? "Every product receives data, alerts go to a notification channel and the recommended alert rules exist."
            : "Every product receives data and alerts have a notification channel. Choose a project in the top bar to check its alert rules."
        }
      >
        <Panel title={`Connect ${project ? project.name : "an app"} to Pulseward`} description="Choose one way to set up, or connect your AI assistant to an app that is set up already.">
          <Tabs value={way} onValueChange={(v) => set({ way: v }, true)} items={WAYS}>
            <TabPanel value="mcp" className="flex flex-col gap-4 pt-4">
              <p className="m-0 text-sm text-ink-2">
                <strong className="text-ink">Your assistant does everything:</strong> it changes your app and configures Pulseward itself (keys, environments,
                notification channel, uptime monitors, alert rules). Works with Claude Code, Cursor, Codex and other MCP clients.
              </p>
              <SetupSteps steps={mcp} />
            </TabPanel>
            <TabPanel value="prompt" className="flex flex-col gap-4 pt-4">
              <p className="m-0 text-sm text-ink-2">
                <strong className="text-ink">Your assistant changes your app, you click in Pulseward:</strong> for assistants without MCP. It tells you
                exactly which keys to create (API keys for all products, below, makes them in one step); Finish setup below then creates the alert rules.
              </p>
              {products.some((m) => m.setupPrompt) && (
                <div className="flex flex-col gap-3 rounded-ctl border border-line p-4 sm:flex-row sm:items-center sm:justify-between">
                  <p className="m-0 flex min-w-0 items-center gap-2 text-sm text-ink-2">
                    <Bot aria-hidden size={18} className="shrink-0" /> Paste it into the coding assistant working in your app.
                  </p>
                  <div className="shrink-0">
                    <CopyForAI label="Copy setup prompt" prompt getText={() => setupPrompt(products, { origin: window.location.origin, org, project })} />
                  </div>
                </div>
              )}
            </TabPanel>
            <TabPanel value="manual" className="pt-4">
              <SetupSteps steps={manual} />
            </TabPanel>
            <TabPanel value="assistant" className="flex flex-col gap-4 pt-4">
              <p className="m-0 text-sm text-ink-2">
                <strong className="text-ink">Pulseward already receives your data:</strong> connect Claude Code, Cursor, Codex or another MCP client to investigate and fix
                what it finds. No setup needed.
              </p>
              <SetupSteps steps={assistant} />
            </TabPanel>
          </Tabs>
        </Panel>
        <Panel
          title="Finish setup"
          description={project ? `What is still open in ${project.name}: data, a notification channel and the recommended alert rules.` : "Open steps per project: data, a notification channel and the recommended alert rules. Pick a project for its checklist."}
        >
          {project ? <FinishSetup products={products} project={project} s={finish} /> : <FinishSetupProjects products={products} />}
        </Panel>
        {products.some((m) => m.ingest?.env) && (
          <Panel title="API keys for all products" description="Creates one key per product in one step and shows the app's .env. Keys stay separate per product: the DSN may be public, the others are secret.">
            <AllKeys products={products} />
          </Panel>
        )}
      </SetupDone>
    </div>
  );
}
