// SPDX-License-Identifier: AGPL-3.0-only

import { api } from "./api";

// Push notifications of this browser (Web Push). The server keeps the devices (core/notifications),
// public/sw.js shows the messages.

const PATH = "/api/v1/notifications/push";

/** Why this browser cannot get push notifications; null when it can. */
export function pushUnsupported(): string | null {
  if ("PushManager" in window && "serviceWorker" in navigator && "Notification" in window) return null;
  if (!window.isSecureContext) return "Push notifications need HTTPS: open Pulseward at its https:// address.";
  if (/iPhone|iPad/.test(navigator.userAgent) || (/Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1))
    return "On iPhone and iPad (iOS 16.4 or later), install Pulseward first: Share, then Add to Home Screen. Open it from there and turn push on.";
  return "This browser does not support push notifications.";
}

const registration = () => navigator.serviceWorker.getRegistration();

/** Asks for permission (call it from a click), subscribes this browser and registers it with the server. */
export async function enablePush(publicKey: string) {
  const answer = await Notification.requestPermission();
  if (answer === "default") throw new Error("The browser's question was closed without an answer. Try again and choose Allow.");
  if (answer !== "granted")
    throw new Error("Notifications are blocked for this site. Allow them in the browser's site settings, then try again.");
  const reg = await registration();
  if (!reg) throw new Error("The service worker is not running. Reload the page and try again.");
  const options = { userVisibleOnly: true, applicationServerKey: publicKey };
  const sub = await reg.pushManager.subscribe(options).catch(async (err) => {
    // A subscription for another server key (PULSEWARD_SECRET_KEY changed) has to go first.
    const old = await reg.pushManager.getSubscription();
    if (!old) throw err;
    await old.unsubscribe();
    return reg.pushManager.subscribe(options);
  });
  await api(PATH, { method: "POST", body: sub.toJSON() });
}

/** Ends this browser's subscription; the caller removes the device on the server. */
export async function disablePush() {
  await (await (await registration())?.pushManager.getSubscription())?.unsubscribe();
}

/** Resolves true once this browser showed a push, false after ms. Start it before sending. */
export function pushShown(ms = 15_000): Promise<boolean> {
  return new Promise((resolve) => {
    const done = (shown: boolean) => {
      clearTimeout(timer);
      navigator.serviceWorker.removeEventListener("message", onMessage);
      resolve(shown);
    };
    const onMessage = (e: MessageEvent) => e.data === "push-shown" && done(true);
    const timer = setTimeout(() => done(false), ms);
    navigator.serviceWorker.addEventListener("message", onMessage);
  });
}

/** After sign-in: binds this browser's subscription, if the user turned one on here, to the new session. */
export async function renewPush() {
  try {
    if (pushUnsupported()) return;
    const sub = await (await registration())?.pushManager.getSubscription();
    if (sub) await api(`${PATH}/renew`, { method: "POST", body: sub.toJSON() });
  } catch {
    // The next page load tries again.
  }
}
