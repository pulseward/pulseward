// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useRef, useState } from "react";
import { useBlocker } from "react-router";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";

/** Whether a form's values differ from those it opened with; a new `key` (a template picked, a save) takes the current ones as the start. */
export function useUnsaved(form: unknown, key: string | number = "") {
  const now = JSON.stringify(form);
  const [start, setStart] = useState({ key, now });
  if (start.key !== key) setStart({ key, now });
  return start.key === key && start.now !== now;
}

/** Asks before a page with unsaved input is left; `leave` runs a navigation without asking (after a save or delete). */
export function useLeaveGuard(dirty: boolean) {
  const free = useRef(false);
  const blocker = useBlocker(({ currentLocation, nextLocation }) => dirty && !free.current && currentLocation.pathname !== nextLocation.pathname);
  useEffect(() => {
    if (!dirty) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    addEventListener("beforeunload", warn);
    return () => removeEventListener("beforeunload", warn);
  }, [dirty]);
  return {
    leave: (go: () => void) => {
      free.current = true;
      go();
    },
    dialog: (
      <ConfirmDialog
        open={blocker.state === "blocked"}
        onOpenChange={(o) => !o && blocker.reset?.()}
        title="Discard changes?"
        description="What you entered on this page is not saved."
        confirmLabel="Discard"
        onConfirm={() => blocker.proceed?.()}
      />
    ),
  };
}
