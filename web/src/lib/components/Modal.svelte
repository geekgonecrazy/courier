<script lang="ts">
  import { createEventDispatcher } from 'svelte';
  import { fade, scale } from 'svelte/transition';
  import Icon from './Icon.svelte';

  // A small modal dialog for forms and confirmations. Closing it (the X
  // button, a click on the backdrop, or Escape) dispatches the "close"
  // event, which callers listen to with on:close; an onClose prop is also
  // honored when given.
  export let title: string;
  export let onClose: (() => void) | null = null;

  const dispatch = createEventDispatcher<{ close: void }>();

  function close() {
    if (onClose) onClose();
    dispatch('close');
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') close();
  }
</script>

<svelte:window on:keydown={onKeydown} />

<div class="modal-backdrop" transition:fade={{ duration: 120 }} on:click|self={close} role="presentation">
  <div class="modal" role="dialog" aria-modal="true" aria-label={title} transition:scale={{ duration: 160, start: 0.96 }}>
    <div class="row" style="margin-bottom: 0.75rem;">
      <h2 class="grow" style="margin: 0;">{title}</h2>
      <button class="btn icon ghost compact" on:click={close} aria-label="Close">
        <Icon name="x" size={20} />
      </button>
    </div>
    <slot />
  </div>
</div>
