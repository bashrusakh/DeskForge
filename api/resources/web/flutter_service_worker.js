// Retired Flutter web-client service worker.
//
// The Dart page that registered this worker is gone; the Vue web client is
// served from /webclient/ui/. This file stays at the same URL so browsers
// that still have the old worker registered fetch it once, drop the old
// flutter-* caches and claim the open pages. It installs no fetch handler,
// so requests are never intercepted.
'use strict';

self.addEventListener('install', () => {
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(
        keys.filter((key) => key.indexOf('flutter-') === 0).map((key) => caches.delete(key))
      );
      await self.clients.claim();
    })()
  );
});
