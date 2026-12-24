// SPDX-License-Identifier: AGPL-3.0-only

// The dashboard's service worker. It stores the offline page and nothing else: no tenant data on the
// device, and no old build served after an update.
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
