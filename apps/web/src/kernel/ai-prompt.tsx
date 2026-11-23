import { Bot } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Panel } from "@a31labs/rax/panel";
import { CopyForAI } from "./copy-for-ai";

/** An integration prompt to paste into the coding assistant working in the user's app, shown and copyable. */
export function AiPromptPanel({ description, text }: { description: string; text: string }) {
  return (
    <Panel icon={<Bot />} title="Integrate with an AI assistant" description={description} actions={<CopyForAI size="sm" label="Copy prompt" max={Infinity} getText={() => text} />}>
      <div className="max-h-[32rem] overflow-y-auto">
        <CodeBlock title="INTEGRATION_PROMPT.md" language="markdown" code={text} wrap />
      </div>
    </Panel>
  );
}
