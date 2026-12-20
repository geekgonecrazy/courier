<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/stores';
  import { authStore } from '$lib/stores/auth';
  import Icon from '$lib/components/Icon.svelte';

  // OAuth consent: /connect?next=%2Foauth%2Fauthorize%3F<authorize params>.
  // Approve POSTs the authorize params to /oauth/consent, which issues the
  // code and returns the client callback URL to navigate to.

  type ClientInfo = { client_id: string; client_name: string };

  let client: ClientInfo | null = null;
  let scopes: string[] = [];
  let authorizeQuery = '';
  let busy = false;
  let error = '';

  const scopeDescriptions: Record<string, string> = {
    read: 'Search and read your mail, folders and calendar events',
    write: 'Mark mail as read, move messages, create folders and trigger syncs'
  };

  onMount(async () => {
    // The auth gate in +layout.svelte redirects unauthenticated visitors to
    // /login?next=… and returns them here afterwards.
    await authStore.refresh();

    const next = $page.url.searchParams.get('next');
    if (!next || !next.startsWith('/oauth/authorize?')) {
      error = 'Invalid connection request.';
      return;
    }
    authorizeQuery = next.slice('/oauth/authorize?'.length);
    const params = new URLSearchParams(authorizeQuery);
    scopes = (params.get('scope') ?? 'read write').split(' ').filter(Boolean);

    const clientId = params.get('client_id') ?? '';
    try {
      const res = await fetch(`/oauth/client-info?client_id=${encodeURIComponent(clientId)}`, {
        credentials: 'include'
      });
      if (!res.ok) throw new Error();
      client = await res.json();
    } catch {
      error = 'Unknown application.';
    }
  });

  async function decide(approve: boolean) {
    busy = true;
    error = '';
    try {
      const res = await fetch('/oauth/consent', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ authorize: authorizeQuery, approve })
      });
      if (!res.ok) throw new Error(`Server returned ${res.status}`);
      const { redirect } = await res.json();
      if (!redirect) throw new Error('Missing redirect');
      window.location.href = redirect;
    } catch (e) {
      error = String(e);
      busy = false;
    }
  }
</script>

<div class="app-shell no-tabs connect-shell">
  <div class="brand">
    <span class="icon-circle big"><Icon name="mail" size={36} /></span>
    <h1 class="title-large">Connect an app</h1>
  </div>

  <div class="card-elevated card stack">
    {#if error}
      <p class="error">{error}</p>
      <a href="/" class="ghost-link">Back to Mail</a>
    {:else if !client}
      <p class="muted">Loading…</p>
    {:else}
      <p class="lede">
        <strong>{client.client_name}</strong> wants to connect to your mail and calendars.
      </p>

      <ul class="scopes">
        {#each scopes as scope}
          <li>
            <Icon name={scope === 'write' ? 'pencil' : 'search'} size={18} />
            <div>
              <strong>{scope === 'write' ? 'Write access' : 'Read access'}</strong>
              <div class="muted" style="font-size: 0.85rem;">{scopeDescriptions[scope] ?? scope}</div>
            </div>
          </li>
        {/each}
      </ul>

      <p class="muted" style="font-size: 0.85rem;">
        The app never sees your IMAP or CalDAV passwords, and can be revoked at
        any time from Security → Connected apps.
      </p>

      <div class="row">
        <button class="primary" disabled={busy} on:click={() => decide(true)}>
          {busy ? '…' : 'Connect'}
        </button>
        <button class="ghost" disabled={busy} on:click={() => decide(false)}>Deny</button>
      </div>
    {/if}
  </div>
</div>

<style>
  .connect-shell {
    min-height: 100vh;
    min-height: 100dvh;
    display: flex;
    flex-direction: column;
    justify-content: center;
    max-width: 420px;
  }
  .brand { text-align: center; margin-bottom: 1.5rem; }
  .brand .icon-circle.big {
    width: 64px;
    height: 64px;
    border-radius: 20px;
    color: var(--accent);
    background: rgba(91, 156, 255, 0.08);
    border-color: rgba(91, 156, 255, 0.25);
    margin: 0 auto;
  }
  .lede { margin: 0 0 0.5rem; }
  .scopes {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }
  .scopes li {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    color: var(--accent);
  }
  .scopes li strong { color: var(--text); }
  .ghost-link { color: var(--muted); font-size: 0.9rem; }
</style>
