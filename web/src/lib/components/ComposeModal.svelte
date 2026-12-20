<script lang="ts">
  import { createEventDispatcher } from 'svelte';
  import Modal from './Modal.svelte';
  import { mail } from '$lib/api/endpoints';
  import { ApiError } from '$lib/api/client';
  import type { MailAccount } from '$lib/api/types';

  // Compose and send an email from one of the connected accounts. Sending
  // happens on the server through that account's SMTP server. Sending is a
  // web-UI feature only: agents over MCP cannot call it.

  type Identity = {
    key: string;
    accountId: string;
    address: string;
    label: string;
  };

  export let accounts: MailAccount[] = [];
  export let defaultAccountId = '';

  const dispatch = createEventDispatcher<{ sent: string; cancel: void }>();

  // One choice per send-as address of each account: the account's own
  // username address plus any alternate addresses configured for it. The
  // account's display name (if set) is shown with the address.
  $: identities = accounts.flatMap((acct) => {
    const addresses = [acct.username, ...(acct.sendAsAddresses ?? [])].filter(
      (address, index, all) =>
        address !== '' && all.findIndex((other) => other.toLowerCase() === address.toLowerCase()) === index
    );
    const name = (acct.displayName ?? '').trim();
    return addresses.map((address) => ({
      key: `${acct.id}|${address}`,
      accountId: acct.id,
      address,
      label: `${acct.label}: ${name ? `${name} <${address}>` : address}`
    }));
  });

  let identityKey = '';
  $: if (identities.length > 0 && !identities.some((i) => i.key === identityKey)) {
    const preferred = identities.find((i) => i.accountId === defaultAccountId) ?? identities[0];
    identityKey = preferred.key;
  }

  let to = '';
  let cc = '';
  let bcc = '';
  let showCc = false;
  let showBcc = false;
  let subject = '';
  let body = '';
  let attachments: File[] = [];
  let busy = false;
  let error = '';

  function splitList(value: string): string[] {
    return value
      .split(/[,\n;]+/)
      .map((s) => s.trim())
      .filter((s) => s !== '');
  }

  function onFiles(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    attachments = Array.from(input.files ?? []);
  }

  function removeAttachment(index: number) {
    attachments = attachments.filter((_, i) => i !== index);
  }

  async function fileToBase64(file: File): Promise<string> {
    const bytes = new Uint8Array(await file.arrayBuffer());
    let binary = '';
    const chunk = 0x2000;
    for (let i = 0; i < bytes.length; i += chunk) {
      binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
    }
    return btoa(binary);
  }

  async function submit() {
    if (busy) return;
    error = '';
    const toList = splitList(to);
    const ccList = splitList(cc);
    const bccList = splitList(bcc);
    const identity = identities.find((i) => i.key === identityKey);
    if (!identity) {
      error = 'Choose the address to send from.';
      return;
    }
    if (toList.length + ccList.length + bccList.length === 0) {
      error = 'Add at least one recipient.';
      return;
    }
    busy = true;
    try {
      const files = [];
      for (const file of attachments) {
        files.push({
          filename: file.name,
          contentType: file.type || 'application/octet-stream',
          content: await fileToBase64(file)
        });
      }
      await mail.send({
        accountId: identity.accountId,
        fromAddress: identity.address,
        to: toList,
        cc: ccList,
        bcc: bccList,
        subject: subject.trim(),
        body,
        attachments: files
      });
      dispatch('sent', identity.accountId);
    } catch (e) {
      error = e instanceof ApiError ? e.message : e instanceof Error ? e.message : 'Could not send the message.';
    } finally {
      busy = false;
    }
  }
</script>

<Modal title="New message" on:close={() => dispatch('cancel')}>
  <form on:submit|preventDefault={submit} class="stack">
    <div class="field">
      <label for="compose-from">From</label>
      <select id="compose-from" bind:value={identityKey} disabled={busy}>
        {#each identities as identity (identity.key)}
          <option value={identity.key}>{identity.label}</option>
        {/each}
      </select>
    </div>

    <div class="field">
      <label for="compose-to">To</label>
      <input
        id="compose-to"
        type="text"
        bind:value={to}
        placeholder="name@example.com, …"
        autocomplete="off"
        disabled={busy}
      />
    </div>

    <div class="row tight">
      {#if !showCc}
        <button type="button" class="ghost compact" on:click={() => (showCc = true)}>Add Cc</button>
      {/if}
      {#if !showBcc}
        <button type="button" class="ghost compact" on:click={() => (showBcc = true)}>Add Bcc</button>
      {/if}
    </div>

    {#if showCc}
      <div class="field">
        <label for="compose-cc">Cc</label>
        <input id="compose-cc" type="text" bind:value={cc} autocomplete="off" disabled={busy} />
      </div>
    {/if}
    {#if showBcc}
      <div class="field">
        <label for="compose-bcc">Bcc</label>
        <input id="compose-bcc" type="text" bind:value={bcc} autocomplete="off" disabled={busy} />
      </div>
    {/if}

    <div class="field">
      <label for="compose-subject">Subject</label>
      <input id="compose-subject" type="text" bind:value={subject} autocomplete="off" disabled={busy} />
    </div>

    <div class="field">
      <label for="compose-body">Message</label>
      <textarea id="compose-body" rows="8" bind:value={body} disabled={busy}></textarea>
    </div>

    <div class="field">
      <label for="compose-files">Attachments</label>
      <input id="compose-files" type="file" multiple on:change={onFiles} disabled={busy} />
      {#if attachments.length > 0}
        <div class="stack" style="gap: 0.25rem; margin-top: 0.4rem;">
          {#each attachments as file, i (file.name + i)}
            <div class="row tight">
              <span class="grow ellipsis" style="font-size: 0.85rem;">
                {file.name} ({Math.max(1, Math.round(file.size / 1024))} KB)
              </span>
              <button
                type="button"
                class="ghost compact"
                on:click={() => removeAttachment(i)}
                disabled={busy}
                aria-label={`Remove ${file.name}`}
              >
                Remove
              </button>
            </div>
          {/each}
        </div>
      {/if}
    </div>

    {#if error}<p class="error">{error}</p>{/if}

    <div class="row" style="justify-content: flex-end;">
      <button type="button" class="ghost" on:click={() => dispatch('cancel')} disabled={busy}>Cancel</button>
      <button type="submit" class="primary" disabled={busy}>{busy ? 'Sending…' : 'Send'}</button>
    </div>
  </form>
</Modal>
