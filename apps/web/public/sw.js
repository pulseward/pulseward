// SPDX-License-Identifier: AGPL-3.0-only

// The dashboard's service worker. It stores the offline page and nothing else: no tenant data on the
// device, and no old build served after an update. It also shows push notifications.
const CACHE = "pulseward-offline-v1"; // raise it when offline.html changes
const PAGE = "/offline.html";

self.addEventListener("install", (e) => {
  self.skipWaiting();
  e.waitUntil(caches.open(CACHE).then((c) => c.add(new Request(PAGE, { cache: "reload" }))));
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k)))));
});

self.addEventListener("fetch", (e) => {
  if (e.request.mode !== "navigate" || e.request.method !== "GET") return;
  e.respondWith(fetch(e.request).catch(async () => (await caches.match(PAGE)) ?? Response.error()));
});

// The payload is pushMessage in apps/server/core/notifications/push.go.
self.addEventListener("push", (e) => {
  let n = {};
  try {
    n = e.data.json();
  } catch {
    // Browsers require a visible notification for every push, readable or not.
  }
  e.waitUntil(
    (async () => {
      await self.registration.showNotification(n.title || "New notification in Pulseward", {
        body: n.body,
        icon: "/icon-192.png",
        badge: "/badge-96.png", // Android's status bar uses only its shape; without it the browser's logo
        data: { path: n.path },
        ...(n.tag && { tag: n.tag, renotify: true }), // a repeat replaces its predecessor and rings again
      });
      // Tells an open page that the push arrived ("Send test" in src/kernel/push.ts waits for it).
      for (const c of await self.clients.matchAll({ type: "window", includeUncontrolled: true })) c.postMessage("push-shown");
    })(),
  );
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const url = new URL(e.notification.data?.path || "/", self.location.origin);
  e.waitUntil(self.clients.openWindow(url.origin === self.location.origin ? url.href : "/"));
});
