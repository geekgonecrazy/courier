<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/stores';
  import { goto } from '$app/navigation';
  import Icon from '$lib/components/Icon.svelte';
  import { mailStore } from '$lib/stores/mail';
  import { mail, mailAccounts } from '$lib/api/endpoints';
  import NewFolderModal from '$lib/components/NewFolderModal.svelte';
  import ComposeModal from '$lib/components/ComposeModal.svelte';
  import UnsubscribeHistory from '$lib/components/UnsubscribeHistory.svelte';
  import { formatListDate, formatFullDate, formatAddress } from '$lib/util/format';
  import type { MailAccount, MailFolderKind, MailMessageSummary } from '$lib/api/types';

  // Three-pane mail view. The URL is the state: ?account= and &folder= pick
  // the folder shown in the middle pane, &q= turns it into a search, and the
  // child route /mail/[id] fills the reading pane. This layout renders the
  // sidebar and the list; the page renders in the reading pane.

  const PAGE_SIZE = 50;

  let messages: MailMessageSummary[] = [];
  let nextToken = '';
  // Search results page by offset; folder listings by opaque token.
  let nextOffset = 0;
  let listLoading = false;
  let loadingMore = false;
  let listError = '';
  let loadError = '';
  let unreadOnly = false;
  let searchInput = '';
  let composing = false;
  let composeNote = '';
  let syncingId = '';
  let syncNote = '';
  // The account whose "new folder" dialog is open, if any.
  let newFolderAccount: MailAccount | null = null;

  function delimiterOf(accountId: string): string {
    const withDelimiter = ($mailStore.folders[accountId] ?? []).find((f) => f.delimiter !== '');
    return withDelimiter?.delimiter || '/';
  }

  async function folderCreated(accountId: string) {
    newFolderAccount = null;
    await mailStore.reloadAccount(accountId);
  }

  $: accountId = $page.url.searchParams.get('account') ?? '';
  $: folderId = $page.url.searchParams.get('folder') ?? '';
  $: query = $page.url.searchParams.get('q')?.trim() ?? '';
  // ?unsub=1 filters to messages offering an unsubscribe action; ?after=1
  // filters to messages received after an unsubscribe.
  $: unsubscribableOnly = $page.url.searchParams.get('unsub') === '1';
  $: afterUnsubscribeOnly = $page.url.searchParams.get('after') === '1';
  // Without a folder, an active filter still searches (across the account).
  $: searchMode = query !== '' || (!folderId && (unsubscribableOnly || afterUnsubscribeOnly));
  // The reading pane is filled by the child route /mail/[id].
  $: selectedId = typeof $page.params.id === 'string' ? $page.params.id : '';
  // ?sidebar=1 shows only the folder list (the narrow-screen "Folders" button).
  $: sidebarOnly = $page.url.searchParams.has('sidebar');
  // ?view=unsubscribes shows the unsubscribe history inside the mail shell,
  // replacing the message list/reading pane.
  $: historyView = $page.url.searchParams.get('view') === 'unsubscribes';
  $: account = $mailStore.accounts.find((a) => a.id === accountId) ?? null;
  $: folders = accountId ? ($mailStore.folders[accountId] ?? []) : [];
  $: currentFolder = folders.find((f) => f.id === folderId) ?? null;
  // Only enabled accounts can send; the compose form starts from the account
  // of the folder currently open.
  $: sendableAccounts = $mailStore.accounts.filter((a) => a.enabled);

  type FolderIcon = 'inbox' | 'sent' | 'drafts' | 'junk' | 'trash' | 'archive' | 'folder';
  const folderIcons: Record<string, FolderIcon> = {
    MAIL_FOLDER_KIND_INBOX: 'inbox',
    MAIL_FOLDER_KIND_SENT: 'sent',
    MAIL_FOLDER_KIND_DRAFTS: 'drafts',
    MAIL_FOLDER_KIND_JUNK: 'junk',
    MAIL_FOLDER_KIND_TRASH: 'trash',
    MAIL_FOLDER_KIND_ARCHIVE: 'archive'
  };
  const folderIcon = (kind: MailFolderKind): FolderIcon => folderIcons[kind] ?? 'folder';

  onMount(() => {
    void loadAll();
    // While a sync runs, folder counts and the account's status keep changing.
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible' && $mailStore.accounts.some((a) => a.syncing)) {
        void mailStore.refresh().catch(() => {});
      }
    }, 3000);
    return () => clearInterval(timer);
  });

  async function loadAll() {
    loadError = '';
    try {
      await mailStore.refresh();
    } catch {
      loadError = 'Could not load your mail accounts.';
    }
  }

  // Default selection: the first account's inbox (not while viewing the
  // unsubscribe history inside the mail shell).
  let autoSelected = false;
  $: if ($mailStore.loaded && !autoSelected && !accountId && !sidebarOnly && !historyView && $mailStore.accounts.length > 0) {
    autoSelected = true;
    selectAccount($mailStore.accounts[0].id);
  }

  function inboxOf(id: string) {
    const list = $mailStore.folders[id] ?? [];
    return list.find((f) => f.kind === 'MAIL_FOLDER_KIND_INBOX') ?? list[0];
  }

  function selectAccount(id: string) {
    const inbox = inboxOf(id);
    goto(`/mail?account=${id}${inbox ? `&folder=${inbox.id}` : ''}`);
  }

  function showSidebar() {
    goto('/mail?sidebar=1');
  }

  // The list follows the URL (folder, search terms, unread and unsubscribe
  // filters).
  let listKey = '';
  $: if ($mailStore.loaded || accountId) {
    const key = historyView
      ? 'history'
      : `${accountId}|${folderId}|${query}|${unreadOnly}|${unsubscribableOnly}|${afterUnsubscribeOnly}`;
    if (key !== listKey) {
      listKey = key;
      if (!historyView) void loadList(key);
    }
  }

  async function loadList(key: string) {
    listLoading = true;
    listError = '';
    nextToken = '';
    nextOffset = 0;
    messages = [];
    try {
      let result: { messages?: MailMessageSummary[]; nextPageToken?: string; nextOffset?: number };
      if (searchMode) {
        result = await mail.search({
          query,
          accountId: accountId || undefined,
          limit: PAGE_SIZE,
          offset: 0,
          unsubscribableOnly,
          afterUnsubscribeOnly
        });
      } else if (folderId) {
        result = await mail.list({
          folderId,
          unreadOnly,
          unsubscribableOnly,
          afterUnsubscribeOnly,
          pageSize: PAGE_SIZE
        });
      } else {
        result = {};
      }
      if (key !== listKey) return; // a newer selection superseded this one
      messages = result.messages ?? [];
      nextToken = result.nextPageToken ?? '';
      nextOffset = result.nextOffset ?? 0;
      mailStore.clearReadMarkers();
    } catch (err) {
      if (key !== listKey) return;
      listError = err instanceof Error ? err.message : 'Could not load messages.';
    } finally {
      if (key === listKey) listLoading = false;
    }
  }

  async function loadMore() {
    if (loadingMore) return;
    if (searchMode) {
      if (!nextOffset) return;
      loadingMore = true;
      try {
        const result = await mail.search({
          query,
          accountId: accountId || undefined,
          limit: PAGE_SIZE,
          offset: nextOffset,
          unsubscribableOnly,
          afterUnsubscribeOnly
        });
        messages = [...messages, ...(result.messages ?? [])];
        nextOffset = result.nextOffset ?? 0;
      } catch {
        listError = 'Could not load more messages.';
      } finally {
        loadingMore = false;
      }
      return;
    }
    if (!nextToken || !folderId) return;
    loadingMore = true;
    try {
      const result = await mail.list({
        folderId,
        unreadOnly,
        unsubscribableOnly,
        afterUnsubscribeOnly,
        pageSize: PAGE_SIZE,
        pageToken: nextToken
      });
      messages = [...messages, ...(result.messages ?? [])];
      nextToken = result.nextPageToken ?? '';
    } catch {
      listError = 'Could not load more messages.';
    } finally {
      loadingMore = false;
    }
  }

  // The current list context (account, folder, unsubscribe filters) as URL
  // params, so search and message links keep it.
  function currentParams(): URLSearchParams {
    const params = new URLSearchParams();
    if (accountId) params.set('account', accountId);
    if (folderId) params.set('folder', folderId);
    if (unsubscribableOnly) params.set('unsub', '1');
    if (afterUnsubscribeOnly) params.set('after', '1');
    return params;
  }

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  function onSearchInput() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      const q = searchInput.trim();
      const params = currentParams();
      if (q) params.set('q', q);
      goto(`/mail?${params.toString()}`, { replaceState: true, keepFocus: true, noScroll: true });
    }, 300);
  }

  function clearSearch() {
    searchInput = '';
    goto(`/mail?${currentParams().toString()}`);
  }

  function toggleListFilter(name: 'unsub' | 'after') {
    const params = new URLSearchParams($page.url.searchParams);
    if (params.get(name) === '1') params.delete(name);
    else params.set(name, '1');
    goto(`/mail?${params.toString()}`, { replaceState: true, keepFocus: true, noScroll: true });
  }

  function clearListFilters() {
    const params = currentParams();
    params.delete('unsub');
    params.delete('after');
    goto(`/mail?${params.toString()}`, { replaceState: true, keepFocus: true, noScroll: true });
  }

  // Keep the input in step with the URL (back button, cleared search).
  let lastQuery = '';
  $: if (query !== lastQuery) {
    lastQuery = query;
    searchInput = query;
  }

  // Change a message's read state from the list without opening it (opening
  // a message marks it read).
  async function toggleRead(m: MailMessageSummary) {
    const unreadNow = !m.seen && !$mailStore.readIds[m.id];
    try {
      if (unreadNow) {
        await mail.markRead(m.id);
        mailStore.markRead(m.id, m.folderId);
        messages = messages.map((x) => (x.id === m.id ? { ...x, seen: true } : x));
        if (unreadOnly) messages = messages.filter((x) => x.id !== m.id);
      } else {
        await mail.markUnread(m.id);
        mailStore.markUnread(m.id, m.folderId);
        messages = messages.map((x) => (x.id === m.id ? { ...x, seen: false } : x));
      }
    } catch (err) {
      syncNote = err instanceof Error ? err.message : 'Could not change the read state.';
    }
  }

  // Delete from the list: the message is moved to the account's Trash
  // folder on the mail server.
  async function deleteMessage(m: MailMessageSummary) {
    try {
      await mail.remove(m.id);
      messages = messages.filter((x) => x.id !== m.id);
      await mailStore.reloadAccount(m.accountId);
    } catch (err) {
      syncNote = err instanceof Error ? err.message : 'Could not delete the message.';
    }
  }

  function onComposeSent(sentFrom: string) {
    composing = false;
    composeNote = 'Message sent.';
    // Providers that save the sent message (or the server's own copy in
    // Sent) show up after a sync pass; refresh the account in the
    // background right away.
    void mailAccounts
      .sync(sentFrom)
      .then(() => mailStore.reloadAccount(sentFrom))
      .catch(() => {});
  }

  async function syncAccount(id: string) {
    syncingId = id;
    syncNote = '';
    try {
      await mailAccounts.sync(id);
      await mailStore.reloadAccount(id);
      await loadList(listKey);
    } catch (err) {
      syncNote = err instanceof Error ? err.message : 'Sync failed.';
    } finally {
      syncingId = '';
    }
  }

  function hrefFor(m: MailMessageSummary) {
    const params = currentParams();
    if (query) params.set('q', query);
    const qs = params.toString();
    return `/mail/${m.id}${qs ? `?${qs}` : ''}`;
  }

  // A folder in another account keeps that account's context.
  function selectAccountOrFolder(acctId: string, folder: { id: string }) {
    goto(`/mail?account=${acctId}&folder=${folder.id}`);
  }

  // Narrow screens show one pane at a time: the folder list, the message
  // list, the reading pane, or the in-mail unsubscribe history.
  $: shellClass = historyView
    ? 'history-view show-history'
    : selectedId
      ? 'show-read'
      : sidebarOnly
        ? 'show-sidebar'
        : folderId || query || unsubscribableOnly || afterUnsubscribeOnly
          ? 'show-list'
          : 'show-sidebar';
