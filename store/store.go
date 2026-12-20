// Package store defines the storage interface used by controllers.
//
// The shape is store.Users().Get(ctx, id), one sub-store per domain. The
// concrete SQLite implementation lives in store/sqlite. All methods take
// context and explicit user_id where ownership matters; the controllers
// pull user_id from the request context (set by auth middleware).
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("conflict")
	ErrForbidden = errors.New("forbidden")
)

// Store is the top-level handle. Sub-stores share the same DB connection.
type Store interface {
	Users() UserStore
	RefreshTokens() RefreshTokenStore
	OAuthClients() OAuthClientStore
	OAuthCodes() OAuthCodeStore
	MailAccounts() MailAccountStore
	MailFolders() MailFolderStore
	MailMessages() MailMessageStore
	MailUnsubscribes() MailUnsubscribeStore
	CalendarAccounts() CalendarAccountStore
	Calendars() CalendarStore
	CalendarEvents() CalendarEventStore
	Google() GoogleStore
	Close() error
}

// --- Auth types ---

// AuthType is how an account signs in to its server: with a password, or
// with tokens kept fresh by "Sign in with Google" (core/google).
type AuthType int32

const (
	// AuthTypePassword is the classic login: username and password,
	// basic auth for IMAP and CalDAV.
	AuthTypePassword AuthType = 0
	// AuthTypeGoogle is a Gmail or Google Calendar account connected by
	// "Sign in with Google": SASL XOAUTH2 for mail, a bearer token for
	// CalDAV.
	AuthTypeGoogle AuthType = 1
)

// IsGoogle reports whether the account authenticates with an access token
// from the Google token source (account.PasswordEnc is then its encrypted
// refresh token) instead of a password.
func (t AuthType) IsGoogle() bool { return t == AuthTypeGoogle }

// --- Users ---

type User struct {
	ID           int64
	Email        string
	PasswordHash string
	Name         string
	CreatedAt    time.Time
}

type UserStore interface {
	Create(ctx context.Context, email, passwordHash, name string) (*User, error)
	GetByID(ctx context.Context, id int64) (*User, error)
	GetByEmail(ctx context.Context, email string) (*User, error)
	// Update changes profile fields. Email uniqueness is enforced
	// (case-insensitive); ErrConflict when taken.
	Update(ctx context.Context, id int64, email, name string) (*User, error)
	// UpdatePassword replaces the password hash (auth flow verifies the
	// current password first).
	UpdatePassword(ctx context.Context, id int64, passwordHash string) error
}

// --- Refresh tokens ---

type RefreshToken struct {
	ID        int64
	UserID    int64
	TokenHash string
	FamilyID  string
	ExpiresAt time.Time
	CreatedAt time.Time
	RevokedAt *time.Time
	UserAgent string
	// OAuth-issued tokens carry the DCR client_id ("" = browser session),
	// the granted scope, and the last rotation time (for "last active" UI).
	ClientID   string
	Scope      string
	LastUsedAt *time.Time
}

type RefreshTokenStore interface {
	Create(ctx context.Context, t *RefreshToken) (int64, error)
	GetByHash(ctx context.Context, tokenHash string) (*RefreshToken, error)
	Revoke(ctx context.Context, id int64, at time.Time) error
	RevokeFamily(ctx context.Context, familyID string, at time.Time) error
	// RevokeByClient revokes every token family granted to an OAuth client.
	RevokeByClient(ctx context.Context, clientID string, at time.Time) error
	// RevokeAllForUser revokes every refresh token (browser sessions and
	// OAuth clients alike) — "sign out everywhere".
	RevokeAllForUser(ctx context.Context, userID int64, at time.Time) error
	// TouchLastUsed updates the rotation timestamp shown in the UI.
	TouchLastUsed(ctx context.Context, id int64, at time.Time) error
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
	// ClientSummaries aggregates a user's OAuth clients (connected apps) with
	// their activity state, for the management UI.
	ClientSummaries(ctx context.Context, userID int64) ([]*ConnectedAppSummary, error)
	// HasClient reports whether the user holds any token issued to clientID —
	// the ownership check for revocation calls.
	HasClient(ctx context.Context, userID int64, clientID string) (bool, error)
}

// ConnectedAppSummary is one OAuth client's aggregated token state.
type ConnectedAppSummary struct {
	ClientID     string
	Name         string
	ConnectedAt  time.Time
	LastActiveAt time.Time
	Active       bool
}

