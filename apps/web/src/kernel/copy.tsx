import type { ReactNode } from "react";
import { Copy } from "lucide-react";
import { IconButton } from "@a31labs/rax/icon-button";
import { useToast } from "@a31labs/rax/toast";

/**
 * Copies text: the async Clipboard API, else a hidden textarea and execCommand (http origins, old
 * browsers). Text still loading goes in a ClipboardItem first, so Safari keeps the click's permission.
 */
export async function copyText(pending: string | Promise<string>): Promise<void> {
  if (typeof pending !== "string" && typeof ClipboardItem !== "undefined" && navigator.clipboard?.write) {
    try {
      await navigator.clipboard.write([new ClipboardItem({ "text/plain": pending.then((t) => new Blob([t], { type: "text/plain" })) })]);
      return;
    } catch {
      // Unsupported or denied: try the plain ways below.
    }
  }
  const text = await pending;
  try {
    await navigator.clipboard.writeText(text);
    return;
  } catch {
    // Not a secure context or permission denied: fall back below.
  }
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.setAttribute("readonly", "");
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  document.body.append(ta);
  ta.select();
  const ok = document.execCommand("copy");
  ta.remove();
  if (!ok) throw new Error("Copying is blocked in this browser.");
}

/** Copies and confirms with a toast that dismisses itself; a failure stays until dismissed. */
export function useCopy() {
  const toast = useToast();
  return async (text: string | Promise<string>, title: string) => {
    try {
      await copyText(text);
      const id = toast.show({ title, tone: "ok" });
      setTimeout(() => toast.dismiss(id), 2500);
      return true;
    } catch (err) {
      toast.show({ title: "Could not copy", description: (err as Error).message, tone: "danger" });
      return false;
    }
  };
}

/**
 * A value with a small copy button ("Everything is actionable"). `display` replaces the shown text
 * (e.g. a link to the filtered list); `what` names the value for the button label and toast.
 */
export function Copyable({ value, what, display, mono }: { value: string; what: string; display?: ReactNode; mono?: boolean }) {
  const copy = useCopy();
  return (
    <span className="inline-flex max-w-full min-w-0 items-center gap-1">
      <span className={`min-w-0 break-all ${mono ? "font-mono" : ""}`}>{display ?? value}</span>
      <IconButton size="sm" variant="ghost" icon={<Copy aria-hidden size={14} />} label={`Copy ${what}`} onClick={() => void copy(value, `Copied ${what}`)} />
    </span>
  );
}
