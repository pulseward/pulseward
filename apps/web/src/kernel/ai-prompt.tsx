import { Bot } from "lucide-react";
import { Panel } from "@a31labs/rax/panel";
import { CopyForAI } from "./copy-for-ai";

/**
 * An integration prompt for the coding assistant working in the user's app: what it does and a copy
 * button. The prompt itself is not shown; it is long and only useful pasted.
 */
export function AiPromptPanel({ description, text }: { description: string; text: string }) {
  return (
    <Panel icon={<Bot />} title="Let your AI assistant do it">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <p className="m-0 min-w-0 text-sm text-ink-2">{description}</p>
        <div className="shrink-0">
          <CopyForAI label="Copy setup prompt" max={Infinity} getText={() => text} />
        </div>
      </div>
    </Panel>
  );
}
