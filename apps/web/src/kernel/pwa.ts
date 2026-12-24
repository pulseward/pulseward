// SPDX-License-Identifier: AGPL-3.0-only

import { useSyncExternalStore } from "react";
import { hostedPage } from "./hosted";

type InstallEvent = Event & { prompt: () => Promise<unknown> };

let event: InstallEvent | null = null;
const listeners = new Set<() => void>();
const setEvent = (e: InstallEvent | null) => {
  event = e;
  listeners.forEach((l) => l());
};

// Chromium only, and only while the app is not installed. Listens from the first import on: the event comes once, early.
window.addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  setEvent(e as InstallEvent);
});
window.addEventListener("appinstalled", () => setEvent(null));

/** Opens the browser's install dialog; null where it offers none (installed, Safari, Firefox, plain HTTP). */
export function useInstall(): (() => void) | null {
  const e = useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => event,
  );
  return (
    e &&
    (() => {
      setEvent(null); // an event prompts once
      void e.prompt();
    })
  );
}

/** Registers public/sw.js (HTTPS or localhost only), not on a status page's custom domain. */
export function registerServiceWorker() {
  if (import.meta.env.PROD && !hostedPage && "serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(() => {}); // blocked by the browser: the app works without it
  }
}
