<script lang="ts">
  import type { SVGAttributes } from 'svelte/elements';

  // Small inline SVG icon set. Stroke icons in Heroicons / Lucide style.
  // Keeps bundle weight low and avoids a font/dep.
  export let name:
    | 'mail'
    | 'calendar'
    | 'accounts'
    | 'inbox'
    | 'sent'
    | 'drafts'
    | 'junk'
    | 'trash'
    | 'archive'
    | 'folder'
    | 'search'
    | 'refresh'
    | 'paperclip'
    | 'star'
    | 'chevron-left'
    | 'chevron-right'
    | 'user'
    | 'shield'
    | 'logout'
    | 'pencil'
    | 'check'
    | 'plus'
    | 'alert'
    | 'clock'
    | 'globe'
    | 'link'
    | 'unsubscribe'
    | 'x';
  export let size: number = 24;
  // Extra classes (e.g. a spin animation while syncing).
  export let cls: string = '';

  const stroke: SVGAttributes<SVGSVGElement> = {
    fill: 'none',
    stroke: 'currentColor',
    'stroke-linecap': 'round',
    'stroke-linejoin': 'round',
    'stroke-width': '1.8'
  };
</script>

{#if name === 'mail'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <rect x="3" y="5" width="18" height="14" rx="2.5"/><path d="m3.5 7 8.5 6 8.5-6"/>
  </svg>
{:else if name === 'calendar'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <rect x="3" y="5" width="18" height="16" rx="2.5"/><path d="M3 10h18M8 3v4M16 3v4"/>
  </svg>
{:else if name === 'accounts'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>
  </svg>
{:else if name === 'inbox'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M3 13.5V17a3 3 0 0 0 3 3h12a3 3 0 0 0 3-3v-3.5"/><path d="M3 13.5h5l1.5 2.5h5l1.5-2.5h5"/><path d="M5.5 5h13l2.5 8.5M5.5 5 3 13.5"/>
  </svg>
{:else if name === 'sent'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="m21 3-10.5 18-2.2-7.3L3 11.5z"/><path d="M21 3 8.3 13.7"/>
  </svg>
{:else if name === 'drafts'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z"/>
  </svg>
{:else if name === 'junk'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <circle cx="12" cy="12" r="9"/><path d="M5.8 5.8l12.4 12.4"/>
  </svg>
{:else if name === 'trash'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M4 7h16M9 7V4h6v3M6 7l1 13a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-13M10 11v7M14 11v7"/>
  </svg>
{:else if name === 'archive'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <rect x="3" y="4" width="18" height="5" rx="1.5"/><path d="M5 9v9a3 3 0 0 0 3 3h8a3 3 0 0 0 3-3V9M10 13h4"/>
  </svg>
{:else if name === 'folder'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>
  </svg>
{:else if name === 'search'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <circle cx="11" cy="11" r="6.5"/><path d="m20 20-4.3-4.3"/>
  </svg>
{:else if name === 'refresh'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M20 11a8 8 0 0 0-14.3-4.9L4 8"/><path d="M4 4v4h4"/><path d="M4 13a8 8 0 0 0 14.3 4.9L20 16"/><path d="M20 20v-4h-4"/>
  </svg>
{:else if name === 'paperclip'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="m20 11.5-8.3 8.3a5.3 5.3 0 0 1-7.5-7.5l8.8-8.8a3.5 3.5 0 0 1 5 5l-8.8 8.8a1.8 1.8 0 0 1-2.5-2.5l7.8-7.8"/>
  </svg>
{:else if name === 'star'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} fill="currentColor" aria-hidden="true">
    <path d="m12 2.8 2.8 5.9 6.4.8-4.7 4.4 1.2 6.3L12 17.1l-5.7 3.1 1.2-6.3-4.7-4.4 6.4-.8z"/>
  </svg>
{:else if name === 'chevron-left'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M15 6l-6 6 6 6"/>
  </svg>
{:else if name === 'chevron-right'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M9 6l6 6-6 6"/>
  </svg>
{:else if name === 'user'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <circle cx="12" cy="8" r="4"/><path d="M4 21c0-4 3.6-6.5 8-6.5s8 2.5 8 6.5"/>
  </svg>
{:else if name === 'shield'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M12 3l8 3v6c0 4.5-3.4 8-8 9-4.6-1-8-4.5-8-9V6z"/><path d="M9 12l2 2 4-4"/>
  </svg>
{:else if name === 'logout'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>
  </svg>
{:else if name === 'pencil'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M4 20h4l10-10-4-4L4 16v4z"/><path d="M14 6l4 4"/>
  </svg>
{:else if name === 'check'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} stroke-width="2.5" aria-hidden="true">
    <path d="M5 13l4 4L19 7"/>
  </svg>
{:else if name === 'plus'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} stroke-width="2.2" aria-hidden="true">
    <path d="M12 5v14M5 12h14"/>
  </svg>
{:else if name === 'alert'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M12 3 2.5 20h19z"/><path d="M12 10v4.5M12 17.2h.01"/>
  </svg>
{:else if name === 'clock'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>
  </svg>
{:else if name === 'globe'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>
  </svg>
{:else if name === 'x'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M6 6l12 12M18 6L6 18"/>
  </svg>
{:else if name === 'link'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M10 14a5 5 0 0 0 7 0l2.3-2.3a5 5 0 0 0-7-7L11 6"/><path d="M14 10a5 5 0 0 0-7 0L4.7 12.3a5 5 0 0 0 7 7L13 18"/>
  </svg>
{:else if name === 'unsubscribe'}
  <svg viewBox="0 0 24 24" width={size} height={size} class={cls} {...stroke} aria-hidden="true">
    <path d="M21 12V7a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h8"/><path d="m3.5 7 8.5 6 8.5-6"/><path d="m16 16 5 5m0-5-5 5"/>
  </svg>
{/if}
