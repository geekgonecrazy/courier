<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { mail } from '$lib/api/endpoints';
  import { formatFullDate } from '$lib/util/format';
  import type { MailUnsubscribeRecord, MailUnsubscribeStatus } from '$lib/api/types';

  // Every unsubscribe request the user has made, including failures, with the
  // sender/list identity that future messages are matched against. Rendered
  // inside the mail shell (not as a top-level app section).
  let records: MailUnsubscribeRecord[] = [];
  let loading = true;
  let error = '';

  async function load() {
    try {
      const res = await mail.unsubscribes();
      records = res.unsubscribes ?? [];
      error = '';
    } catch (e) {
      error = e instanceof Error ? e.message : 'Could not load unsubscribe history.';
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void load();
  });

  function statusInfo(status: MailUnsubscribeStatus): { label: string; cls: string } {
    switch (status) {
      case 'MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED':
        return { label: 'Succeeded', cls: 'good' };
      case 'MAIL_UNSUBSCRIBE_STATUS_FAILED':
        return { label: 'Failed', cls: 'bad' };
      case 'MAIL_UNSUBSCRIBE_STATUS_PENDING':
        return { label: 'Pending', cls: 'warn' };
      default:
        return { label: status, cls: '' };
    }
  }

  function methodLabel(method: string): string {
    switch (method) {
      case 'MAIL_UNSUBSCRIBE_METHOD_ONE_CLICK':
        return 'One-click request';
      case 'MAIL_UNSUBSCRIBE_METHOD_HTTP':
        return 'Unsubscribe link';
      case 'MAIL_UNSUBSCRIBE_METHOD_MAILTO':
        return 'Unsubscribe email';
      default:
        return method;
    }
  }

  // Show a compact version of the target (the host for links, the recipient
  // for mailto) while keeping the full value in the title attribute.
  function targetLabel(target: string): string {
    try {
      if (target.startsWith('mailto:')) {
        return target.slice('mailto:'.length).split('?')[0] || target;
      }
      const u = new URL(target);
      return u.host + (u.pathname !== '/' ? u.pathname : '');
    } catch {
      return target;
    }
  }
</script>

<div class="history-content">
  <p class="muted" style="font-size: 0.9rem; margin-bottom: 1rem;">
    Every unsubscribe you've requested from a message, with its outcome. Mail that arrives after a
    successful unsubscribe from the same list or sender is flagged in your inbox.
  </p>

  {#if error}<p class="error">{error}</p>{/if}

  {#if loading}
    <p class="muted">Loading…</p>
  {:else if records.length === 0}
    <div class="empty-state card">
      <span class="icon-circle"><Icon name="unsubscribe" size={26} /></span>
      <h2 style="margin-top: 0;">No unsubscribes yet</h2>
      <p>Open a message that offers an unsubscribe action and use the Unsubscribe button.</p>
    </div>
  {:else}
    <div class="stack">
      {#each records as r (r.id)}
        {@const st = statusInfo(r.status)}
        <div class="card">
          <div class="row" style="align-items: flex-start;">
            <span class="icon-circle"><Icon name="unsubscribe" size={18} /></span>
            <div class="grow">
              <div class="row" style="flex-wrap: wrap; gap: 0.4rem;">
                <strong>{r.senderName || r.senderEmail || 'Unknown sender'}</strong>
                <span class="badge {st.cls}">{st.label}</span>
              </div>
              <div class="muted" style="font-size: 0.85rem;">
                {r.senderEmail}{r.listId ? ` · list ${r.listId}` : ''}
              </div>
              {#if r.subject}
                <div style="margin-top: 0.3rem;">{r.subject}</div>
              {/if}
              <div class="muted" style="font-size: 0.82rem; margin-top: 0.4rem;">
                {methodLabel(r.method)} → <span title={r.target}>{targetLabel(r.target)}</span>
                · requested {formatFullDate(r.requestedAt)}
                {#if r.completedAt} · completed {formatFullDate(r.completedAt)}{/if}
              </div>
              {#if r.error}
                <div class="error" style="margin-top: 0.5rem;">{r.error}</div>
              {/if}
              {#if r.sourceMessageId}
                <div style="margin-top: 0.55rem;">
                  <a href={`/mail/${r.sourceMessageId}${r.sourceAccountId ? `?account=${r.sourceAccountId}` : ''}`}>
                    Open source message
                  </a>
                </div>
              {/if}
            </div>
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .history-content {
    padding: 1rem 1.25rem 3rem;
    max-width: 820px;
  }
</style>
