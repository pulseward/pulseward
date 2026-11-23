import { Plug } from "lucide-react";
import { PageHeader } from "@a31labs/rax/page-header";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import prompt from "./INTEGRATION_PROMPT.md?raw";

/** The integration prompt with this server's URL filled in. */
export const integrationPrompt = (origin: string) => prompt.replaceAll("{{ORIGIN}}", origin);

export function ConnectPage() {
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <AiPromptPanel
        description="Paste this prompt into the coding assistant working in your app. It adds a health endpoint, wires heartbeats into every scheduled job and writes pulseward-monitors.json for you to import in Monitors > Import."
        text={integrationPrompt(window.location.origin)}
      />
    </div>
  );
}
