<script lang="ts">
  import { onMount } from 'svelte';
  import { goto } from '$app/navigation';

  // The root of the signed-in area is the mail view.
  onMount(() => {
    goto('/mail', { replaceState: true });
  });
</script>

<p class="muted app-shell">Loading…</p>
