<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/stores';
  import Icon from '$lib/components/Icon.svelte';
  import MailAccountForm from '$lib/components/MailAccountForm.svelte';
  import CalendarAccountForm from '$lib/components/CalendarAccountForm.svelte';
  import { api, ApiError } from '$lib/api/client';
  import { mailAccounts, calendarAccounts } from '$lib/api/endpoints';
  import { mailStore } from '$lib/stores/mail';
  import type { CalendarAccount, MailAccount } from '$lib/api/types';

  // Accounts: the IMAP and CalDAV accounts the server syncs from, with their
  // sync status, plus add / edit / resync / delete. Passwords are only ever
  // sent from the forms to the server; the API never returns them.

  // The Google callback lands back here with ?google=<reason> and reports
  // how the sign-in ended; the reasons are the fixed set the server sends.
  const googleNotes: Record<string, string> = {
    connected: 'Google account connected. Syncing has started.',
    declined: 'The sign-in was declined at Google; nothing was connected.',
    expired: 'The Google sign-in expired or was already used. Start it again.',
    wrong_user: 'A different user started this Google sign-in.',
    exchange_failed: 'Google could not complete the sign-in. Start it again.',
    no_offline_access: 'Google did not allow continued access to this account.',
    no_email: 'Google did not say which account signed in.',
    not_configured: 'Google sign-in is not configured on this server.',
    error: 'Google sign-in failed.'
  };
  $: googleResult = $page.url.searchParams.get('google');
  $: googleNote = googleResult ? (googleNotes[googleResult] ?? 'Google sign-in failed.') : '';

  let googleBusy = false;
  let googleError = '';

  // connectGoogle starts the browser flow: the server returns the Google
  // authorization URL and the browser goes there; Google sends it back to
  // this page when it is done.
  async function connectGoogle() {
    googleBusy = true;
    googleError = '';
    try {
      const { url } = await api<{ url: string }>('/v1/google/start', { method: 'POST' });
      window.location.href = url;
    } catch (e) {
      googleBusy = false;
      googleError =
        e instanceof ApiError && e.status === 409
          ? 'Google sign-in is not configured on this server.'
          : 'Could not start the Google sign-in.';
    }
  }

  let mailList: MailAccount[] = [];
  let calList: CalendarAccount[] = [];
  let loading = true;
  let error = '';
  let note = '';
  let showMailForm = false;
  let showCalForm = false;
  let editingMail: MailAccount | null = null;
  let editingCal: CalendarAccount | null = null;
  let confirming: { kind: 'mail' | 'calendar'; id: string; label: string } | null = null;
  let busyId = '';
  let testResults: Record<string, { ok: boolean; text: string }> = {};

  onMount(() => {
    void load();
    // A first sync can run for minutes, so keep the status and the counts
    // fresh while this page is open.
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible') void load(true);
    }, 2500);
    return () => clearInterval(timer);
  });

  async function load(quiet = false) {
    try {
      const [m, c] = await Promise.all([mailAccounts.list(), calendarAccounts.list()]);
      mailList = m.accounts ?? [];
      calList = c.accounts ?? [];
      error = '';
    } catch {
      // A background refresh keeps the last good list; only a failed first
      // load is reported.
      if (!quiet) error = 'Could not load accounts.';
    }
    if (!quiet) loading = false;
  }

  async function sync(kind: 'mail' | 'calendar', id: string) {
    busyId = id;
    note = '';
    try {
      if (kind === 'mail') {
        const { account } = await mailAccounts.sync(id);
        note = account.lastError ? `Sync failed: ${account.lastError}` : 'Mail account synced.';
        await mailStore.reloadAccount(id);
      } else {
        const { account } = await calendarAccounts.sync(id);
        note = account.lastError ? `Sync failed: ${account.lastError}` : 'Calendar account synced.';
      }
      await load();
    } catch (e) {
      note = e instanceof Error ? e.message : 'Sync failed.';
    } finally {
      busyId = '';
    }
  }

  async function test(id: string) {
    busyId = id;
    try {
      const r = await mailAccounts.test(id);
      testResults[id] = r.ok
        ? { ok: true, text: `Connected — ${r.folderCount} folders.` }
        : { ok: false, text: r.error || 'Connection failed.' };
    } catch (e) {
      testResults[id] = { ok: false, text: e instanceof Error ? e.message : 'Connection failed.' };
    } finally {
      busyId = '';
    }
  }

  async function remove() {
    if (!confirming) return;
    busyId = confirming.id;
    try {
      if (confirming.kind === 'mail') {
        await mailAccounts.remove(confirming.id);
        await mailStore.refresh();
      } else {
        await calendarAccounts.remove(confirming.id);
      }
      note = `Removed ${confirming.label}.`;
      await load();
    } catch (e) {
      note = e instanceof Error ? e.message : 'Could not remove the account.';
    } finally {
      confirming = null;
      busyId = '';
    }
  }

  type SyncKind = 'syncing' | 'ok' | 'idle' | 'error';
  function relativeTime(iso: string): string {
    const minutes = Math.round((Date.now() - new Date(iso).getTime()) / 60000);
    if (minutes < 1) return 'just now';
    if (minutes < 60) return `${minutes} minute${minutes === 1 ? '' : 's'} ago`;
    const hours = Math.round(minutes / 60);
    if (hours < 24) return `${hours} hour${hours === 1 ? '' : 's'} ago`;
    return new Date(iso).toLocaleDateString();
  }

  // The one line of sync status under an account. A sync sets `syncing` while
  // it runs; `lastSyncAt` is only set when a whole pass has finished, so a
  // first sync shows as in progress rather than "not synced yet".
  function syncState(a: { syncing: boolean; lastSyncAt: string | null; lastError: string }): {
    kind: SyncKind;
    label: string;
  } {
    if (a.lastError) return { kind: 'error', label: `Sync failed: ${a.lastError}` };
    if (a.syncing) {
      return a.lastSyncAt
        ? { kind: 'syncing', label: 'Syncing now' }
        : { kind: 'syncing', label: 'First sync in progress' };
    }
    if (!a.lastSyncAt) return { kind: 'idle', label: 'Not synced yet' };
    return { kind: 'ok', label: `Up to date · synced ${relativeTime(a.lastSyncAt)}` };
  }

  // int64 fields arrive as strings from the API.
  const count = (value: string | number | undefined) => Number(value ?? 0).toLocaleString();