// --- OAuth ---

type OAuthClient struct {
	ClientID     string
	Name         string
	RedirectURIs []string // exact-match list
	CreatedAt    time.Time
}

type OAuthClientStore interface {
	Create(ctx context.Context, c *OAuthClient) error
	Get(ctx context.Context, clientID string) (*OAuthClient, error)
	List(ctx context.Context) ([]*OAuthClient, error)
	Delete(ctx context.Context, clientID string) error
}

type OAuthCode struct {
	CodeHash        string
	UserID          int64
	ClientID        string
	RedirectURI     string
	Scope           string
	CodeChallenge   string
	ChallengeMethod string
	ExpiresAt       time.Time
	ConsumedAt      *time.Time
	CreatedAt       time.Time
}

type OAuthCodeStore interface {
	Create(ctx context.Context, c *OAuthCode) error
	// Consume atomically fetches and marks the code used; returns
	// ErrNotFound if unknown, already consumed, or expired.
	Consume(ctx context.Context, codeHash string, at time.Time) (*OAuthCode, error)
}

// --- Mail accounts ---

// MailAccount is an IMAP account. PasswordEnc is ciphertext (core/secret);
// it is loaded only by the code that needs to connect.
type MailAccount struct {
	ID          int64
	UserID      int64
	Label       string
	Host        string
	Port        int32
	TLSMode     int32 // mirrors courierv1.TlsMode
	Username    string
	PasswordEnc string
	// Email, AuthType and GoogleLink describe how the account signs in.
	// A Google account carries the Google address here, is AuthTypeGoogle,
	// and shares its GoogleLink with the calendar account connected by the
	// same sign-in.
	Email      string
	AuthType   AuthType
	GoogleLink string
	// SMTP settings for sending mail (web UI). Empty host, zero port or
	// unspecified TLS mode (0) means "derive from Host"; see
	// core/mailsend.ResolveSettings.
	SMTPHost    string
	SMTPPort    int32
	SMTPTLSMode int32
	// DisplayName is the From header's sender name when sending from this
	// account. SendAsAddresses are extra addresses the account may send
	// from besides its own address (the username).
	DisplayName     string
	SendAsAddresses []string
	Enabled         bool
	InitialSyncDone bool
	Syncing         bool
	LastSyncAt      *time.Time
	LastError       string
	CreatedAt       time.Time
	// FolderCount and MessageCount are how much of the account is stored
	// right now; they grow while a sync runs.
	FolderCount  int64
	MessageCount int64
}

// MailAccountPatch holds the editable settings of an account. PasswordEnc is
// only applied when ReplacePassword is true.
type MailAccountPatch struct {
	Label           string
	Host            string
	Port            int32
	TLSMode         int32
	Username        string
	SMTPHost        string
	SMTPPort        int32
	SMTPTLSMode     int32
	DisplayName     string
	SendAsAddresses []string
	Enabled         bool
	PasswordEnc     string
}

type MailAccountStore interface {
	List(ctx context.Context, userID int64) ([]*MailAccount, error)
	// ListEnabled returns every enabled account of every user, for the
	// background sync scheduler.
	ListEnabled(ctx context.Context) ([]*MailAccount, error)
	Get(ctx context.Context, userID, id int64) (*MailAccount, error)
	// GetForSync loads an account by id without an ownership check. Only the
	// sync engine uses this, with ids that come from the store itself.
	GetForSync(ctx context.Context, id int64) (*MailAccount, error)
	Create(ctx context.Context, a *MailAccount) (int64, error)
	// Update replaces the connection settings. A non-empty PasswordEnc
	// replaces the stored password; empty keeps it.
	Update(ctx context.Context, userID, id int64, p MailAccountPatch) error
	Delete(ctx context.Context, userID, id int64) error
	// RecordSync stores the outcome of a sync attempt and clears the
	// in-progress flag.
	RecordSync(ctx context.Context, id int64, at time.Time, errMsg string, initialDone bool) error
	// SetSyncing marks whether a sync pass is running.
	SetSyncing(ctx context.Context, id int64, syncing bool) error
}

// --- Mail folders ---

type MailFolder struct {
	ID            int64
	AccountID     int64
	UserID        int64
	Name          string
	Delimiter     string
	Kind          int32 // mirrors courierv1.MailFolderKind
	Present       bool
	UIDValidity   uint32
	HighestUID    uint32 // highest UID fetched (new messages have UIDs above it)
	HighestModSeq uint64 // CONDSTORE bookkeeping; 0 when unsupported
	BackfillDone  bool   // every message on the server has been fetched
	LastSyncAt    *time.Time
	CreatedAt     time.Time
	// Filled by List, not stored:
	TotalCount  int32
	UnreadCount int32
}

