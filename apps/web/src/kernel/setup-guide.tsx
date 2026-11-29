// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { textLink } from "./entity-link";
import { ChevronDown, ChevronUp, Plug, Rocket } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Steps } from "@a31labs/rax/steps";
import { useTenant } from "./context";
import { CopyForAI } from "./copy-for-ai";
import type { ModuleDef } from "./module";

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
      {prompt && <CopyForAI label="Set up with AI" prompt getText={prompt} />}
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

/**
 * The body of a Connect page. Open (`done` false): the instructions as they are. Done: a confirmation first, so a
 * finished setup reads as finished at a glance, with the instructions below it (shown by default, "Hide setup
 * instructions" folds them). `null` = still loading.
 */
export function SetupDone({ done, title, description, children }: { done: boolean | null; title: string; description?: ReactNode; children: ReactNode }) {
  const [show, setShow] = useState(true);
  if (done === null) return <Skeleton width="100%" className="h-24" />;
  if (!done) return <>{children}</>;
  return (
    <>
      <Alert tone="ok" title={title}>
        <div className="flex flex-col items-start gap-3">
          {description}
          <Button size="sm" variant="secondary" onClick={() => setShow(!show)} aria-expanded={show}>
            {show ? <ChevronUp aria-hidden /> : <ChevronDown aria-hidden />} {show ? "Hide" : "Show"} setup instructions
          </Button>
        </div>
      </Alert>
      {show && children}
    </>
  );
}

/** How often a Connect page checks for the first data while it is not set up. */
export const CONNECT_POLL_MS = 5000;

/** A product's Connect page body: done once the product ever received data in the current scope (`summary().setUp`). */
export function ConnectStatus({ module: m, children }: { module: ModuleDef; children: ReactNode }) {
  const { org, project } = useTenant();
  const key = `${org.slug}|${project?.slug ?? ""}`;
  const [state, setState] = useState<{ key: string; setUp: boolean } | null>(null);
  useEffect(() => {
    const summary = m.summary;
    if (!summary) return;
    const ctl = new AbortController();
    // Until data arrives, check again every CONNECT_POLL_MS while the tab is visible, so the page
    // turns to "set up" while the user sends the first event; stops once set up or unmounted.
    let timer: ReturnType<typeof setTimeout> | undefined;
    let running = false;
    let done = false;
    const check = () => {
      timer = undefined;
      if (done || running || document.hidden) return; // a hidden tab resumes on visibilitychange
      running = true;
      summary(org.slug, ctl.signal, project?.slug)
        .then((s) => s.setUp, () => false) // a failed check shows the instructions
        .then((setUp) => {
          running = false;
          if (ctl.signal.aborted) return;
          setState({ key, setUp });
          done = setUp;
          if (!setUp) timer = setTimeout(check, CONNECT_POLL_MS);
        });
    };
    const onVisibility = () => {
      if (!document.hidden && timer === undefined) check();
    };
    check();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      ctl.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisibility);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key covers org and project
  }, [m, key]);
  const done = !m.summary ? false : state?.key === key ? state.setUp : null;
  return (
    <SetupDone
      done={done}
      title={`${m.label} is set up${project ? ` for ${project.name}` : ""}`}
      description="Data has arrived. The instructions are still here for another app or platform."
    >
      {children}
    </SetupDone>
  );
}
