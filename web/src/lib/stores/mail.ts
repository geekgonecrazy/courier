import { writable } from 'svelte/store';
import { mail } from '$lib/api/endpoints';
import { mailAccounts } from '$lib/api/endpoints';
import type { MailAccount, MailFolder } from '$lib/api/types';

// Shared state of the mail view: the accounts, each account's folders with
// their unread counts, and which messages were just marked read (so the list
// and the folder counts update without a round trip).

interface MailState {
  accounts: MailAccount[];
  folders: Record<string, MailFolder[]>;
  loading: boolean;
  loaded: boolean;
  readIds: Record<string, boolean>;
}

const store = writable<MailState>({ accounts: [], folders: {}, loading: false, loaded: false, readIds: {} });

export const mailStore = {
  subscribe: store.subscribe,

  /** Reloads every account and its folders. */
  async refresh(): Promise<void> {
    store.update((s) => ({ ...s, loading: true }));
    try {
      const { accounts = [] } = await mailAccounts.list();
      const folders: Record<string, MailFolder[]> = {};
      await Promise.all(
        accounts.map(async (a) => {
          const r = await mail.folders(a.id);
          folders[a.id] = r.folders ?? [];
        })
      );
      store.update((s) => ({ ...s, accounts, folders, loading: false, loaded: true }));
    } catch (err) {
      store.update((s) => ({ ...s, loading: false, loaded: true }));
      throw err;
    }
  },

  /** Reloads one account's folders (after a sync, for instance). */
  async reloadAccount(accountId: string): Promise<void> {
    const [{ account }, r] = await Promise.all([mailAccounts.get(accountId), mail.folders(accountId)]);
    store.update((s) => ({
      ...s,
      accounts: s.accounts.map((a) => (a.id === account.id ? account : a)),
      folders: { ...s.folders, [accountId]: r.folders ?? [] }
    }));
  },

  /** Records that a message was read: list rows and folder counts follow. */
  markRead(messageId: string, folderId: string): void {
    store.update((s) => {
      const folders = (s.folders[folderId] ?? []).map((f) =>
        f.id === folderId && f.unreadCount > 0 ? { ...f, unreadCount: f.unreadCount - 1 } : f
      );
      return { ...s, readIds: { ...s.readIds, [messageId]: true }, folders: { ...s.folders, [folderId]: folders } };
    });
  },

  /** Records that a message is unread again: list rows and folder counts follow. */
  markUnread(messageId: string, folderId: string): void {
    store.update((s) => {
      const folders = (s.folders[folderId] ?? []).map((f) =>
        f.id === folderId ? { ...f, unreadCount: f.unreadCount + 1 } : f
      );
      const readIds = { ...s.readIds };
      delete readIds[messageId];
      return { ...s, readIds, folders: { ...s.folders, [folderId]: folders } };
    });
  },

  /** Forgets read markers (e.g. after the list was reloaded from the server). */
  clearReadMarkers(): void {
    store.update((s) => ({ ...s, readIds: {} }));
  }
};
