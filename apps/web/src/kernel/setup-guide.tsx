import type { ReactNode } from "react";
import { Link } from "react-router";
import { Bot, Rocket } from "lucide-react";
import { Panel } from "@a31labs/rax/panel";
import { Steps } from "@a31labs/rax/steps";
import { CopyForAI } from "./copy-for-ai";

export type SetupStep = { label: ReactNode; description?: ReactNode };

/** The product's integration prompt (lazy) for the "With your AI assistant" option above the manual steps. */
export type SetupPrompt = () => Promise<string>;

/** Numbered first steps for a product without data yet: replaces the empty state of an overview or list. */
export function SetupGuide({ title, description, steps, prompt }: { title: string; description?: string; steps: SetupStep[]; prompt?: SetupPrompt }) {
  return (
    <Panel icon={<Rocket />} title={title} description={description}>
      <SetupSteps steps={steps} prompt={prompt} />
    </Panel>
  );
}

/**
 * The numbered steps alone, for a place that already sits in a panel. With `prompt`, two ways are
 * offered: copy a prompt for the user's coding assistant, or follow the steps by hand.
 */
export function SetupSteps({ steps, prompt }: { steps: SetupStep[]; prompt?: SetupPrompt }) {
  const list = <Steps orientation="vertical" items={steps.map((s, i) => ({ ...s, status: i === 0 ? "current" : "todo" }))} />;
  if (!prompt) return list;
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col gap-3 rounded-ctl border border-line p-4 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex min-w-0 flex-col gap-1">
          <h3 className="m-0 flex items-center gap-2 text-base font-semibold">
            <Bot aria-hidden size={18} /> With your AI assistant
          </h3>
          <p className="m-0 text-sm text-ink-2">
            Copies a prompt. Paste it into the coding assistant working in your app (Claude Code, Cursor, Codex, ...): it does the integration and tells you
            what to create here.
          </p>
        </div>
        <div className="shrink-0">
          <CopyForAI label="Copy setup prompt" max={Infinity} getText={prompt} />
        </div>
      </div>
      <h3 className="m-0 text-base font-semibold">Or by hand</h3>
      {list}
    </div>
  );
}

/** An inline link inside a step's text. */
export function StepLink({ to, children }: { to: string; children: ReactNode }) {
  return (
    <Link to={to} className="text-accent-text underline underline-offset-2">
      {children}
    </Link>
  );
}