// FolderSpec is one folder as reported by the IMAP server.
type FolderSpec struct {
	Name      string
	Delimiter string
	Kind      int32
}

type MailFolderStore interface {
	// List returns the account's present folders with message counts.
	List(ctx context.Context, userID, accountID int64) ([]*MailFolder, error)
	// ListForSync returns present folders without an ownership check.
	ListForSync(ctx context.Context, accountID int64) ([]*MailFolder, error)
	Get(ctx context.Context, userID, id int64) (*MailFolder, error)
	// GetForSync loads a folder by id without an ownership check.
	GetForSync(ctx context.Context, id int64) (*MailFolder, error)
	// SyncList makes the account's folder rows match the server's LIST
	// result: new folders are inserted, known ones updated (and marked
	// present), missing ones marked absent. Returns the present folders.
	SyncList(ctx context.Context, accountID int64, specs []FolderSpec) ([]*MailFolder, error)
	// UpdateSyncState saves UIDVALIDITY and sync bookkeeping.
	UpdateSyncState(ctx context.Context, f *MailFolder) error
}

// --- Mail messages ---

type MailAddress struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

type MailAttachment struct {
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentID   string `json:"contentId,omitempty"`
}

// MailUnsubscribeInfo is the unsubscribe metadata parsed from a message's
// List-Unsubscribe, List-Unsubscribe-Post and List-ID headers.
type MailUnsubscribeInfo struct {
	// URIs are the valid unsubscribe targets (http, https or mailto) advertised
	// by List-Unsubscribe.
	URIs []string `json:"uris,omitempty"`
	// OneClick is true when List-Unsubscribe-Post offers RFC 8058 one-click
	// unsubscribe (List-Unsubscribe=One-Click) and an HTTPS URI is available.
	OneClick bool `json:"oneClick,omitempty"`
	// ListID is the normalized identifier from the List-ID header (lowercased,
	// without angle brackets or display name), used to recognize the same list
	// across messages.
	ListID string `json:"listId,omitempty"`
}

// HasUnsubscribe reports whether the message offers at least one usable
// unsubscribe URI.
func (i MailUnsubscribeInfo) HasUnsubscribe() bool { return len(i.URIs) > 0 }