</script>

<div class="app-shell">
  <h1 class="title-large">Accounts</h1>
  <p class="subtitle">
    Mail and calendar accounts this server syncs from. Passwords are encrypted on
    the server and never shown again.
  </p>

  {#if error}<p class="error">{error}</p>{/if}
  {#if note}<p class="notice">{note}</p>{/if}
  {#if googleError}<p class="error">{googleError}</p>{/if}
  {#if googleNote}
    <p class={googleResult === 'connected' ? 'notice' : 'error'}>{googleNote}</p>
  {/if}

  <h2>Mail</h2>
  {#if loading}
    <p class="muted">Loading…</p>
  {:else if mailList.length === 0}
    <div class="empty-state card">
      <span class="icon-circle"><Icon name="mail" size={26} /></span>
      <h2 style="margin-top: 0;">No mail accounts</h2>
      <p>Add an iCloud, Gmail or other IMAP account to start syncing.</p>
    </div>
  {:else}
    <div class="stack">
      {#each mailList as acct (acct.id)}
        {@const state = syncState(acct)}
        <div class="card">
          <div class="row" style="align-items: flex-start;">
            <span class="icon-circle"><Icon name="mail" size={20} /></span>
            <div class="grow">
              <strong>{acct.label}</strong>
              {#if !acct.enabled}<span class="badge">paused</span>{/if}
              {#if state.kind === 'syncing'}<span class="badge accent">syncing</span>
              {:else if state.kind === 'error'}<span class="badge bad">error</span>
              {:else if state.kind === 'ok'}<span class="badge good">up to date</span>{/if}
              <div class="muted" style="font-size: 0.85rem;">
                {acct.username} · {acct.imapHost}:{acct.imapPort}
              </div>
              <div class="sync-line" class:err={state.kind === 'error'} class:on={state.kind === 'syncing'} style="font-size: 0.85rem;">
                {#if state.kind === 'syncing'}<Icon name="refresh" size={13} cls="spin" />{/if}
                <span>{state.label}</span>
              </div>
              {#if state.kind === 'syncing'}
                <div class="sync-progress" role="progressbar" aria-label={`Syncing ${acct.label}`}></div>
              {/if}
              {#if acct.lastSyncAt || acct.syncing}
                <div class="muted" style="font-size: 0.85rem;">
                  {count(acct.messageCount)} messages in {count(acct.folderCount)} folders
                  {#if !acct.initialSyncDone && acct.syncing}so far{/if}
                </div>
              {/if}
              {#if !acct.initialSyncDone && acct.lastSyncAt && !acct.lastError && !acct.syncing}
                <div class="help">Older messages are still downloading in the background.</div>
              {/if}
              {#if testResults[acct.id]}
                <div class="help" style={testResults[acct.id].ok ? '' : 'color: var(--bad);'}>
                  {testResults[acct.id].text}
                </div>
              {/if}
            </div>
          </div>
          {#if confirming && confirming.kind === 'mail' && confirming.id === acct.id}
            <div class="row" style="margin-top: 0.75rem;">
              <span class="grow">Remove <strong>{acct.label}</strong>? Its synced messages are deleted from this server (not from your mailbox).</span>
              <button class="danger compact" on:click={remove} disabled={busyId === acct.id}>Remove</button>
              <button class="ghost compact" on:click={() => (confirming = null)}>Cancel</button>
            </div>
          {:else}
            <div class="row" style="margin-top: 0.75rem; flex-wrap: wrap;">
              <button class="compact" on:click={() => sync('mail', acct.id)} disabled={busyId === acct.id}>
                <Icon name="refresh" size={15} cls={busyId === acct.id ? 'spin' : ''} /> Sync now
              </button>
              <button class="ghost compact" on:click={() => test(acct.id)} disabled={busyId === acct.id}>Test connection</button>
              <span class="grow"></span>
              <button class="ghost compact" on:click={() => { editingMail = acct; showMailForm = true; }}>
                <Icon name="pencil" size={15} /> Edit
              </button>
              <button class="danger compact" on:click={() => (confirming = { kind: 'mail', id: acct.id, label: acct.label })}>
                <Icon name="trash" size={15} /> Remove
              </button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
  <div style="margin-top: 0.75rem;" class="row">
    <button on:click={() => { editingMail = null; showMailForm = true; }}>
      <Icon name="plus" size={18} /> Add mail account
    </button>
    <button class="ghost" on:click={connectGoogle} disabled={googleBusy}>
      Sign in with Google
    </button>
  </div>
  <p class="help">
    Google connects your Gmail and Google Calendar in one step, over IMAP and
    CalDAV, using tokens instead of an app password.
  </p>

  <h2>Calendars</h2>
  {#if loading}
    <p class="muted">Loading…</p>
  {:else if calList.length === 0}
    <div class="empty-state card">
      <span class="icon-circle"><Icon name="calendar" size={26} /></span>
      <h2 style="margin-top: 0;">No calendar accounts</h2>
      <p>Add a CalDAV account (iCloud, Nextcloud, Fastmail…) to see its events.</p>
    </div>
  {:else}
    <div class="stack">
      {#each calList as acct (acct.id)}
        {@const state = syncState(acct)}
        <div class="card">
          <div class="row" style="align-items: flex-start;">
            <span class="icon-circle"><Icon name="calendar" size={20} /></span>
            <div class="grow">
              <strong>{acct.label}</strong>
              {#if !acct.enabled}<span class="badge">paused</span>{/if}
              {#if state.kind === 'syncing'}<span class="badge accent">syncing</span>
              {:else if state.kind === 'error'}<span class="badge bad">error</span>
              {:else if state.kind === 'ok'}<span class="badge good">up to date</span>{/if}
              <div class="muted" style="font-size: 0.85rem;">{acct.username} · {acct.url}</div>
              <div class="sync-line" class:err={state.kind === 'error'} class:on={state.kind === 'syncing'} style="font-size: 0.85rem;">
                {#if state.kind === 'syncing'}<Icon name="refresh" size={13} cls="spin" />{/if}
                <span>{state.label}</span>
              </div>
              {#if state.kind === 'syncing'}
                <div class="sync-progress" role="progressbar" aria-label={`Syncing ${acct.label}`}></div>
              {/if}
              {#if acct.lastSyncAt || acct.syncing}
                <div class="muted" style="font-size: 0.85rem;">
                  {count(acct.eventCount)} events in {count(acct.calendarCount)} calendars
                </div>
              {/if}
            </div>
          </div>
          {#if confirming && confirming.kind === 'calendar' && confirming.id === acct.id}
            <div class="row" style="margin-top: 0.75rem;">
              <span class="grow">Remove <strong>{acct.label}</strong>?</span>
              <button class="danger compact" on:click={remove} disabled={busyId === acct.id}>Remove</button>
              <button class="ghost compact" on:click={() => (confirming = null)}>Cancel</button>
            </div>
          {:else}
            <div class="row" style="margin-top: 0.75rem; flex-wrap: wrap;">
              <button class="compact" on:click={() => sync('calendar', acct.id)} disabled={busyId === acct.id}>
                <Icon name="refresh" size={15} cls={busyId === acct.id ? 'spin' : ''} /> Sync now
              </button>
              <span class="grow"></span>
              <button class="ghost compact" on:click={() => { editingCal = acct; showCalForm = true; }}>
                <Icon name="pencil" size={15} /> Edit
              </button>
              <button class="danger compact" on:click={() => (confirming = { kind: 'calendar', id: acct.id, label: acct.label })}>
                <Icon name="trash" size={15} /> Remove
              </button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
  <div style="margin-top: 0.75rem;">
    <button on:click={() => { editingCal = null; showCalForm = true; }}>
      <Icon name="plus" size={18} /> Add calendar account
    </button>
  </div>

  <p class="muted" style="margin-top: 2rem; font-size: 0.9rem;">
    AI agents and other apps that connect through MCP are managed in
    <a href="/account/security">Security → Connected apps</a>.
  </p>
</div>

{#if showMailForm}
  <MailAccountForm
    account={editingMail}
    on:saved={() => { showMailForm = false; void load(); void mailStore.refresh(); }}
    on:cancel={() => (showMailForm = false)}
  />
{/if}
{#if showCalForm}
  <CalendarAccountForm
    account={editingCal}
    on:saved={() => { showCalForm = false; void load(); }}
    on:cancel={() => (showCalForm = false)}
  />
{/if}

<style>
  .sync-line {
    display: flex;
    align-items: center;
    gap: 0.35rem;
    color: var(--muted);
  }
  .sync-line.on { color: var(--accent-2); }
  .sync-line.err { color: var(--bad); }
</style>
