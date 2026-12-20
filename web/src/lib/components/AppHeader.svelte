<script lang="ts">
  import { scale } from 'svelte/transition';
  import { page } from '$app/stores';
  import { authStore } from '$lib/stores/auth';
  import { goto } from '$app/navigation';
  import Icon from './Icon.svelte';

  // Top app bar: brand, primary navigation and the account menu. Sign out
  // lives only here, never on a page button.
  export let showAccount: boolean = true;

  let menuOpen = false;

  function nav(path: string) {
    menuOpen = false;
    goto(path);
  }

  async function logout() {
    menuOpen = false;
    await authStore.logout();
    goto('/login');
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') menuOpen = false;
  }

  $: path = $page.url.pathname;
</script>

<svelte:window on:keydown={onKeydown} />

<header class="app-bar">
  <a class="brand" href="/" aria-label="Courier home">
    <img src="/logo.png" alt="" width={28} height={28} />
    <span>Courier</span>
  </a>

  {#if showAccount && $authStore.user}
    <nav class="top-nav" aria-label="Main">
      <a href="/mail" class:active={path.startsWith('/mail')} aria-current={path.startsWith('/mail') ? 'page' : undefined}>
        <Icon name="mail" size={18} /><span>Mail</span>
      </a>
      <a href="/calendar" class:active={path.startsWith('/calendar')} aria-current={path.startsWith('/calendar') ? 'page' : undefined}>
        <Icon name="calendar" size={18} /><span>Calendar</span>
      </a>
      <a href="/unsubscribes" class:active={path.startsWith('/unsubscribes')} aria-current={path.startsWith('/unsubscribes') ? 'page' : undefined}>
        <Icon name="unsubscribe" size={18} /><span>Unsubscribes</span>
      </a>
      <a href="/accounts" class:active={path.startsWith('/accounts')} aria-current={path.startsWith('/accounts') ? 'page' : undefined}>
        <Icon name="accounts" size={18} /><span>Accounts</span>
      </a>
    </nav>
  {/if}
  <div class="grow"></div>

  {#if showAccount && $authStore.user}
    <div class="account-wrap">
      <button
        class="btn icon ghost"
        on:click={() => (menuOpen = !menuOpen)}
        aria-label="Account menu"
        aria-expanded={menuOpen}
        class:active={menuOpen}
      >
        <Icon name="user" size={20} />
      </button>

      {#if menuOpen}
        <button class="menu-backdrop" on:click={() => (menuOpen = false)} aria-label="Close menu" tabindex="-1"></button>
        <div class="menu" role="menu" aria-label="Account" in:scale={{ duration: 130, start: 0.94 }}>
          <div class="menu-identity">
            <span class="menu-avatar"><Icon name="user" size={18} /></span>
            <div class="menu-id-text">
              <strong>{$authStore.user?.name || '—'}</strong>
              <div class="menu-email">{$authStore.user?.email}</div>
            </div>
          </div>

          <button class="menu-item" role="menuitem" on:click={() => nav('/account/edit')}>
            <Icon name="pencil" size={17} />
            <span>Edit profile</span>
          </button>
          <button class="menu-item" role="menuitem" on:click={() => nav('/account/security')}>
            <Icon name="shield" size={17} />
            <span>Security &amp; connected apps</span>
          </button>

          <div class="menu-divider"></div>

          <button class="menu-item menu-signout" role="menuitem" on:click={logout}>
            <Icon name="logout" size={17} />
            <span>Sign out</span>
          </button>
        </div>
      {/if}
    </div>
  {/if}
</header>

<style>
  .brand {
    display: flex;
    align-items: center;
    gap: 0.55rem;
    text-decoration: none;
    color: var(--text);
    font-size: 1.05rem;
    font-weight: 700;
    letter-spacing: -0.005em;
  }
  .brand img {
    border-radius: 8px;
    box-shadow: 0 2px 8px rgba(0, 0, 0, 0.4);
  }

  .account-wrap {
    position: relative;
    display: flex;
  }
</style>
