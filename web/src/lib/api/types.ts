// TypeScript shapes matching the proto JSON serialization (camelCase, enums
// as strings, int64 ids as strings). Hand-maintained; see models/mail/v1/*.proto
// for the source of truth. The gateway emits unpopulated fields too, so
// absent timestamps arrive as null and absent strings as "".

export type TlsMode = 'TLS_MODE_UNSPECIFIED' | 'TLS_MODE_TLS' | 'TLS_MODE_STARTTLS' | 'TLS_MODE_NONE';

export type MailUnsubscribeMethod =
  | 'MAIL_UNSUBSCRIBE_METHOD_UNSPECIFIED'
  | 'MAIL_UNSUBSCRIBE_METHOD_ONE_CLICK'
  | 'MAIL_UNSUBSCRIBE_METHOD_HTTP'
  | 'MAIL_UNSUBSCRIBE_METHOD_MAILTO';

export type MailUnsubscribeStatus =
  | 'MAIL_UNSUBSCRIBE_STATUS_UNSPECIFIED'
  | 'MAIL_UNSUBSCRIBE_STATUS_PENDING'
  | 'MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED'
  | 'MAIL_UNSUBSCRIBE_STATUS_FAILED';

export interface MailUnsubscribeInfo {
  // Valid URIs from the List-Unsubscribe header (http, https or mailto).
  uris: string[];
  oneClick: boolean;
  // Normalized List-ID when the message carries one.
  listId: string;
}

// One tracked unsubscribe request, kept as history even if the source message
// or account is deleted.
export interface MailUnsubscribeRecord {
  id: string;
  sourceMessageId: string;
  sourceAccountId: string;
  listId: string;
  senderEmail: string;
  senderName: string;
  subject: string;
  method: MailUnsubscribeMethod;
  target: string;
  status: MailUnsubscribeStatus;
  error: string;
  requestedAt: string;
  completedAt: string | null;
}

export type MailFolderKind =
  | 'MAIL_FOLDER_KIND_UNSPECIFIED'
  | 'MAIL_FOLDER_KIND_INBOX'
  | 'MAIL_FOLDER_KIND_SENT'
  | 'MAIL_FOLDER_KIND_DRAFTS'
  | 'MAIL_FOLDER_KIND_JUNK'
  | 'MAIL_FOLDER_KIND_TRASH'
  | 'MAIL_FOLDER_KIND_ARCHIVE'
  | 'MAIL_FOLDER_KIND_OTHER';

export interface User {
  id: string;
  email: string;
  name: string;
  createdAt: string;
}

// OAuth clients (AI agents) holding tokens against the MCP endpoint.
export interface ConnectedApp {
  clientId: string;
  name: string;
  connectedAt: string;
  lastActiveAt: string;
  active: boolean;
}

// An IMAP account the server syncs mail from. The password is write-only.
export interface MailAccount {
  id: string;
  label: string;
  imapHost: string;
  imapPort: number;
  tlsMode: TlsMode;
  username: string;
  // Effective outgoing (SMTP) settings: stored values with defaults filled in.
  smtpHost: string;
  smtpPort: number;
  smtpTlsMode: TlsMode;
  // Sending identity: From display name and extra addresses (aliases) the
  // account may send from besides its username address.
  displayName: string;
  sendAsAddresses: string[];
  enabled: boolean;
  lastSyncAt: string | null;
  lastError: string;
  syncing: boolean;
  initialSyncDone: boolean;
  createdAt: string;
  // int64 values arrive as strings.
  folderCount: string;
  messageCount: string;
}

export interface MailFolder {
  id: string;
  accountId: string;
  name: string;
  delimiter: string;
  kind: MailFolderKind;
  totalCount: number;
  unreadCount: number;
  lastSyncAt: string | null;
}

export interface MailAddress {
  name: string;
  email: string;
}

export interface MailAttachment {
  filename: string;
  contentType: string;
  size: string;
  contentId: string;
}

// A message as it appears in lists: headers and flags, no body.
export interface MailMessageSummary {
  id: string;
  accountId: string;
  folderId: string;
  messageId: string;
  subject: string;
  from: MailAddress | null;
  to: MailAddress[];
  sentAt: string | null;
  internalAt: string;
  size: string;
  seen: boolean;
  flagged: boolean;
  draft: boolean;
  answered: boolean;
  hasAttachments: boolean;
  preview: string;
  // List-Unsubscribe metadata and whether this message arrived after the user
  // unsubscribed from the same list or sender.
  unsubscribe: MailUnsubscribeInfo | null;
  hasUnsubscribe: boolean;
  afterUnsubscribe: boolean;
  // True when the user has already unsubscribed from this message's list or
  // sender; unsubscribedAt is when that most recent successful request was made.
  unsubscribed: boolean;
  unsubscribedAt: string | null;
}

export interface MailMessage extends MailMessageSummary {
  cc: MailAddress[];
  attachments: MailAttachment[];
  bodyText: string;
  // Only filled when requested with includeHtml. Untrusted content.
  bodyHtml: string;
}

// A CalDAV account the server syncs calendars from. The password is write-only.
export interface CalendarAccount {
  id: string;
  label: string;
  url: string;
  username: string;
  enabled: boolean;
  lastSyncAt: string | null;
  lastError: string;
  syncing: boolean;
  createdAt: string;
  // int64 values arrive as strings.
  calendarCount: string;
  eventCount: string;
}

export interface Calendar {
  id: string;
  accountId: string;
  path: string;
  name: string;
  description: string;
  color: string;
  lastSyncAt: string | null;
}

export interface CalendarEvent {
  id: string;
  calendarId: string;
  accountId: string;
  uid: string;
  summary: string;
  startAt: string;
  endAt: string | null;
  // IANA zone name of DTSTART/DTEND; empty for floating times and all-day events.
  startTimeZone: string;
  endTimeZone: string;
  allDay: boolean;
  location: string;
  description: string;
  recurrenceRule: string;
  ical: string;
  // True when this entry is one instance of a repeating event.
  occurrence: boolean;
  updatedAt: string;
}
