import type { ReactNode } from "react";
import { Link } from "react-router";
import { textLink } from "./entity-link";
import { Bot, Plug, Rocket } from "lucide-react";
import { ButtonLink } from "@a31labs/rax/button";
import { Panel } from "@a31labs/rax/panel";
import { Steps } from "@a31labs/rax/steps";
import { CopyForAI } from "./copy-for-ai";

export type SetupStep = { label: ReactNode; description?: ReactNode };

/** The product's integration prompt (lazy) for the "With your AI assistant" option above the manual steps. */
export type SetupPrompt = () => Promise<string>;

/**
 * A product view not set up yet (`active`): its empty figures and charts stay behind, greyed out and inert, with
 * "Start setup" (`href`, the product's Connect page) and "Set up with AI" (`prompt`) in front. With `title`, the
 * buttons sit in a card near the top (a whole page); without, centred (a panel). `className` lays out the children.
 */
export function SetupOverlay({ active, href, prompt, title, description, className, children }: {
  active: boolean;
  href: string;
  prompt?: SetupPrompt;
  title?: string;
  description?: string;
  className?: string;
  children: ReactNode;
}) {
  const buttons = (
    <div className="flex flex-wrap gap-2">
      <ButtonLink href={href} variant="primary">
        <Plug aria-hidden /> Start setup
      </ButtonLink>
      {prompt && <CopyForAI label="Set up with AI" max={Infinity} getText={prompt} />}
    </div>
  );
  return (
    <div className="relative h-full">
      <div className={`${className ?? ""} ${active ? "pointer-events-none opacity-40 grayscale select-none" : ""}`} inert={active} aria-hidden={active || undefined}>
        {children}
      </div>
      {active &&
        (title ? (
          <div className="absolute inset-x-0 top-0 flex justify-center px-4 pt-16">
            <Panel className="w-full max-w-md" icon={<Rocket />} title={title} description={description}>
              {buttons}
            </Panel>
          </div>
        ) : (
          <div className="absolute inset-0 grid place-items-center">{buttons}</div>
        ))}
    </div>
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
    <Link to={to} className={textLink}>
      {children}
    </Link>
  );
}
