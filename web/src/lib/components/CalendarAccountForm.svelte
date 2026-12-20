<script lang="ts">
  import { createEventDispatcher } from 'svelte';
  import Modal from './Modal.svelte';
  import { calendarAccounts } from '$lib/api/endpoints';
  import { ApiError } from '$lib/api/client';
  import type { CalendarAccount } from '$lib/api/types';

  // Add / edit a CalDAV account. The password is sent to the server over
  // the configured connection and encrypted there.

  export let account: CalendarAccount | null = null; // null = create

  const dispatch = createEventDispatcher<{ saved: CalendarAccount; cancel: void }>();

  type Preset = 'icloud' | 'other';
  let preset: Preset = 'other';
  let label = '';
  let username = '';
  let password = '';
  let url = '';
  let disabled = false;
  let busy = false;
  let error = '';
  let initialized = false;

  const presets: Record<Preset, { url: string; hint: string }> = {
    icloud: {
      url: 'https://caldav.icloud.com/',
      hint:
        'iCloud: sign in with your primary iCloud email address and an app-specific password ' +
        '(appleid.apple.com → Sign-In and Security → App-Specific Passwords).'
    },
    other: {
      url: '',
      hint: 'The CalDAV endpoint of your server, e.g. https://cloud.example.com/remote.php/dav/'
    }
  };

  $: if (account && !initialized) {
    initialized = true;
    label = account.label;
    username = account.username;
    url = account.url;
    disabled = !account.enabled;
    preset = account.url.includes('caldav.icloud.com') ? 'icloud' : 'other';
  }

  const presetChoices: [Preset, string][] = [
    ['icloud', 'iCloud'],
    ['other', 'Other CalDAV']
  ];

  function choose(p: Preset) {
    preset = p;
    url = presets[p].url;
  }

  async function submit() {
    busy = true;
    error = '';
    try {
      // Trimmed: a paste that carries surrounding whitespace would be
      // saved as part of the password and fail at the server invisibly.
      const input = { label: label.trim(), url: url.trim(), username: username.trim(), password: password.trim(), disabled };
      if (!input.url) throw new Error('CalDAV URL is required.');
      if (!input.username) throw new Error('Email address / username is required.');
      if (!account && !password) throw new Error('Password is required.');
      const result = account ? await calendarAccounts.update(account.id, input) : await calendarAccounts.create(input);
      password = '';
      dispatch('saved', result.account);
    } catch (e) {
      error = e instanceof ApiError || e instanceof Error ? e.message : String(e);
    } finally {
      busy = false;
    }
  }
</script>

<Modal title={account ? 'Edit calendar account' : 'Add a calendar account'} on:close={() => dispatch('cancel')}>
  <form on:submit|preventDefault={submit} class="stack">
    <div class="field">
      <span class="field-label">Provider</span>
      <div class="row tight">
        {#each presetChoices as [p, name]}
          <button
            type="button"
            class="btn compact"
            class:primary={preset === p}
            on:click={() => choose(p)}
            aria-pressed={preset === p}
          >
            {name}
          </button>
        {/each}
      </div>
      <div class="help">{presets[preset].hint}</div>
    </div>

    <div class="field">
      <label for="cal-label">Label</label>
      <input id="cal-label" type="text" bind:value={label} placeholder="Personal" autocomplete="off" />
    </div>

    <div class="field">
      <label for="cal-username">Email address / username</label>
      <!-- Not type=email: CalDAV logins are not always an email address. -->
      <input id="cal-username" type="text" inputmode="email" bind:value={username} autocomplete="username" />
    </div>

    <div class="field">
      <label for="cal-password">{account ? 'Password (leave blank to keep the current one)' : 'Password'}</label>
      <input id="cal-password" type="password" bind:value={password} autocomplete="new-password" required={!account} />
      {#if preset === 'icloud'}
        <div class="help">Use an app-specific password from Apple, not your Apple ID password.</div>
      {/if}
    </div>

    <div class="field">
      <label for="cal-url">CalDAV URL</label>
      <input id="cal-url" type="url" bind:value={url} placeholder="https://caldav.example.com/" autocomplete="off" />
    </div>

    <label class="row" style="text-transform: none; letter-spacing: 0; color: var(--text-2); font-size: 0.95rem; font-weight: 500;">
      <input type="checkbox" bind:checked={disabled} style="width: auto; margin: 0;" />
      <span>Paused — don't sync this account</span>
    </label>

    {#if error}<p class="error">{error}</p>{/if}

    <div class="row">
      <button class="primary" type="submit" disabled={busy}>
        {busy ? '…' : account ? 'Save' : 'Add account'}
      </button>
      <button class="ghost" type="button" on:click={() => dispatch('cancel')}>Cancel</button>
    </div>
  </form>
</Modal>
