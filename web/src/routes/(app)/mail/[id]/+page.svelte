<script lang="ts">
  import { page } from '$app/stores';
  import { goto } from '$app/navigation';
  import { fade } from 'svelte/transition';
  import Icon from '$lib/components/Icon.svelte';
  import SafeHtml from '$lib/components/SafeHtml.svelte';
  import { mail } from '$lib/api/endpoints';
  import { mailStore } from '$lib/stores/mail';
  import { formatFullDate, formatListDate, formatAddress, formatAddressDetail, formatSize } from '$lib/util/format';
  import type { MailMessage } from '$lib/api/types';

  // Reading pane. Opening a message marks it read (on the mail server too);
  // the body is shown as plain text by default, and HTML only in a
  // sandboxed, sanitized iframe.

  let message: MailMessage | null = null;
  let error = '';
  let markError = '';
  let loading = true;
  let viewHtml = false;

  // Participant names are clickable to reveal the underlying email address.
  // Keys include the role so the same address can be expanded independently
  // in From, To and Cc. Template expressions test expandedParticipants
  // directly so Svelte tracks the click-to-expand dependency.
  let expandedParticipants = new Set<string>();

  function participantKey(role: string, email: string): string {
    return `${role}:${email.toLowerCase()}`;
  }

  function toggleParticipant(key: string) {
    const next = new Set(expandedParticipants);
    if (next.has(key)) next.delete(key);
    else next.add(key);
    expandedParticipants = next;
  }

  // The From label is a single reactive value so it updates when the click
  // state changes and avoids null checks in the template.
  $: fromEmail = message?.from?.email ?? '';
  $: fromDetail = message?.from ? formatAddressDetail(message.from) : '';
  $: fromCompact = message?.from ? formatAddress(message.from) : '';
  $: fromExpanded = expandedParticipants.has(participantKey('from', fromEmail));
  $: fromText = fromExpanded ? fromDetail : fromCompact;

  // Unsubscribing acts on the message's List-Unsubscribe header; the action
  // and its outcome are tracked server-side.
  let unsubscribing = false;
  let unsubscribeNote = '';
  let unsubscribeError = '';

  async function unsubscribe() {
    if (!message || unsubscribing) return;
    unsubscribing = true;
    unsubscribeNote = '';
    unsubscribeError = '';
    try {
      const res = await mail.unsubscribe(message.id);
      if (res.message) {
        message = {
          ...message,
          unsubscribe: res.message.unsubscribe,
          hasUnsubscribe: res.message.hasUnsubscribe,
          afterUnsubscribe: res.message.afterUnsubscribe,
          unsubscribed: res.message.unsubscribed,
          unsubscribedAt: res.message.unsubscribedAt
        };
      }
      if (res.unsubscribe.status === 'MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED') {
        unsubscribeNote = `Unsubscribed from ${message.from ? formatAddress(message.from) : 'this sender'}. Future mail from this sender or list will be flagged.`;
      } else {
        unsubscribeNote = `Unsubscribe recorded (${res.unsubscribe.error || res.unsubscribe.status}).`;
      }
    } catch (e) {
      unsubscribeError = e instanceof Error ? e.message : 'Could not unsubscribe.';
    } finally {
      unsubscribing = false;
    }
  }

  // Moving the message to another folder of the same account. The move is
  // made on the mail server; afterwards the user returns to the list.
  let moveTo = '';
  let moving = false;
  let moveError = '';
  $: moveTargets = message
    ? ($mailStore.folders[message.accountId] ?? []).filter((f) => f.id !== message!.folderId)
    : [];

  // Switch the open message between read and unread. Marking it unread
  // returns to the list, so the message is left for later.
  let togglingRead = false;
  async function toggleReadState() {
    if (!message || togglingRead) return;
    togglingRead = true;
    markError = '';
    try {
      if (message.seen) {
        await mail.markUnread(message.id);
        mailStore.markUnread(message.id, message.folderId);
        goto(backHref);
      } else {
        await mail.markRead(message.id);
        mailStore.markRead(message.id, message.folderId);
        message = { ...message, seen: true };
      }
    } catch (e) {
      markError = e instanceof Error ? e.message : 'Could not change the read state.';
    } finally {
      togglingRead = false;
    }
  }

  // Delete moves the message to the account's Trash folder on the mail
  // server, where it can be restored from any mail app.
  let deleting = false;
  let deleteError = '';
  async function deleteMessage() {
    if (!message || deleting) return;
    deleting = true;
    deleteError = '';
    try {
      await mail.remove(message.id);
      const accountId = message.accountId;
      await mailStore.reloadAccount(accountId);
      goto(backHref);
    } catch (e) {
      deleteError = e instanceof Error ? e.message : 'Could not delete the message.';
      deleting = false;
    }
  }

  async function moveMessage() {
    if (!message || !moveTo || moving) return;
    moving = true;
    moveError = '';
    try {
      await mail.move(message.id, moveTo);
      const accountId = message.accountId;
      await mailStore.reloadAccount(accountId);
      goto(backHref);
    } catch (e) {
      moveError = e instanceof Error ? e.message : 'Could not move the message.';
      moveTo = '';
    } finally {
      moving = false;
    }
  }

  $: id = $page.params.id ?? '';
  $: accountId = $page.url.searchParams.get('account') ?? '';
  $: folderId = $page.url.searchParams.get('folder') ?? '';
  $: query = $page.url.searchParams.get('q') ?? '';
  $: backHref = (() => {
    const params = new URLSearchParams();
    if (accountId) params.set('account', accountId);
    if (folderId) params.set('folder', folderId);
    if (query) params.set('q', query);
    if ($page.url.searchParams.get('unsub') === '1') params.set('unsub', '1');
    if ($page.url.searchParams.get('after') === '1') params.set('after', '1');
    const qs = params.toString();
    return `/mail${qs ? `?${qs}` : ''}`;
  })();

  let loadedId = '';
  $: if (id && id !== loadedId) {
    loadedId = id;
    void load(id);
  }

  async function load(id: string) {
    loading = true;
    error = '';
    markError = '';
    unsubscribeNote = '';
    unsubscribeError = '';
    expandedParticipants = new Set();
    message = null;
    viewHtml = false;
    try {
      const { message: m } = await mail.get(id, true);
      if (loadedId !== id) return; // the user moved on
      message = m;
      viewHtml = m.bodyText === '' && m.bodyHtml !== '';
      if (!m.seen) {
        // Marking read reaches out to the IMAP server; if that fails the
        // message still shows, and the list keeps it unread.
        try {
          await mail.markRead(id);
          mailStore.markRead(id, m.folderId);
        } catch (e) {
          markError = e instanceof Error ? e.message : 'Could not mark as read.';
        }
      }
    } catch (e) {
      if (loadedId !== id) return;
      error = e instanceof Error ? e.message : 'Could not load the message.';
    } finally {
      if (loadedId === id) loading = false;
    }
  }

  function goBack() {
    goto(backHref);
  }

  $: hasText = !!message && message.bodyText !== '';
  $: hasHtml = !!message && message.bodyHtml !== '';
