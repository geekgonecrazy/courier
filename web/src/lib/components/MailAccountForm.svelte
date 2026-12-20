<script lang="ts">
  import { createEventDispatcher } from 'svelte';
  import Modal from './Modal.svelte';
  import { mailAccounts } from '$lib/api/endpoints';
  import { ApiError } from '$lib/api/client';
  import type { MailAccount, TlsMode } from '$lib/api/types';

  // Add / edit an IMAP account. Provider presets fill in host and port; the
  // generic option shows every field. The password is sent to the server
  // over the configured connection and encrypted there — it is never stored
  // or echoed by the browser.

  export let account: MailAccount | null = null; // null = create

  const dispatch = createEventDispatcher<{ saved: MailAccount; cancel: void }>();

  type Preset = 'icloud' | 'gmail' | 'other';
  let preset: Preset = 'other';
  let label = '';
  let username = '';
  let password = '';
  let host = '';
  let port = 993;
  let tlsMode: TlsMode = 'TLS_MODE_TLS';
  let smtpHost = '';
  let smtpPort = 587;
  let smtpTlsMode: TlsMode = 'TLS_MODE_STARTTLS';
  let displayName = '';
  let sendAsInput = '';
  let disabled = false;
  let busy = false;
  let error = '';

  const presets: Record<
    Preset,
    { host: string; port: number; smtpHost: string; smtpPort: number; smtpTlsMode: TlsMode; hint: string }
  > = {
    icloud: {
      host: 'imap.mail.me.com',
      port: 993,
      smtpHost: 'smtp.mail.me.com',
      smtpPort: 587,
      smtpTlsMode: 'TLS_MODE_STARTTLS',
      hint:
        'iCloud: sign in with your primary iCloud email address and an app-specific password. ' +
        'Create one at appleid.apple.com under Sign-In and Security → App-Specific Passwords; ' +
        'your normal Apple ID password will not work.'
    },
    gmail: {
      host: 'imap.gmail.com',
      port: 993,
      smtpHost: 'smtp.gmail.com',
      smtpPort: 465,
      smtpTlsMode: 'TLS_MODE_TLS',
      hint:
        'Gmail: use your full Gmail address and an app password (requires 2-Step Verification; ' +
        'create it at myaccount.google.com → Security → App passwords).'
    },
    other: {
      host: '',
      port: 993,
      smtpHost: '',
      smtpPort: 587,
      smtpTlsMode: 'TLS_MODE_STARTTLS',
      hint: 'Any other IMAP account. Port 993 with TLS is the usual setting; port 143 usually needs STARTTLS.'
    }
  };

  // Editing starts from the stored settings; the password starts blank.
  $: if (account && !initialized) {
    initialized = true;
    label = account.label;
    username = account.username;
    host = account.imapHost;
    port = account.imapPort;
    tlsMode = account.tlsMode === 'TLS_MODE_UNSPECIFIED' ? 'TLS_MODE_TLS' : account.tlsMode;
    smtpHost = account.smtpHost ?? '';
    smtpPort = account.smtpPort || 587;
    smtpTlsMode =
      !account.smtpTlsMode || account.smtpTlsMode === 'TLS_MODE_UNSPECIFIED'
        ? 'TLS_MODE_STARTTLS'
        : account.smtpTlsMode;
    displayName = account.displayName ?? '';
    sendAsInput = (account.sendAsAddresses ?? []).join('\n');
    disabled = !account.enabled;
    preset = account.imapHost === 'imap.mail.me.com' ? 'icloud' : account.imapHost === 'imap.gmail.com' ? 'gmail' : 'other';
  }
  let initialized = false;

  const presetChoices: [Preset, string][] = [
    ['icloud', 'iCloud'],
    ['gmail', 'Gmail'],
    ['other', 'Other IMAP']
  ];

  function choose(p: Preset) {
    preset = p;
    host = presets[p].host;
    port = presets[p].port;
    if (p === 'other') host = '';
    tlsMode = 'TLS_MODE_TLS';
    smtpHost = presets[p].smtpHost;
    smtpPort = presets[p].smtpPort;
    smtpTlsMode = presets[p].smtpTlsMode;
  }

  async function submit() {
    busy = true;
    error = '';
    try {
      // Trimmed: a paste that carries surrounding whitespace would be
      // saved as part of the password and fail at the server invisibly.
      const input = {
        label: label.trim(),
        imapHost: host.trim(),
        imapPort: port,
        tlsMode,
        username: username.trim(),
        password: password.trim(),
        smtpHost: smtpHost.trim(),
        smtpPort,
        smtpTlsMode,
        displayName: displayName.trim(),
        sendAsAddresses: sendAsInput
          .split(/[\n,;]+/)
          .map((s) => s.trim())
          .filter((s) => s !== ''),
        disabled
      };
      if (!input.imapHost) throw new Error('IMAP server is required.');
      if (!input.username) throw new Error('Email address / username is required.');
      if (!account && !password) throw new Error('Password is required.');
      const result = account
        ? await mailAccounts.update(account.id, input)
        : await mailAccounts.create(input);
      password = '';
      dispatch('saved', result.account);
    } catch (e) {
      if (e instanceof ApiError) error = e.message;
      else error = e instanceof Error ? e.message : String(e);
    } finally {
      busy = false;
    }
  }