</script>

<div class="mail-shell {shellClass}">
  <!-- Folders -->
  <aside class="mail-pane sidebar">
    <a
      href="/mail?view=unsubscribes"
      class="folder-link history-link"
      class:active={historyView}
      aria-current={historyView ? 'page' : undefined}
      on:click|preventDefault={() => goto('/mail?view=unsubscribes')}
    >
      <Icon name="unsubscribe" />
      <span class="name">Unsubscribes</span>
      <span class="history-hint">history</span>
    </a>
    {#if loadError}
      <p class="error">{loadError}</p>
    {/if}

    {#if !$mailStore.loaded && $mailStore.loading}
      <p class="muted" style="padding: 0.6rem;">Loading…</p>
    {:else if $mailStore.accounts.length === 0}
      <div class="empty-state" style="padding: 1rem 0.5rem;">
        <p>No mail accounts yet.</p>
        <a href="/accounts" class="btn compact">Add an account</a>
      </div>
    {/if}

    {#each $mailStore.accounts as acct (acct.id)}
      <div class="account-group">
        <div class="account-title">
          <span
            class="status-dot"
            class:ok={acct.lastError === '' && acct.lastSyncAt}
            class:error={acct.lastError !== ''}
            class:syncing={acct.syncing}
            title={acct.lastError || (acct.lastSyncAt ? `Last sync ${new Date(acct.lastSyncAt).toLocaleString()}` : 'Not synced yet')}
          ></span>
          <span class="ellipsis grow">{acct.label}</span>
          <button
            class="btn icon ghost compact"
            title="New folder"
            aria-label={`New folder in ${acct.label}`}
            disabled={newFolderAccount !== null}
            on:click={() => (newFolderAccount = acct)}
          >
            <Icon name="plus" size={15} />
          </button>
          <button
            class="btn icon ghost compact"
            title={acct.lastError || 'Sync now'}
            aria-label={`Sync ${acct.label}`}
            disabled={syncingId === acct.id}
            on:click={() => syncAccount(acct.id)}
          >
            <Icon name="refresh" size={15} cls={syncingId === acct.id ? 'spin' : ''} />
          </button>
        </div>
        {#if acct.lastError}
          <div class="help" style="padding: 0 0.6rem 0.4rem; color: var(--bad);" title={acct.lastError}>
            Sync failed. <a href="/accounts" style="color: inherit; text-decoration: underline;">Fix account</a>
          </div>
        {/if}
        {#each $mailStore.folders[acct.id] ?? [] as folder (folder.id)}
          <a
            href="/mail?account={acct.id}&folder={folder.id}"
            class="folder-link"
            class:active={acct.id === accountId && folder.id === folderId && !query}
            on:click|preventDefault={() => selectAccountOrFolder(acct.id, folder)}
          >
            <Icon name={folderIcon(folder.kind)} />
            <span class="name">{folder.name}</span>
            {#if folder.unreadCount > 0}
              <span class="unread-pill">{folder.unreadCount}</span>
            {:else if folder.totalCount > 0}
              <span class="unread-pill zero">{folder.totalCount}</span>
            {/if}
          </a>
        {/each}
        {#if acct.initialSyncDone === false && acct.syncing}
          <div class="help" style="padding: 0.2rem 0.75rem;">Fetching your mail…</div>
        {/if}
      </div>
    {/each}
    {#if syncNote}
      <p class="error" style="margin: 0.5rem 0.5rem 0;">{syncNote}</p>
    {/if}
  </aside>

  {#if historyView}
    <section class="mail-pane history">
      <div class="list-toolbar">
        <div class="title-row">
          <button class="btn icon ghost compact mobile-only" on:click={showSidebar} aria-label="Folders" title="Folders">
            <Icon name="folder" size={18} />
          </button>
          <h2 class="grow ellipsis" style="margin: 0; color: var(--text); font-size: 1rem;">Unsubscribes</h2>
        </div>
      </div>
      <UnsubscribeHistory />
    </section>
  {:else}
  <!-- Message list -->
  <section class="mail-pane list">
    <div class="list-toolbar">
      <div class="title-row">
        <button class="btn icon ghost compact mobile-only" on:click={showSidebar} aria-label="Folders" title="Folders">
          <Icon name="folder" size={18} />
        </button>
        <h2 class="grow ellipsis">
          {#if query}
            Search: “{query}”
          {:else if currentFolder}
            {currentFolder.name}
          {:else if account}
            {account.label}
          {:else}
            Mail
          {/if}
        </h2>
        <button class="btn compact ghost" on:click={() => { composing = true; composeNote = ''; }} title="Compose">
          <Icon name="sent" size={16} /> Compose
        </button>
      </div>
      <div class="row tight">
        <div class="grow" style="position: relative;">
          <input
            class="compact"
            type="search"
            placeholder="Search mail"
            bind:value={searchInput}
            on:input={onSearchInput}
            aria-label="Search mail"
          />
        </div>
        {#if folderId && !query}
          <button
            class="btn compact"
            class:primary={unreadOnly}
            on:click={() => (unreadOnly = !unreadOnly)}
            title="Show unread messages only"
            aria-pressed={unreadOnly}
          >
            Unread
          </button>
        {/if}
      </div>
      <div class="row tight" style="flex-wrap: wrap;">
        <button
          class="btn compact"
          class:primary={unsubscribableOnly}
          on:click={() => toggleListFilter('unsub')}
          title="Only messages that offer an unsubscribe action"
          aria-pressed={unsubscribableOnly}
        >
          <Icon name="unsubscribe" size={14} /> Unsubscribable
        </button>
        <button
          class="btn compact"
          class:primary={afterUnsubscribeOnly}
          on:click={() => toggleListFilter('after')}
          title="Only messages received after you unsubscribed"
          aria-pressed={afterUnsubscribeOnly}
        >
          <Icon name="alert" size={14} /> After unsubscribe
        </button>
      </div>
      {#if composeNote}
        <div class="notice">{composeNote}</div>
      {/if}
    </div>

    {#if listLoading}
      <p class="muted" style="padding: 1rem;">Loading…</p>
    {:else if listError}
      <p class="error" style="margin: 1rem;">{listError}</p>
    {:else if !accountId}
      <div class="empty-state">
        <h2>Select an account</h2>
        <p>Pick a folder on the left to read its mail.</p>
      </div>
    {:else if !query && !folderId}
      <div class="empty-state">
        <h2>Select a folder</h2>
        <p>Pick a folder on the left to read its mail.</p>
      </div>
    {:else if messages.length === 0}
      <div class="empty-state">
        <h2>{query || unsubscribableOnly || afterUnsubscribeOnly ? 'No matches' : unreadOnly ? 'Nothing unread' : 'No messages'}</h2>
        <p>
          {query
            ? 'Try different words.'
            : unsubscribableOnly
              ? 'No messages in this view offer an unsubscribe action.'
              : afterUnsubscribeOnly
                ? 'No messages have arrived after an unsubscribe here.'
                : account && !account.initialSyncDone
                  ? 'The first sync is still downloading your mail.'
                  : 'This folder is empty.'}
        </p>
        {#if query}
          <button class="ghost" on:click={clearSearch}>Clear search</button>
        {/if}
        {#if unsubscribableOnly || afterUnsubscribeOnly}
          <button class="ghost" on:click={clearListFilters}>Clear filters</button>
        {/if}
      </div>
    {:else}
      {#each messages as m (m.id)}
        {@const read = m.seen || $mailStore.readIds[m.id]}
        <div
          class="message-row"
          class:unread={!read}
          class:active={m.id === selectedId}
          class:after-unsubscribe={m.afterUnsubscribe}
        >
          <!-- The link covers the row; the toggle sits beside it so a click
               on it never opens the message. -->
          <a class="message-link" href={hrefFor(m)}>
          <div class="top">
            <span class="sender">{formatAddress(m.from)}</span>
            <span class="flags">
              {#if m.hasUnsubscribe}
                {#if m.unsubscribed}
                  <span class="unsub-icon done" title={`Unsubscribed ${m.unsubscribedAt ? formatListDate(m.unsubscribedAt) : ''}`}><Icon name="check" /></span>
                {:else}
                  <span class="unsub-icon" title="Offers an unsubscribe action"><Icon name="unsubscribe" /></span>
                {/if}
              {/if}
              {#if m.hasAttachments}<Icon name="paperclip" />{/if}
              {#if m.flagged}<span class="flagged"><Icon name="star" /></span>{/if}
              <span class="date">{formatListDate(m.internalAt)}</span>
            </span>
          </div>
          <div class="subject-row">
            <span class="subject">{m.subject || '(no subject)'}</span>
            {#if m.hasUnsubscribe && m.unsubscribed}
              <span class="unsubscribed-badge" title={`Unsubscribed ${formatFullDate(m.unsubscribedAt)}`}>
                <Icon name="check" size={11} />
                Unsubscribed{m.unsubscribedAt ? ` ${formatListDate(m.unsubscribedAt)}` : ''}
              </span>
            {/if}
            {#if m.afterUnsubscribe}
              <span class="after-unsubscribe-badge" title="Received after you unsubscribed from this sender or list">
                <Icon name="alert" size={12} /> After unsubscribe
              </span>
            {/if}
          </div>
          {#if m.preview}<div class="preview ellipsis">{m.preview}</div>{/if}
          </a>
          <button
            class="row-action"
            title={read ? 'Mark as unread' : 'Mark as read'}
            aria-label={`${read ? 'Mark as unread' : 'Mark as read'}: ${m.subject || '(no subject)'}`}
            on:click={() => toggleRead(m)}
          >
            <Icon name={read ? 'mail' : 'check'} size={15} />
          </button>
          <button
            class="row-action delete"
            title="Delete"
            aria-label={`Delete: ${m.subject || '(no subject)'}`}
            on:click={() => deleteMessage(m)}
          >
            <Icon name="trash" size={15} />
          </button>
        </div>
      {/each}
      {#if nextToken || nextOffset}
        <div style="padding: 0.75rem; text-align: center;">
          <button class="ghost compact" on:click={loadMore} disabled={loadingMore}>
            {loadingMore ? 'Loading…' : 'Load more'}
          </button>
        </div>
      {/if}
    {/if}
  </section>

  <!-- Reading pane: the child page -->
  <section class="mail-pane read">
    <slot />
  </section>
  {/if}

  {#if newFolderAccount}
    <NewFolderModal
      account={newFolderAccount}
      delimiter={delimiterOf(newFolderAccount.id)}
      on:saved={() => folderCreated(newFolderAccount?.id ?? '')}
      on:cancel={() => (newFolderAccount = null)}
    />
  {/if}

  {#if composing}
    <ComposeModal
      accounts={sendableAccounts}
      defaultAccountId={accountId}
      on:sent={(e) => onComposeSent(e.detail)}
      on:cancel={() => (composing = false)}
    />
  {/if}
</div>

<style>
  .history-link {
    margin-bottom: 0.45rem;
    border: 1px solid var(--hairline);
    background: var(--bg-elevated);
  }
  .history-link .history-hint {
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: var(--dim);
  }
</style>
