import { Link } from "react-router";
import { ButtonLink } from "@/kernel/button-link";
import { KeyRound, Plug } from "lucide-react";
import { CopyField } from "@a31labs/rax/copy-field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import prompt from "./INTEGRATION_PROMPT.md?raw";
import { useErrors } from "./lib";

/** The integration prompt with this server's URL filled in. */
export const integrationPrompt = (origin: string) => prompt.replaceAll("{{ORIGIN}}", origin);

export function ConnectPage() {
  const e = useErrors();
  const origin = window.location.origin;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <Panel
        icon={<KeyRound />}
        title="DSN"
        description="Apps keep the official Sentry SDK for their platform; only the DSN points here. A DSN belongs to a project and may ship in a browser bundle: it can only send events."
      >
        <div className="flex flex-col gap-4">
          {!e.project ? (
            <p className="m-0 text-sm text-ink-2">Select a project to create its DSN and see the setup snippets.</p>
          ) : e.can("errors.settings.manage") ? (
            <div>
              <ButtonLink to={e.href("/settings")}>
                Create a DSN for {e.project.name}
              </ButtonLink>
            </div>
          ) : (
            <p className="m-0 text-sm text-ink-2">Ask an admin of this project for a DSN.</p>
          )}
          <CopyField label="Source map uploads (SENTRY_URL)" value={origin} />
        </div>
      </Panel>
      <AiPromptPanel
        description="Paste this prompt into the coding assistant working in your app. It finds every runtime and error handler, sets up the official Sentry SDK with the DSN from an env var, wires releases and source maps, and reports what it changed."
        text={integrationPrompt(origin)}
      />
    </div>
  );
}
