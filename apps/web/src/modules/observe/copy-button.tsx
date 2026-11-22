import { useState } from "react";
import { Sparkles } from "lucide-react";
import { Button } from "@a31labs/rax/button";

// ponytail: module-local stand-in for the shared kernel CopyForAI (same props); swap when it lands.
/** Copies a self-contained Markdown text for pasting into an AI assistant. */
export function CopyForAI({ getText, label = "Copy for AI" }: { getText: () => string; label?: string }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle");
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(getText());
      setState("copied");
    } catch {
      setState("failed");
    }
    setTimeout(() => setState("idle"), 2000);
  };
  return (
    <Button size="sm" variant="ghost" onClick={() => void copy()} aria-live="polite">
      <Sparkles aria-hidden className="size-4" />
      {state === "copied" ? "Copied" : state === "failed" ? "Copy blocked" : label}
    </Button>
  );
}