// MailMessage is one synced message. Body/HTML/raw are only populated by the
// methods that need them (Upsert, Get); list and search results leave them
// empty.
type MailMessage struct {
	ID           int64
	AccountID    int64
	FolderID     int64
	UIDValidity  uint32
	UID          uint32
	MessageID    string
	Subject      string
	From         *MailAddress
	To           []MailAddress
	Cc           []MailAddress
	Participants string
	SentAt       *time.Time
	InternalAt   time.Time
	Size         int64
	Seen         bool
	Flagged      bool
	Draft        bool
	Answered     bool
	Attachments  []MailAttachment
	Preview      string
	// Unsubscribe is the message's List-Unsubscribe metadata (may carry only a
	// List-ID); AfterUnsubscribe is set when the message arrived after the
	// user unsubscribed from the same list or sender.
	Unsubscribe      MailUnsubscribeInfo
	AfterUnsubscribe bool
	// UnsubscribedAt is when the user most recently successfully unsubscribed
	// from this message's list or sender; nil when they have not.
	UnsubscribedAt *time.Time
	BodyText       string
	BodyHTML       string
	Raw            []byte
	SHA256         string
	Present        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// MessageListFilter selects a page of a folder's messages.
type MessageListFilter struct {
	FolderID             int64
	UnreadOnly           bool
	UnsubscribableOnly   bool
	AfterUnsubscribeOnly bool
	Limit                int32
	Offset               int32
}

// MessageSearchFilter selects messages for full-text and sender/recipient
// search. At least one of Query, From or To must be set.
type MessageSearchFilter struct {
	// Query is free text matched by prefix against subjects, participants
	// and plain-text bodies.
	Query string
	// From matches the sender's address or display name, case-insensitive
	// substring.
	From string
	// To matches a recipient's (To or Cc) address or display name,
	// case-insensitive substring.
	To string
	// FolderIDs limits the search to messages in these folders; empty
	// searches every folder.
	FolderIDs []int64
	// ExcludeFolderIDs leaves messages in these folders out of the results.
	ExcludeFolderIDs []int64
	AccountID        int64
	// UnsubscribableOnly limits results to messages offering an unsubscribe
	// action; AfterUnsubscribeOnly limits them to messages received after the
	// user unsubscribed from their sender or list.
	UnsubscribableOnly   bool
	AfterUnsubscribeOnly bool
	// Limit is the page size (0 defaults to 50); Offset how many of the
	// newest matches to skip.
	Limit  int32
	Offset int32
}

// UnsubscribeBacklogItem is one stored message whose raw headers have not yet
// been scanned for unsubscribe metadata (rows that predate the feature).
type UnsubscribeBacklogItem struct {
	ID         int64
	FromEmail  string
	InternalAt time.Time
	Raw        []byte
}

// UnsubscribeMetadataUpdate is scanned unsubscribe metadata for one message.
type UnsubscribeMetadataUpdate struct {
	ID               int64
	FromEmail        string
	Info             MailUnsubscribeInfo
	AfterUnsubscribe bool
}

type MailMessageStore interface {
	// List returns one page of present messages, newest first by arrival
	// date (INTERNALDATE), and the offset for the next page (nil when this is
	// the last page).
	List(ctx context.Context, userID int64, f MessageListFilter) ([]*MailMessage, *int32, error)
	// Search returns one page of present messages matching the filter,
	// newest first, and the offset for the next page (nil when this is the
	// last page). accountID == 0 searches all of the user's accounts.
	Search(ctx context.Context, userID int64, f MessageSearchFilter) ([]*MailMessage, *int32, error)
	// Get loads a present message with its text and HTML bodies (no raw).
	Get(ctx context.Context, userID, id int64) (*MailMessage, error)
	// GetForSync loads a message by id without an ownership check.
	GetForSync(ctx context.Context, id int64) (*MailMessage, error)
	// Upsert inserts a message or replaces the row with the same
	// (folder, uid_validity, uid), marking it present.
	Upsert(ctx context.Context, m *MailMessage) error
	// StoredUIDs returns every UID stored for the folder under the given
	// UIDVALIDITY, present or not.
	StoredUIDs(ctx context.Context, folderID int64, uidValidity uint32) ([]uint32, error)
	// PresentFlags returns the flags of the folder's present messages under
	// the given UIDVALIDITY, keyed by UID.
	PresentFlags(ctx context.Context, folderID int64, uidValidity uint32) (map[uint32]MessageFlags, error)
	// MarkAbsent flags messages as moved or deleted upstream.
	MarkAbsent(ctx context.Context, folderID int64, uidValidity uint32, uids []uint32) error
	// MarkAllAbsent flags every present message stored under uidValidity as
	// absent: used when the folder's UIDVALIDITY changed and the old UIDs no
	// longer mean what they did.
	MarkAllAbsent(ctx context.Context, folderID int64, uidValidity uint32) error
	// SetFlags updates flags for messages identified by (uid_validity, uid).
	SetFlags(ctx context.Context, folderID int64, uidValidity uint32, flags map[uint32]MessageFlags) error
	// SetSeen flips the \Seen flag locally.
	SetSeen(ctx context.Context, userID, id int64, seen bool) (*MailMessage, error)
	// Relocate moves a stored message to another folder under a new UID, as
	// happens after a move on the server. The message keeps its ID. A row a
	// concurrent sync already stored for the same message in the destination
	// is removed in its place.
	Relocate(ctx context.Context, id, folderID int64, uidValidity, uid uint32) error
	// ListUnsubscribeBacklog returns up to limit present messages of an account
	// whose raw headers have not been scanned for unsubscribe metadata.
	ListUnsubscribeBacklog(ctx context.Context, accountID int64, limit int) ([]UnsubscribeBacklogItem, error)
	// SetUnsubscribeMetadata stores scanned unsubscribe metadata for a batch
	// of messages in one transaction.
	SetUnsubscribeMetadata(ctx context.Context, updates []UnsubscribeMetadataUpdate) error
}

// MessageFlags is the flag state of one message.
type MessageFlags struct {
	Seen     bool
	Flagged  bool
	Draft    bool
	Answered bool
}

// --- Unsubscribe tracking ---

// MailUnsubscribeRecord is one unsubscribe request the user made from a
// message, kept as history even if the source message or account is deleted.
type MailUnsubscribeRecord struct {
	ID              int64
	UserID          int64
	SourceAccountID int64 // 0 when the account was deleted
	SourceMessageID int64 // 0 when the message was deleted
	ListID          string
	SenderEmail     string
	SenderName      string
	Subject         string
	Method          string // one_click | http | mailto
	Target          string
	Status          string // pending | succeeded | failed
	Error           string
	RequestedAt     time.Time
	CompletedAt     *time.Time
}

type MailUnsubscribeStore interface {
	// List returns the user's unsubscribe records, newest request first.
	List(ctx context.Context, userID int64) ([]*MailUnsubscribeRecord, error)
	// Create records a pending unsubscribe request and fills its ID.
	Create(ctx context.Context, r *MailUnsubscribeRecord) (int64, error)
	// Complete records the outcome of a request and returns the stored record.
	Complete(ctx context.Context, userID, id int64, status, errMsg string, at time.Time) (*MailUnsubscribeRecord, error)
	// MatchesAfterUnsubscribe reports whether the user has a successful
	// unsubscribe matching the message's list (by List-ID when both carry
	// one, otherwise by sender address) whose request predates arrival.
	MatchesAfterUnsubscribe(ctx context.Context, userID int64, listID, senderEmail string, arrival time.Time) (bool, error)
	// MarkMessagesAfterUnsubscribe flags already-stored messages matching the
	// unsubscribe that arrived after the request, skipping excludeMessageID
	// (the message the user unsubscribed from). It returns how many rows
	// changed.
	MarkMessagesAfterUnsubscribe(ctx context.Context, userID int64, listID, senderEmail string, since time.Time, excludeMessageID int64) (int64, error)
}

// --- Calendar accounts ---

type CalendarAccount struct {
	ID          int64
	UserID      int64
	Label       string
	URL         string
	Username    string
	PasswordEnc string
	// Email, AuthType and GoogleLink describe how the account signs in;
	// see MailAccount.
	Email      string
	AuthType   AuthType
	GoogleLink string
	Enabled    bool
	Syncing    bool
	LastSyncAt *time.Time
	LastError  string
	CreatedAt  time.Time
	// CalendarCount and EventCount are how much of the account is stored
	// right now; they grow while a sync runs.
	CalendarCount int64
	EventCount    int64
}

// CalendarAccountPatch holds the editable settings of a calendar account.
type CalendarAccountPatch struct {
	Label       string
	URL         string
	Username    string
	Enabled     bool
	PasswordEnc string
}

type CalendarAccountStore interface {
	List(ctx context.Context, userID int64) ([]*CalendarAccount, error)
	ListEnabled(ctx context.Context) ([]*CalendarAccount, error)
	Get(ctx context.Context, userID, id int64) (*CalendarAccount, error)
	GetForSync(ctx context.Context, id int64) (*CalendarAccount, error)
	Create(ctx context.Context, a *CalendarAccount) (int64, error)
	Update(ctx context.Context, userID, id int64, p CalendarAccountPatch) error
	Delete(ctx context.Context, userID, id int64) error
	RecordSync(ctx context.Context, id int64, at time.Time, errMsg string) error
	SetSyncing(ctx context.Context, id int64, syncing bool) error
}

// --- Calendars ---

type Calendar struct {
	ID         int64
	AccountID  int64
	UserID     int64
	Path       string
	Name       string
	Desc       string
	Color      string
	SyncToken  string
	LastSyncAt *time.Time
	CreatedAt  time.Time
}

// CalendarSpec is one calendar collection as reported by the CalDAV server.
type CalendarSpec struct {
	Path  string
	Name  string
	Desc  string
	Color string
}

type CalendarStore interface {
	List(ctx context.Context, userID, accountID int64) ([]*Calendar, error)
	Get(ctx context.Context, userID, id int64) (*Calendar, error)
	// GetForSync loads a calendar by id without an ownership check.
	GetForSync(ctx context.Context, id int64) (*Calendar, error)
	// SyncList makes the account's calendar rows match the server's,
	// preserving sync tokens for calendars that still exist. Calendars that
	// disappeared are deleted along with their events.
	SyncList(ctx context.Context, accountID int64, specs []CalendarSpec) ([]*Calendar, error)
	// SetSyncToken records the token for the next incremental sync.
	SetSyncToken(ctx context.Context, id int64, token string, at time.Time) error
	// Touch records a successful sync that kept the same token.
	Touch(ctx context.Context, id int64, at time.Time) error
}

// --- Calendar events ---

type CalendarEvent struct {
	ID         int64
	AccountID  int64
	CalendarID int64
	// UID identifies the event across edits. RecurrenceID is the
	// RECURRENCE-ID of an exception instance ("" for the master event), so a
	// recurring event and its overrides are separate rows.
	UID          string
	RecurrenceID string
	// Path of the iCalendar resource on the server.
	Path    string
	Summary string
	StartAt time.Time
	EndAt   *time.Time
	// Time zone names from the DTSTART/DTEND TZID parameters; empty for
	// floating times and all-day events.
	StartTZ string
	EndTZ   string
	// AllDay events have a date but no time.
	AllDay         bool
	Location       string
	Description    string
	RecurrenceRule string
	ICal           string
	ETag           string
	UpdatedAt      time.Time
}

type CalendarEventStore interface {
	// List returns events overlapping [from, to), ordered by start time.
	List(ctx context.Context, userID, calendarID int64, from, to time.Time, limit int32) ([]*CalendarEvent, error)
	// ListRecurring returns every repeating event of a calendar with its full
	// text, whatever its first start. Listing a time window needs them to
	// find the occurrences that fall inside the window.
	ListRecurring(ctx context.Context, userID, calendarID int64) ([]*CalendarEvent, error)
	Get(ctx context.Context, userID, id int64) (*CalendarEvent, error)
	// Upsert inserts an event or replaces the one with the same UID and
	// RECURRENCE-ID in the same calendar.
	Upsert(ctx context.Context, e *CalendarEvent) error
	// DeleteByPaths removes every event that came from the given resource
	// paths, which is how sync-collection reports deletions.
	DeleteByPaths(ctx context.Context, calendarID int64, paths []string) error
	// DeleteAllForCalendar drops every event of a calendar before a full
	// re-sync.
	DeleteAllForCalendar(ctx context.Context, calendarID int64) error
}

// --- Google sign-in ---

// GoogleLink identifies the Google account a mail and a calendar account
// were connected from: both rows of one sign-in carry the same value, and
// looking it up is how an existing pair is found again. The user and the
// Google address are both part of it, so rows of different users (or of
// different Google accounts) never share a link.
func GoogleLink(userID int64, email string) string {
	return fmt.Sprintf("%d:%s", userID, strings.ToLower(strings.TrimSpace(email)))
}

// GoogleSignIn is a pending sign-in: started in the browser, not yet
// completed by Google sending it back. Only the hash of the state is
// stored, so a copy of the database cannot finish a sign-in.
type GoogleSignIn struct {
	StateHash string
	UserID    int64
	// Verifier is the PKCE code verifier matching the challenge sent to
	// Google; the token exchange needs it.
	Verifier    string
	RedirectURI string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// GoogleAccount is a Google account being connected: its encrypted refresh
// token and the connection settings the two account rows (mail and
// calendar) are created or updated with.
type GoogleAccount struct {
	UserID   int64
	Email    string
	TokenEnc string // encrypted refresh token, shared by both rows
	MailHost string
	MailPort int32
	// MailTLSMode mirrors courierv1.TlsMode; Gmail connects with implicit
	// TLS.
	MailTLSMode int32
	CalURL      string
	Enabled     bool
	CreatedAt   time.Time
}

// GoogleStore keeps pending Google sign-ins and connects Google accounts.
type GoogleStore interface {
	// CreateSignIn stores a pending sign-in until it is consumed or it
	// expires.
	CreateSignIn(ctx context.Context, s *GoogleSignIn) error
	// ConsumeSignIn atomically fetches and deletes the pending sign-in
	// with the given state hash, so it can complete only once. Returns
	// ErrNotFound when there is no such sign-in or it expired before now.
	ConsumeSignIn(ctx context.Context, stateHash string, now time.Time) (*GoogleSignIn, error)
	// Pair returns the mail and the calendar account the user already
	// connected from this Google account (matched by GoogleLink); either
	// may be nil.
	Pair(ctx context.Context, userID int64, link string) (*MailAccount, *CalendarAccount, error)
	// ConnectAccount creates or updates the mail and the calendar account
	// rows of the Google account and returns their ids.
	ConnectAccount(ctx context.Context, a *GoogleAccount) (mailID, calID int64, err error)
	// DeleteExpiredSignIns drops pending sign-ins that expired before the
	// given time and returns how many.
	DeleteExpiredSignIns(ctx context.Context, before time.Time) (int64, error)
}
