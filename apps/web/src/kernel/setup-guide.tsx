import type { ReactNode } from "react";
import { Link } from "react-router";
import { textLink } from "./entity-link";
import { Plug, Rocket } from "lucide-react";
import { ButtonLink } from "@a31labs/rax/button";
import { Panel } from "@a31labs/rax/panel";
import { Steps } from "@a31labs/rax/steps";
import { CopyForAI } from "./copy-for-ai";

/** `done` marks a step already completed; the first open one is the current step. */
export type SetupStep = { label: ReactNode; description?: ReactNode; done?: boolean };

/** The product's integration prompt (lazy), for "Set up with AI". */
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
    <div className="flex flex-wrap justify-center gap-2">
      <ButtonLink href={href} variant="primary">
        <Plug aria-hidden /> Start setup
      </ButtonLink>
      {prompt && <CopyForAI label="Set up with AI" max={Infinity} getText={prompt} />}
    </div>
  );
  return (
    <div className={`relative h-full ${active && !title ? "min-h-24" : ""}`}>{/* min-h: the centred buttons may wrap to two rows over a compact phone grid */}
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

/** Numbered steps for a place that already sits in a panel; `done` steps show a check, the first open one is current. */
export function SetupSteps({ steps }: { steps: SetupStep[] }) {
  const current = steps.findIndex((s) => !s.done);
  return (
    <Steps
      orientation="vertical"
      items={steps.map(({ done, ...s }, i) => ({ ...s, status: done ? "done" : i === current ? "current" : "todo" }))}
    />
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