</script>

<Modal title={account ? 'Edit mail account' : 'Add a mail account'} on:close={() => dispatch('cancel')}>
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
      <label for="mail-label">Label</label>
      <input id="mail-label" type="text" bind:value={label} placeholder="Personal" autocomplete="off" />
    </div>

    <div class="field">
      <label for="mail-username">Email address / username</label>
      <!-- Not type=email: generic IMAP accounts often have a plain login name. -->
      <input id="mail-username" type="text" inputmode="email" bind:value={username} autocomplete="username" />
    </div>

    <div class="field">
      <label for="mail-password">{account ? 'Password (leave blank to keep the current one)' : 'Password'}</label>
      <input
        id="mail-password"
        type="password"
        bind:value={password}
        autocomplete="new-password"
        required={!account}
      />
      {#if preset === 'icloud'}
        <div class="help">Use an app-specific password from Apple, not your Apple ID password.</div>
      {/if}
    </div>

    <div class="field">
      <span class="field-label">Server</span>
      <div class="field-row">
        <div>
          <label for="mail-host">IMAP server</label>
          <input id="mail-host" type="text" bind:value={host} placeholder="imap.example.com" autocomplete="off" />
        </div>
        <div>
          <label for="mail-port">Port</label>
          <input id="mail-port" type="number" bind:value={port} min="1" max="65535" />
        </div>
      </div>
      <div style="margin-top: 0.6rem;">
        <label for="mail-tls">Encryption</label>
        <select id="mail-tls" bind:value={tlsMode}>
          <option value="TLS_MODE_TLS">TLS (implicit, usually port 993)</option>
          <option value="TLS_MODE_STARTTLS">STARTTLS (usually port 143)</option>
          <option value="TLS_MODE_NONE">None (local test servers only)</option>
        </select>
      </div>
    </div>

    <div class="field">
      <span class="field-label">Outgoing mail (SMTP)</span>
      <div class="field-row">
        <div>
          <label for="mail-smtp-host">SMTP server</label>
          <input id="mail-smtp-host" type="text" bind:value={smtpHost} placeholder="smtp.example.com" autocomplete="off" />
        </div>
        <div>
          <label for="mail-smtp-port">Port</label>
          <input id="mail-smtp-port" type="number" bind:value={smtpPort} min="0" max="65535" />
        </div>
      </div>
      <div style="margin-top: 0.6rem;">
        <label for="mail-smtp-tls">Encryption</label>
        <select id="mail-smtp-tls" bind:value={smtpTlsMode}>
          <option value="TLS_MODE_TLS">TLS (implicit, usually port 465)</option>
          <option value="TLS_MODE_STARTTLS">STARTTLS (usually port 587)</option>
          <option value="TLS_MODE_NONE">None (local test servers only)</option>
        </select>
      </div>
      <div class="help">
        Used when sending from the web UI. Leave the server blank to derive it from the IMAP host.
      </div>
    </div>

    <div class="field">
      <span class="field-label">Sending identity</span>
      <label for="mail-display-name">Display name</label>
      <input id="mail-display-name" type="text" bind:value={displayName} placeholder="Your name" autocomplete="name" />
      <div class="help">Shown as the sender's name on mail sent from this account (optional).</div>
      <label for="mail-send-as" style="margin-top: 0.6rem;">Other addresses you can send as</label>
      <textarea id="mail-send-as" rows="2" bind:value={sendAsInput} placeholder="alias@example.com"></textarea>
      <div class="help">
        One address per line (or comma-separated). The username above is always allowed; these are extra
        addresses (aliases) the provider lets this account send as.
      </div>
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
