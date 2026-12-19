<script lang="ts">
  import AppHeader from '$lib/components/AppHeader.svelte';

  // One persistent header for the whole signed-in area; pages render below it.
</script>

<AppHeader />

<div class="app-content">
  <slot />
</div>

<style>
  /* Pages in the (app) group size themselves: settings pages use .app-shell,
     the mail view fills the rest of the viewport under the header. */
  .app-content {
    height: calc(100vh - var(--header-h));
    height: calc(100dvh - var(--header-h));
    overflow: auto;
  }
</style>
