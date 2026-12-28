// SPDX-License-Identifier: AGPL-3.0-only

import type { ReactNode } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Panel } from "@a31labs/rax/panel";

// Module level, so it runs on mount only. Focusing also scrolls the codes into view and announces them.
const focusOnMount = (el: HTMLElement | null) => {
  el?.focus();
};

// Its own file: the sign-up pages are in the initial bundle and must not pull in the account page.
export function RecoveryCodes({ codes, hint, onDone }: { codes: string[]; hint?: ReactNode; onDone: () => void }) {
  const text = codes.join("\n");
  function download() {
    const url = URL.createObjectURL(new Blob([`Pulseward recovery codes\n\n${text}\n`], { type: "text/plain" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = "pulseward-recovery-codes.txt";
    link.click();
    URL.revokeObjectURL(url);
  }
  return (
    <Panel
      ref={focusOnMount}
      tabIndex={-1}
      title="Recovery codes"
      footer={
        <>
          <Button onClick={download}>Download</Button>
          <Button variant="primary" onClick={onDone}>
            I stored them safely
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        <Alert tone="warn">These codes are shown only once. Each one replaces your second factor a single time when you sign in.</Alert>
        {hint && <p className="text-ink-2">{hint}</p>}
        <CodeBlock code={text} title="Recovery codes" />
      </div>
    </Panel>
  );
}
