<script lang="ts">
  import { emailHtmlToSrcdoc } from '$lib/util/sanitize';

  // Renders an email's HTML body in a locked-down iframe: sandboxed (no
  // scripts, opaque origin), scripts and remote references stripped before
  // rendering, and a CSP that blocks any network load. The document is
  // rebuilt only when the HTML changes.
  export let html: string;

  $: srcdoc = html ? emailHtmlToSrcdoc(html) : '';
</script>

{#if srcdoc}
  <iframe class="html-frame" sandbox="" srcdoc={srcdoc} title="Email body (sanitized)" referrerpolicy="no-referrer"></iframe>
{:else}
  <p class="muted">This message has no HTML body.</p>
{/if}

<style>
  .html-frame {
    width: 100%;
    height: 60vh;
    min-height: 240px;
    border: 1px solid var(--hairline);
    border-radius: var(--radius-sm);
    background: #ffffff; /* HTML mail assumes a light canvas */
    display: block;
  }
</style>
