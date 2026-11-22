import { useState, type ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import { IconButton } from "@a31labs/rax/icon-button";

// ponytail: module-local stand-in for the shared kernel Copyable (same props); swap when it lands.
/** A value with a copy button next to it; `display` replaces the shown text (e.g. a link). */
export function Copyable({ value, display }: { value: string; display?: ReactNode }) {
  const [copied, setCopied] = useState(false);
  return (
    <span className="inline-flex max-w-full min-w-0 items-center gap-1 align-middle">
      <span className="min-w-0 break-all">{display ?? value}</span>
      <IconButton
        size="sm"
        variant="ghost"
        className="shrink-0"
        label={copied ? "Copied" : `Copy ${value.length > 40 ? "value" : value}`}
        icon={copied ? <Check aria-hidden /> : <Copy aria-hidden />}
        onClick={(e) => {
          e.stopPropagation();
          void navigator.clipboard.writeText(value).then(() => {
            setCopied(true);
            setTimeout(() => setCopied(false), 1500);
          });
        }}
      />
    </span>
  );
}
