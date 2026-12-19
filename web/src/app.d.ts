// See https://kit.svelte.dev/docs/types#app
declare global {
  namespace App {}

  // Injected by vite `define` at build time (git short hash). Cache-busts the
  // service-worker script URL so iOS can't serve a stale worker.
  const __BUILD_ID__: string;
}

export {};
