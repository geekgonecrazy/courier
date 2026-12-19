<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { auth as authApi } from '$lib/api/endpoints';
  import type { ConnectedApp } from '$lib/api/types';

  // Security: connected apps (OAuth clients using the MCP endpoint), the
  // account password, and signing out everywhere.

  let apps: ConnectedApp[] = [];
  let confirming: ConnectedApp | null = null;
  let loading = true;
  let error = '';

  // Change password form.
  let currentPw = '';
  let newPw = '';
  let pwBusy = false;
  let pwError = '';
  let pwSaved = false;

  // Sign out everywhere.
  let confirmingRevokeAll = false;

  onMount(refresh);

  async function refresh() {
    try {
      const r = await authApi.connectedApps();
      apps = r.apps ?? [];
      error = '';
    } catch {
      error = 'Failed to load connected apps.';
    }
    loading = false;
  }

  async function revoke(app: ConnectedApp) {
    try {
      await authApi.revokeApp(app.clientId);
      confirming = null;
      await refresh();
    } catch {
      error = 'Revocation failed.';
    }
  }

  async function changePassword() {
    pwBusy = true;
    pwError = '';
    pwSaved = false;
    try {
      await authApi.changePassword(currentPw, newPw);
      pwSaved = true;
      currentPw = '';
      newPw = '';
      await refresh(); // every other session + app was just revoked
    } catch (e: any) {
      pwError =
        e?.status === 401
          ? 'Current password is incorrect.'
          : e?.status === 400
            ? 'New password must be at least 8 characters.'
            : e?.message ?? String(e);
    } finally {
      pwBusy = false;
    }
  }

  async function revokeAll() {
    try {
      await authApi.revokeAllSessions();
      // This device just signed itself out too.
      window.location.href = '/login';
    } catch {
      error = 'Failed to revoke sessions.';
    }
    confirmingRevokeAll = false;
  }

  function fmtDate(iso: string) {
    return new Date(iso).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
  }
  function fmtAgo(iso: string) {
    const s = (Date.now() - new Date(iso).getTime()) / 1000;
    if (s < 90) return 'just now';
    if (s < 3600) return `${Math.round(s / 60)} min ago`;
    if (s < 86400) return `${Math.round(s / 3600)} h ago`;
    return fmtDate(iso);
  }
</script>

<div class="app-shell">
  <h1 class="title-large">Security</h1>
  <p class="subtitle">Connected apps, your password, and active sessions.</p>

  {#if error}
    <p class="error">{error}</p>
  {/if}

  <h2>Connected apps</h2>
  <p class="muted" style="font-size: 0.9rem; margin-top: -0.5rem;">
    AI agents and other MCP clients with access to your mail and calendars.
    Revoking signs the app out within a few minutes.
  </p>

  {#if loading}
    <p class="muted">Loading…</p>
  {:else if apps.length === 0}
    <p class="muted">No connected apps.</p>
  {:else}
    <div class="stack">
      {#each apps as app (app.clientId)}
        <div class="card">
          {#if confirming === app}
            <strong>Disconnect “{app.name}”?</strong>
            <p class="muted" style="font-size: 0.85rem;">
              All its tokens are revoked and the app must reconnect through
              sign-in to regain access.
            </p>
            <div class="row">
              <button class="danger" on:click={() => revoke(app)}>Disconnect</button>
              <button class="ghost" on:click={() => (confirming = null)}>Cancel</button>
            </div>
          {:else}
            <div class="row">
              <div class="grow">
                <strong>{app.name}</strong>
                {#if !app.active}
                  <span class="badge">disconnected</span>
                {/if}
                <div class="muted" style="font-size: 0.85rem;">
                  connected {fmtDate(app.connectedAt)} · last active {fmtAgo(app.lastActiveAt)}
                </div>
              </div>
              {#if app.active}
                <button class="danger" on:click={() => (confirming = app)}>Revoke</button>
              {/if}
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}

  <h2>Password</h2>
  {#if pwSaved}
    <div class="card row">
      <span class="icon-circle" style="color: var(--accent);"><Icon name="check" size={20} /></span>
      <div class="grow">Password changed. All other sessions and connected apps were signed out.</div>
    </div>
  {:else}
    <div class="card stack">
      <div class="field">
        <label for="cur-pw">Current password</label>
        <input id="cur-pw" type="password" bind:value={currentPw} autocomplete="current-password" />
      </div>
      <div class="field">
        <label for="new-pw">New password</label>
        <input id="new-pw" type="password" bind:value={newPw} autocomplete="new-password" minlength={8} />
      </div>
      {#if pwError}<p class="error">{pwError}</p>{/if}
      <button class="primary" disabled={pwBusy || !currentPw || !newPw} on:click={changePassword}>
        {pwBusy ? '…' : 'Change password'}
      </button>
    </div>
  {/if}

  <h2>Sessions</h2>
  {#if confirmingRevokeAll}
    <div class="card stack">
      <strong>Sign out everywhere?</strong>
      <p class="muted" style="font-size: 0.85rem;">
        Every browser session and connected app is signed out, including this
        one. Connected apps must re-authorize.
      </p>
      <div class="row">
        <button class="danger" on:click={revokeAll}>Sign out everywhere</button>
        <button class="ghost" on:click={() => (confirmingRevokeAll = false)}>Cancel</button>
      </div>
    </div>
  {:else}
    <button class="ghost" on:click={() => (confirmingRevokeAll = true)}>
      Sign out everywhere
    </button>
  {/if}
</div>
