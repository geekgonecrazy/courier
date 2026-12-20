import { api } from './client';
import type {
  Calendar,
  CalendarAccount,
  CalendarEvent,
  ConnectedApp,
  MailAccount,
  MailFolder,
  MailMessage,
  MailMessageSummary,
  MailUnsubscribeRecord,
  TlsMode,
  User
} from './types';

// --- Auth ---

export const auth = {
  register: (email: string, password: string, name: string) =>
    api<{ user: User }>('/v1/auth/register', { method: 'POST', body: { email, password, name } }),
  login: (email: string, password: string, rememberMe: boolean) =>
    api<{ user: User }>('/v1/auth/login', {
      method: 'POST',
      body: { email, password, rememberMe },
      skipAuthRefresh: true
    }),
  logout: () => api<{}>('/v1/auth/logout', { method: 'POST', body: {} }),
  me: () => api<{ user: User }>('/v1/auth/me', { skipAuthRefresh: false }),
  connectedApps: () => api<{ apps?: ConnectedApp[] }>('/v1/auth/connected-apps'),
  revokeApp: (clientId: string) =>
    api<{}>(`/v1/auth/connected-apps/${encodeURIComponent(clientId)}:revoke`, { method: 'POST', body: { clientId } }),
  updateMe: (name: string, email: string) =>
    api<{ user: User }>('/v1/auth/me', { method: 'PUT', body: { name, email } }),
  changePassword: (currentPassword: string, newPassword: string) =>
    api<{}>('/v1/auth/password:change', { method: 'POST', body: { currentPassword, newPassword } }),
  revokeAllSessions: () => api<{}>('/v1/auth/sessions:revoke-all', { method: 'POST', body: {} })
};

// --- Mail accounts ---

export interface MailAccountInput {
  label: string;
  imapHost: string;
  imapPort: number;
  tlsMode: TlsMode;
  username: string;
  // Outgoing mail (SMTP); empty host / 0 port picks defaults from the IMAP host.
  smtpHost: string;
  smtpPort: number;
  smtpTlsMode: TlsMode;
  // Sending identity: From display name and extra send-as addresses.
  displayName: string;
  sendAsAddresses: string[];
  // Sent once over the configured connection; the server encrypts it
  // immediately and never returns it. Empty on update = keep the stored one.
  password: string;
  disabled: boolean;
}

export const mailAccounts = {
  list: () => api<{ accounts?: MailAccount[] }>('/v1/mail/accounts'),
  get: (id: string) => api<{ account: MailAccount }>(`/v1/mail/accounts/${id}`),
  create: (a: MailAccountInput) => api<{ account: MailAccount }>('/v1/mail/accounts', { method: 'POST', body: a }),
  update: (id: string, a: MailAccountInput) =>
    api<{ account: MailAccount }>(`/v1/mail/accounts/${id}`, { method: 'PUT', body: { id, ...a } }),
  remove: (id: string) => api<{}>(`/v1/mail/accounts/${id}`, { method: 'DELETE' }),
  test: (id: string) =>
    api<{ ok: boolean; error: string; folderCount: number; capabilities?: string[] }>(
      `/v1/mail/accounts/${id}:test`,
      { method: 'POST', body: {} }
    ),
  sync: (id: string) => api<{ account: MailAccount }>(`/v1/mail/accounts/${id}:sync`, { method: 'POST', body: {} })
};

// --- Mail folders and messages ---

