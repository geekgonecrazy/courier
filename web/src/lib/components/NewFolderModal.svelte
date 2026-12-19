<script lang="ts">
  import { createEventDispatcher } from 'svelte';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import { mail } from '$lib/api/endpoints';
  import type { MailAccount, MailFolder } from '$lib/api/types';

  // Creates a folder on the mail server for one account. A name that
  // contains the account's delimiter ("Work/Receipts") makes a nested
  // folder.

  export let account: MailAccount;
  export let delimiter = '/';

  const dispatch = createEventDispatcher<{ saved: MailFolder; cancel: void }>();

  let name = '';
  let busy = false;
  let error = '';

  async function submit() {
    const value = name.trim();
    if (!value || busy) return;
    busy = true;
    error = '';
    try {
      const { folder } = await mail.createFolder(account.id, value);
      dispatch('saved', folder);
    } catch (e) {
      error = e instanceof Error ? e.message : 'Could not create the folder.';
    } finally {
      busy = false;
    }
  }
</script>

<Modal title={`New folder in ${account.label}`} on:close={() => dispatch('cancel')}>
  <form on:submit|preventDefault={submit} class="stack">
    <div class="field">
      <span class="field-label">Folder name</span>
      <input type="text" bind:value={name} placeholder="Receipts" maxlength="255" disabled={busy} />
      <span class="help">
        To put it inside another folder, separate the names with “{delimiter}”, as in
        “Work{delimiter}Receipts”.
      </span>
    </div>
    {#if error}<p class="error">{error}</p>{/if}
    <div class="row" style="justify-content: flex-end;">
      <button type="button" class="ghost" on:click={() => dispatch('cancel')} disabled={busy}>Cancel</button>
      <button type="submit" class="primary" disabled={busy || !name.trim()}>
        <Icon name="plus" size={16} /> {busy ? 'Creating…' : 'Create folder'}
      </button>
    </div>
  </form>
</Modal>
