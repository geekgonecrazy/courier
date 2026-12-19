<script lang="ts">
  import Icon from '$lib/components/Icon.svelte';
  import { authStore } from '$lib/stores/auth';
  import { auth as authApi } from '$lib/api/endpoints';

  // The root layout only renders this page once auth is loaded, so the user
  // is available at component init.
  let name = $authStore.user?.name ?? '';
  let email = $authStore.user?.email ?? '';
  let busy = false;
  let error = '';
  let saved = false;

  async function save() {
    busy = true;
    error = '';
    saved = false;
    try {
      const { user } = await authApi.updateMe(name, email);
      authStore.setUser(user);
      saved = true;
    } catch (e: any) {
      error = e?.status === 409 ? 'That email is already in use.' : e?.message ?? String(e);
    } finally {
      busy = false;
    }
  }
</script>

<div class="app-shell">
  <h1 class="title-large">Edit profile</h1>
  <p class="subtitle">Your name and the email you sign in with.</p>

  <div class="card stack">
    <div class="field">
      <label for="acc-name">Display name</label>
      <input id="acc-name" type="text" bind:value={name} autocomplete="name" placeholder="Your name" />
    </div>
    <div class="field">
      <label for="acc-email">Email</label>
      <input id="acc-email" type="email" bind:value={email} autocomplete="email" required />
    </div>
    {#if error}<p class="error">{error}</p>{/if}
    {#if saved}<p class="notice">Profile saved.</p>{/if}
    <button class="primary" disabled={busy || !email} on:click={save}>
      {busy ? '…' : 'Save changes'}
    </button>
  </div>

  <p class="muted" style="font-size: 0.85rem; display: flex; align-items: center; gap: 0.4rem;">
    <Icon name="shield" size={14} />
    Password and sessions live in <a href="/account/security">Security</a>.
  </p>
</div>