</script>

{#if loading}
  <div class="empty-state" style="padding-top: 20vh;"><p>Loading…</p></div>
{:else if error}
  <div class="empty-state" style="padding-top: 15vh;">
    <h2>Could not open the message</h2>
    <p>{error}</p>
    <button class="ghost" on:click={goBack}>Back to list</button>
  </div>
{:else if message}
  <div class="read-toolbar">
    <button class="btn icon ghost compact mobile-back" on:click={goBack} aria-label="Back to list" title="Back to list">
      <Icon name="chevron-left" size={22} />
    </button>
    <span class="grow ellipsis muted" style="font-size: 0.9rem;">
      {message.subject || '(no subject)'}
    </span>
    {#if message.hasUnsubscribe}
      {#if message.unsubscribed}
        <span
          class="unsubscribed-pill"
          title={`You unsubscribed ${message.unsubscribedAt ? formatFullDate(message.unsubscribedAt) : ''}`}
        >
          <Icon name="check" size={14} />
          <span>Unsubscribed</span>
          {#if message.unsubscribedAt}<span class="when">{formatListDate(message.unsubscribedAt)}</span>{/if}
        </span>
      {:else}
        <button
          class="btn compact"
          class:primary={message.unsubscribe?.oneClick}
          disabled={unsubscribing}
          on:click={unsubscribe}
          title={message.unsubscribe?.oneClick ? 'Unsubscribe using one-click (RFC 8058)' : 'Unsubscribe from this sender'}
        >
          <Icon name="unsubscribe" size={15} />
          {unsubscribing ? 'Unsubscribing…' : 'Unsubscribe'}
        </button>
      {/if}
    {/if}
    <button
      class="btn icon ghost compact"
      title={message.seen ? 'Mark as unread' : 'Mark as read'}
      aria-label={message.seen ? 'Mark as unread' : 'Mark as read'}
      disabled={togglingRead}
      on:click={toggleReadState}
    >
      <Icon name={message.seen ? 'mail' : 'check'} size={18} />
    </button>
    <button
      class="btn icon ghost compact"
      title="Delete"
      aria-label="Delete this message"
      disabled={deleting}
      on:click={deleteMessage}
    >
      <Icon name="trash" size={18} />
    </button>
    {#if moveTargets.length > 0}
      <select
        class="compact move-select"
        bind:value={moveTo}
        on:change={moveMessage}
        disabled={moving}
        aria-label="Move to another folder"
        title="Move to another folder"
      >
        <option value="">{moving ? 'Moving…' : 'Move to…'}</option>
        {#each moveTargets as folder (folder.id)}
          <option value={folder.id}>{folder.name}</option>
        {/each}
      </select>
    {/if}
    {#if hasText && hasHtml}
      <div class="row tight" role="group" aria-label="Body format">
        <button class="btn compact" class:primary={!viewHtml} on:click={() => (viewHtml = false)} aria-pressed={!viewHtml}>Text</button>
        <button class="btn compact" class:primary={viewHtml} on:click={() => (viewHtml = true)} aria-pressed={viewHtml}>HTML</button>
      </div>
    {/if}
  </div>

  <article class="read-body" in:fade={{ duration: 120 }}>
    {#if message.afterUnsubscribe}
      <div class="unsubscribe-warning" role="status">
        <Icon name="alert" size={18} />
        <div>
          <strong>Received after you unsubscribed.</strong>
          <span>This message arrived after your unsubscribe request for this sender or mailing list.</span>
        </div>
      </div>
    {/if}
    {#if unsubscribeNote}
      <p class="notice" style="margin-bottom: 1rem;">{unsubscribeNote}</p>
    {/if}
    {#if unsubscribeError}
      <p class="error" style="margin-bottom: 1rem;">{unsubscribeError}</p>
    {/if}
    {#if markError}
      <p class="notice" style="margin-bottom: 1rem;">The message could not be marked as read on the server: {markError}</p>
    {/if}
    {#if moveError}
      <p class="notice" style="margin-bottom: 1rem;">The message could not be moved: {moveError}</p>
    {/if}
    {#if deleteError}
      <p class="notice" style="margin-bottom: 1rem;">The message could not be deleted: {deleteError}</p>
    {/if}

    <header class="message-head">
      <h1 class="subject">{message.subject || '(no subject)'}</h1>
      {#if message?.from}
        <div class="meta-row">
          <span class="label">From</span>
          <span class="value">
            {#if fromExpanded}
              <span class="participant expanded strong">{fromDetail}</span>
            {:else}
              <button
                class="participant strong"
                type="button"
                title={fromDetail}
                aria-expanded={fromExpanded}
                on:click={() => toggleParticipant(participantKey('from', fromEmail))}
              >
                {fromCompact}
              </button>
            {/if}
          </span>
        </div>
      {/if}
      {#if message.to.length > 0}
        <div class="meta-row">
          <span class="label">To</span>
          <span class="value">
            {#each message.to as recipient, i}
              {@const toKey = participantKey('to', recipient.email)}
              {#if recipient.name}
                {#if expandedParticipants.has(toKey)}
                  <span class="participant expanded">{formatAddressDetail(recipient)}</span>
                {:else}
                  <button
                    class="participant"
                    type="button"
                    title={formatAddressDetail(recipient)}
                    aria-expanded={expandedParticipants.has(toKey)}
                    on:click={() => toggleParticipant(toKey)}
                  >
                    {formatAddress(recipient)}
                  </button>
                {/if}
              {:else}
                <span>{formatAddress(recipient)}</span>
              {/if}
              {#if i < message.to.length - 1}<span class="participant-sep">, </span>{/if}
            {/each}
          </span>
        </div>
      {/if}
      {#if message.cc.length > 0}
        <div class="meta-row">
          <span class="label">Cc</span>
          <span class="value">
            {#each message.cc as recipient, i}
              {@const ccKey = participantKey('cc', recipient.email)}
              {#if recipient.name}
                {#if expandedParticipants.has(ccKey)}
                  <span class="participant expanded">{formatAddressDetail(recipient)}</span>
                {:else}
                  <button
                    class="participant"
                    type="button"
                    title={formatAddressDetail(recipient)}
                    aria-expanded={expandedParticipants.has(ccKey)}
                    on:click={() => toggleParticipant(ccKey)}
                  >
                    {formatAddress(recipient)}
                  </button>
                {/if}
              {:else}
                <span>{formatAddress(recipient)}</span>
              {/if}
              {#if i < message.cc.length - 1}<span class="participant-sep">, </span>{/if}
            {/each}
          </span>
        </div>
      {/if}
      <div class="meta-row">
        <span class="label">Date</span>
        <span class="value">{formatFullDate(message.sentAt ?? message.internalAt)}</span>
      </div>
      {#if message.hasUnsubscribe}
        <div class="meta-row">
          <span class="label">{message.unsubscribed ? 'Unsubscribed' : 'List'}</span>
          <span class="value">
            {#if message.unsubscribed}
              {message.unsubscribedAt ? formatFullDate(message.unsubscribedAt) : 'Yes'}{message.unsubscribe?.oneClick ? ' (one-click)' : ''}{message.unsubscribe?.listId ? ` · ${message.unsubscribe.listId}` : ''}
            {:else}
              Unsubscribe available{message.unsubscribe?.oneClick ? ' (one-click)' : ''}{message.unsubscribe?.listId ? ` · ${message.unsubscribe.listId}` : ''}
            {/if}
          </span>
        </div>
      {/if}
      {#if message.attachments.length > 0}
        <div class="meta-row" style="align-items: flex-start;">
          <span class="label">Files</span>
          <ul class="attachment-list">
            {#each message.attachments as att}
              <li>
                <Icon name="paperclip" />
                <span class="ellipsis">{att.filename || 'attachment'}</span>
                <span class="meta">{att.contentType}{att.contentType && Number(att.size) ? ' · ' : ''}{formatSize(Number(att.size))}</span>
              </li>
            {/each}
          </ul>
        </div>
      {/if}
    </header>

    <div style="margin-top: 1.25rem;">
      {#if viewHtml && hasHtml}
        {#key message.id}
          <SafeHtml html={message.bodyHtml} />
        {/key}
        <p class="help" style="margin-top: 0.5rem;">
          HTML is shown without scripts or remote content (images included).
        </p>
      {:else if hasText}
        <pre class="body-text">{message.bodyText}</pre>
      {:else if hasHtml}
        <SafeHtml html={message.bodyHtml} />
      {:else}
        <p class="muted">This message has no text or HTML body.</p>
      {/if}
    </div>
  </article>
{/if}

<style>
  .move-select { max-width: 220px; }
  /* On wide screens the list is always visible, so the back button is redundant. */
  .mobile-back { display: none; }
  @media (max-width: 900px) {
    .mobile-back { display: inline-flex; }
  }
</style>
