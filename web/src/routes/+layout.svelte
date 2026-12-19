<script lang="ts">
  import '../app.css';
  import { onMount } from 'svelte';
  import { authStore } from '$lib/stores/auth';
  import { goto } from '$app/navigation';
  import { page } from '$app/stores';

  // Root layout: only handles auth gating + global CSS. The (app) group
  // layout renders the header. The route file system maps:
  //   /login, /connect        → src/routes/login, src/routes/connect
  //   /mail, /calendar, ...   → src/routes/(app)/...

  let initialized = false;

  onMount(async () => {
    await authStore.refresh();
    initialized = true;

    if ('serviceWorker' in navigator) {
      try {
        // autoUpdate: new workers activate immediately (skipWaiting +
        // clientsClaim in the SW). When a fresh worker claims this
        // already-loaded page, reload once so the user is never left
        // staring at a stale shell after a deploy. The sessionStorage
        // guard prevents a reload loop; it resets per session, so each
        // session takes one reload at most.
        let reloaded = sessionStorage.getItem('sw-reloaded') === '1';
        navigator.serviceWorker.addEventListener('controllerchange', () => {
          if (reloaded || !navigator.serviceWorker.controller) return;
          reloaded = true;
          sessionStorage.setItem('sw-reloaded', '1');
          window.location.reload();
        });

        // Cache-bust: iOS caches the SW script itself, so update checks
        // keep receiving the stale worker and the app stays on its old
        // precached shell forever. Keying the script URL on the build ID
        // makes every deploy a brand-new script the browser must fetch.
        const reg = await navigator.serviceWorker.register(`/service-worker.js?v=${__BUILD_ID__}`);

        // Also check for updates when the app wakes up, not just on launch.
        document.addEventListener('visibilitychange', () => {
          if (document.visibilityState === 'visible') void reg.update().catch(() => {});
        });
      } catch {
        // PWA module not available (dev or unsupported env) — ignore.
      }
    }
  });

  $: isLogin = $page.url.pathname === '/login';

  $: if (initialized && !$authStore.user && !isLogin) {
    // Preserve the destination (e.g. /connect?next=… OAuth continuation) so
    // sign-in can return the user to where the flow needs them.
    const target = $page.url.pathname + $page.url.search;
    goto('/login?next=' + encodeURIComponent(target));
  }
  $: if (initialized && $authStore.user && isLogin) {
    // OAuth continuation: ?next= sends the browser back into the authorize
    // flow (a server endpoint, so a full navigation — not goto()).
    const next = $page.url.searchParams.get('next');
    if (next && next.startsWith('/') && !next.startsWith('//')) {
      window.location.href = next;
    } else {
      goto('/mail');
    }
  }
</script>

{#if !initialized}
  <div class="app-shell">
    <p class="muted">Loading…</p>
  </div>
{:else if $authStore.user || isLogin}
  <slot />
{/if}
