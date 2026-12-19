<script lang="ts">
  import Icon from '$lib/components/Icon.svelte';
</script>

<div class="empty-state" style="padding-top: 20vh;">
  <span class="icon-circle" style="width: 64px; height: 64px; border-radius: 20px; margin: 0 auto 1rem; display: inline-flex;">
    <Icon name="mail" size={32} />
  </span>
  <h2>No message selected</h2>
  <p>Choose a message from the list to read it.</p>
</div>
