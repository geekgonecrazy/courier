// Custom service worker (injectManifest). Mail is private, live data: API
// calls always go to the network and responses are never cached, and writes
// are never queued. The worker only precaches the app shell so the UI itself
// starts fast and updates cleanly.

/// <reference lib="webworker" />
import { clientsClaim } from 'workbox-core';
import { cleanupOutdatedCaches, createHandlerBoundToURL, precacheAndRoute } from 'workbox-precaching';
import { NavigationRoute, registerRoute } from 'workbox-routing';
import { NetworkOnly } from 'workbox-strategies';

declare const self: ServiceWorkerGlobalScope & {
  __WB_MANIFEST: Array<{ url: string; revision?: string }>;
};

// --- App shell ---

// The build pipeline can emit the same URL twice (e.g. manifest.webmanifest
// from the adapter *and* the plugin) with differing auto-revisions, which
// makes workbox throw add-to-cache-list-conflicting-entries at runtime and
// kills the whole precache. Dedupe by URL — last entry wins.
const manifest = new Map<string, { url: string; revision?: string }>();
for (const entry of self.__WB_MANIFEST) manifest.set(entry.url, entry);
precacheAndRoute([...manifest.values()]);
cleanupOutdatedCaches();

// autoUpdate: take over as soon as a new worker is available.
self.addEventListener('install', () => void self.skipWaiting());
clientsClaim();

// SPA navigation fallback: every navigation gets the cached shell — EXCEPT
// server-owned endpoints, which must always reach the network:
//   /v1/*          API routes are never hijacked into returning HTML
//   /oauth/*       OAuth authorization/consent navigations (AI agent flows)
//   /.well-known/* discovery documents
registerRoute(
  new NavigationRoute(createHandlerBoundToURL('/'), {
    denylist: [/^\/v1\//, /^\/oauth\//, /^\/\.well-known\//]
  })
);

// Every API request goes to the network and its response is not stored:
// mail bodies, credentials and sync results never land in a cache.
registerRoute(({ url }) => url.pathname.startsWith('/v1/'), new NetworkOnly());