export const mail = {
  folders: (accountId: string) =>
    api<{ folders?: MailFolder[] }>(`/v1/mail/accounts/${accountId}/folders`),

  list: (params: {
    folderId: string;
    unreadOnly?: boolean;
    unsubscribableOnly?: boolean;
    afterUnsubscribeOnly?: boolean;
    pageSize?: number;
    pageToken?: string;
  }) => {
    const q = new URLSearchParams();
    if (params.unreadOnly) q.set('unreadOnly', 'true');
    if (params.unsubscribableOnly) q.set('unsubscribableOnly', 'true');
    if (params.afterUnsubscribeOnly) q.set('afterUnsubscribeOnly', 'true');
    if (params.pageSize !== undefined) q.set('pageSize', String(params.pageSize));
    if (params.pageToken) q.set('pageToken', params.pageToken);
    const qs = q.toString();
    return api<{ messages?: MailMessageSummary[]; nextPageToken?: string }>(
      `/v1/mail/folders/${params.folderId}/messages${qs ? `?${qs}` : ''}`
    );
  },

  get: (id: string, includeHtml = false) =>
    api<{ message: MailMessage }>(`/v1/mail/messages/${id}${includeHtml ? '?includeHtml=true' : ''}`),

  markRead: (id: string) =>
    api<{ message: MailMessageSummary }>(`/v1/mail/messages/${id}:mark-read`, { method: 'POST', body: {} }),

  markUnread: (id: string) =>
    api<{ message: MailMessageSummary }>(`/v1/mail/messages/${id}:mark-unread`, { method: 'POST', body: {} }),

  // Deletes a message by moving it to the account's Trash folder on the
  // mail server. Not available over MCP.
  remove: (id: string) => api<{}>(`/v1/mail/messages/${id}`, { method: 'DELETE' }),

  move: (id: string, destinationFolderId: string) =>
    api<{ message: MailMessageSummary }>(`/v1/mail/messages/${id}:move`, {
      method: 'POST',
      body: { destinationFolderId }
    }),

  createFolder: (accountId: string, name: string) =>
    api<{ folder: MailFolder }>('/v1/mail/folders', { method: 'POST', body: { accountId, name } }),

  // Send an email from one of the connected accounts (web UI only; sending
  // is not an MCP tool).
  send: (input: {
    accountId: string;
    fromAddress?: string;
    to: string[];
    cc?: string[];
    bcc?: string[];
    subject: string;
    body: string;
    attachments?: { filename: string; contentType: string; content: string }[];
  }) => api<{}>('/v1/mail/send', { method: 'POST', body: input }),

  search: (params: {
    query?: string;
    accountId?: string;
    limit?: number;
    offset?: number;
    unsubscribableOnly?: boolean;
    afterUnsubscribeOnly?: boolean;
  }) => {
    const q = new URLSearchParams();
    if (params.query) q.set('query', params.query);
    if (params.accountId) q.set('accountId', params.accountId);
    if (params.limit !== undefined) q.set('limit', String(params.limit));
    if (params.offset !== undefined) q.set('offset', String(params.offset));
    if (params.unsubscribableOnly) q.set('unsubscribableOnly', 'true');
    if (params.afterUnsubscribeOnly) q.set('afterUnsubscribeOnly', 'true');
    return api<{ messages?: MailMessageSummary[]; nextOffset?: number }>(
      `/v1/mail/messages:search?${q.toString()}`
    );
  },

  // Carry out the List-Unsubscribe action on a message (web UI only).
  unsubscribe: (id: string) =>
    api<{ unsubscribe: MailUnsubscribeRecord; message?: MailMessageSummary }>(
      `/v1/mail/messages/${id}:unsubscribe`,
      { method: 'POST', body: {} }
    ),

  // All tracked unsubscribe requests, including failed ones.
  unsubscribes: () => api<{ unsubscribes?: MailUnsubscribeRecord[] }>('/v1/mail/unsubscribes')
};

// --- Calendar accounts ---

export interface CalendarAccountInput {
  label: string;
  url: string;
  username: string;
  password: string;
  disabled: boolean;
}

export const calendarAccounts = {
  list: () => api<{ accounts?: CalendarAccount[] }>('/v1/calendar/accounts'),
  create: (a: CalendarAccountInput) =>
    api<{ account: CalendarAccount }>('/v1/calendar/accounts', { method: 'POST', body: a }),
  update: (id: string, a: CalendarAccountInput) =>
    api<{ account: CalendarAccount }>(`/v1/calendar/accounts/${id}`, { method: 'PUT', body: { id, ...a } }),
  remove: (id: string) => api<{}>(`/v1/calendar/accounts/${id}`, { method: 'DELETE' }),
  sync: (id: string) =>
    api<{ account: CalendarAccount }>(`/v1/calendar/accounts/${id}:sync`, { method: 'POST', body: {} })
};

export const calendar = {
  calendars: (accountId: string) =>
    api<{ calendars?: Calendar[] }>(`/v1/calendar/accounts/${accountId}/calendars`),
  events: (calendarId: string, from: string, to: string) => {
    const q = new URLSearchParams({ from, to });
    return api<{ events?: CalendarEvent[] }>(`/v1/calendar/calendars/${calendarId}/events?${q.toString()}`);
  },
  event: (id: string) => api<{ event: CalendarEvent }>(`/v1/calendar/events/${id}`)
};
