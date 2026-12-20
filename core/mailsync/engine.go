package mailsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/store"
)

// Config tunes the sync engine.
type Config struct {
	// InitialFetch is how many of the newest messages to fetch per folder
	// on the first sync; older ones backfill afterwards.
	InitialFetch int
	// BackfillPage is how many older messages each pass fetches per folder
	// while backfilling.
	BackfillPage int
	// FetchChunk is how many messages one UID FETCH downloads at once.
	FetchChunk int
	// IdleTTL is how long a pooled connection stays open between uses.
	IdleTTL time.Duration
	// ConnectTimeout bounds dialing, the TLS handshake and login.
	ConnectTimeout time.Duration
}

func (c *Config) withDefaults() {
	if c.InitialFetch <= 0 {
		c.InitialFetch = 200
	}
	if c.BackfillPage <= 0 {
		c.BackfillPage = 100
	}
	if c.FetchChunk <= 0 {
		c.FetchChunk = 50
	}
	if c.IdleTTL <= 0 {
		c.IdleTTL = 2 * time.Minute
	}
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 30 * time.Second
	}
}

var (
	ErrAccountNotFound = errors.New("mail account not found")
	ErrAccountDisabled = errors.New("mail account is disabled")
	// ErrSameFolder is returned when a message is asked to move to the folder
	// it is already in.
	ErrSameFolder = errors.New("message is already in that folder")
	// ErrMessageGone is returned when the message is no longer in its folder
	// on the mail server, because it was moved or deleted there.
	ErrMessageGone = errors.New("message is no longer in that folder on the mail server")
	// ErrFolderExists is returned when a folder is asked to be created with
	// the name of a folder that already exists.
	ErrFolderExists = errors.New("a folder with that name already exists")
	// ErrNoSentFolder is returned when a sent copy is to be filed but the
	// account has no Sent folder on the server.
	ErrNoSentFolder = errors.New("the account has no Sent folder on the mail server")
)

// SyncResult reports what one sync pass did.
type SyncResult struct {
	Folders      int           // folders synced without error
	NewMessages  int           // fetched for the first time (this pass)
	UpdatedFlags int           // messages whose flags changed
	Removed      int           // messages moved or deleted upstream
	Backfilled   int           // older messages fetched this pass
	Backlog      int           // messages still waiting to be backfilled
	Duration     time.Duration // wall time of the pass
}

// Empty reports whether the pass did nothing at all.
func (r *SyncResult) Empty() bool {
	return r == nil || (r.NewMessages == 0 && r.UpdatedFlags == 0 && r.Removed == 0 && r.Backfilled == 0)
}

// Engine syncs IMAP accounts into the store.
type Engine struct {
	Store   store.Store
	Secrets *secret.Box
	Pool    *Pool
	Cfg     Config
	Logger  *slog.Logger
	Now     func() time.Time
	// Tokens supplies the access tokens of accounts that sign in with Google
	// (store.AuthTypeGoogle). Nil: such accounts cannot connect.
	Tokens google.TokenSource
	// backfillMu keeps the startup header scan and a sync pass from scanning
	// the same backlog at once.
	backfillMu sync.Mutex
}

// NewEngine builds an engine and its connection pool.
func NewEngine(st store.Store, secrets *secret.Box, cfg Config, logger *slog.Logger) *Engine {
	cfg.withDefaults()
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Engine{
		Store:   st,
		Secrets: secrets,
		Pool:    NewPool(cfg.IdleTTL),
		Cfg:     cfg,
		Logger:  logger,
		Now:     time.Now,
	}
}

// Close releases idle IMAP connections. Called at shutdown.
func (e *Engine) Close() { e.Pool.Close() }

// Sync runs one pass for an account: folder discovery, new mail, flag
// changes, removals and a page of backfill per folder. Progress is persisted
// as it goes, so a cancelled or failed pass resumes where it stopped. The
// outcome (error message included) is recorded on the account row either way.
func (e *Engine) Sync(ctx context.Context, accountID int64) (*SyncResult, error) {
	acct, err := e.Store.MailAccounts().GetForSync(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	}
	if !acct.Enabled {
		return nil, ErrAccountDisabled
	}
	cfg, err := e.connConfig(acct)
	if err != nil {
		return nil, err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }

	start := e.Now()
	_ = e.Store.MailAccounts().SetSyncing(ctx, accountID, true)

	res := &SyncResult{}
	syncErr := e.sync(ctx, acct, dial, res)
	if syncErr == nil && ctx.Err() == nil && e.backfillMu.TryLock() {
		// Messages stored before unsubscribe detection existed have not had
		// their headers scanned yet; make progress on them while we are here.
		// The startup scan may already be working through them.
		e.scanUnsubscribeMetadata(ctx, acct, 200)
		e.backfillMu.Unlock()
	}
	res.Duration = e.Now().Sub(start)

	errMsg := ""
	if syncErr != nil {
		errMsg = syncErr.Error()
		e.Logger.Warn("mail sync failed", "account_id", accountID, "err", syncErr, "duration", res.Duration)
	} else {
		e.Logger.Debug("mail sync done", "account_id", accountID, "new", res.NewMessages,
			"flags", res.UpdatedFlags, "removed", res.Removed, "backfilled", res.Backfilled,
			"backlog", res.Backlog, "duration", res.Duration)
	}
	done, _ := e.initialSyncDone(ctx, accountID)
	_ = e.Store.MailAccounts().RecordSync(ctx, accountID, e.Now(), errMsg, done)
	return res, syncErr
}

// connConfig builds the dial configuration of an account: a password account
// signs in with its decrypted password, a Google account with an access token
// fetched from its encrypted refresh token when the connection logs in. The
// plaintext exists only for as long as the dial function does.
func (e *Engine) connConfig(acct *store.MailAccount) (ConnConfig, error) {
	cfg := ConnConfig{
		Host:           acct.Host,
		Port:           acct.Port,
		TLS:            TLSMode(acct.TLSMode),
		Username:       acct.Username,
		ConnectTimeout: e.Cfg.ConnectTimeout,
	}
	if acct.AuthType.IsGoogle() {
		if e.Tokens == nil {
			return ConnConfig{}, errors.New("cannot connect a Google account: this server has no Google token source")
		}
		cfg.OAuth2 = func(ctx context.Context) (string, error) { return e.Tokens.AccessToken(ctx, acct.PasswordEnc) }
		return cfg, nil
	}
	password, err := e.Secrets.Decrypt(acct.PasswordEnc)
	if err != nil {
		return ConnConfig{}, fmt.Errorf("decrypt password for account %d: %w", acct.ID, err)
	}
	cfg.Password = string(password)
	return cfg, nil
}

// initialSyncDone reports whether every present folder of the account has
// been through a sync (has a UIDVALIDITY), i.e. its newest messages have
// been requested at least once.
func (e *Engine) initialSyncDone(ctx context.Context, accountID int64) (bool, error) {
	folders, err := e.Store.MailFolders().ListForSync(ctx, accountID)
	if err != nil {
		return false, err
	}
	for _, f := range folders {
		if f.UIDValidity == 0 {
			return false, nil
		}
	}
	return true, nil
}

func (e *Engine) sync(ctx context.Context, acct *store.MailAccount, dial func(context.Context) (Conn, error), res *SyncResult) error {
	accountID := acct.ID
	err := e.Pool.With(ctx, accountID, dial, func(c Conn) error {
		list, err := c.ListFolders(ctx)
		if err != nil {
			return fmt.Errorf("list folders: %w", err)
		}
		if acct.AuthType.IsGoogle() {
			list = withoutGmailSystemFolders(list)
		}
		folders, err := e.Store.MailFolders().SyncList(ctx, accountID, folderSpecs(list))
		if err != nil {
			return fmt.Errorf("record folders: %w", err)
		}
		condstore := false
		for _, cap := range c.Capabilities() {
			if strings.EqualFold(cap, "CONDSTORE") {
				condstore = true
			}
		}

		var errs []error
		for _, f := range folders {
			fr, err := e.syncFolder(ctx, c, acct, f, condstore)
			if fr != nil {
				res.Folders++
				res.NewMessages += fr.newMessages
				res.UpdatedFlags += fr.updatedFlags
				res.Removed += fr.removed
				res.Backfilled += fr.backfilled
				res.Backlog += fr.backlog
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", f.Name, err))
				if ctx.Err() != nil {
					break // out of time: stop, progress so far is saved
				}
			}
		}
		return errors.Join(errs...)
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}

type folderResult struct {
	newMessages  int
	updatedFlags int
	removed      int
	backfilled   int
	backlog      int
}

// syncFolder brings one folder up to date with the server. See the package
// comment for the algorithm. The returned result counts work done before an
// error, if any.
func (e *Engine) syncFolder(ctx context.Context, c Conn, acct *store.MailAccount, f *store.MailFolder, condstore bool) (*folderResult, error) {
	res := &folderResult{}

	st, err := c.Select(ctx, f.Name, condstore)
	if err != nil {
		return res, err
	}
	validity := st.UIDValidity
	if validity == 0 {
		return res, fmt.Errorf("server reported no UIDVALIDITY")
	}
	// Same generation means our stored UIDs mean the same messages as the
	// server's current ones. False on the first sync and after UIDVALIDITY
	// changed.
	sameGeneration := f.UIDValidity == validity
	if f.UIDValidity != 0 && !sameGeneration {
		// UIDVALIDITY changed: the folder was recreated and its UIDs now
		// name different messages. Keep the old rows (marked absent) and
		// start over as if this were a first sync.
		if err := e.Store.MailMessages().MarkAllAbsent(ctx, f.ID, f.UIDValidity); err != nil {
			return res, err
		}
		f.HighestUID = 0
		f.HighestModSeq = 0
		f.BackfillDone = false
	}

	// CONDSTORE fast path: when the highest mod-sequence is unchanged,
	// nothing in the folder changed since the last pass. (A zero mod-sequence
	// means the server didn't really report one; never trust it here.)
	if condstore && sameGeneration && f.BackfillDone && st.HighestModSeq > 0 && f.HighestModSeq == st.HighestModSeq {
		now := e.Now().UTC()
		f.LastSyncAt = &now
		return res, e.Store.MailFolders().UpdateSyncState(ctx, f)
	}

	present, err := c.SearchUIDs(ctx)
	if err != nil {
		return res, err
	}
	presentSet := uidSetOf(present)

	var newUIDs []uint32
	if sameGeneration {
		for _, uid := range present {
			if uid > f.HighestUID {
				newUIDs = append(newUIDs, uid)
			}
		}
	} else {
		// First sync of this folder: only the newest N. Everything older is
		// left for backfill.
		if len(present) > e.Cfg.InitialFetch {
			newUIDs = present[len(present)-e.Cfg.InitialFetch:]
		} else {
			newUIDs = present
		}
		f.UIDValidity = validity
		f.HighestUID = maxUID(present)
		f.HighestModSeq = st.HighestModSeq
		f.BackfillDone = false
		// Persist the generation now: if this pass is interrupted, the next
		// one resumes with backfill instead of starting over.
		if err := e.Store.MailFolders().UpdateSyncState(ctx, f); err != nil {
			return res, err
		}
	}

	if len(newUIDs) > 0 {
		n, err := e.fetchAndStore(ctx, c, acct, f, validity, newUIDs)
		res.newMessages = n
		if err != nil {
			return res, err
		}
		if sameGeneration {
			// New mail is in; remember the high-water mark so an interrupted
			// pass doesn't download it again. HighestModSeq is only saved
			// once flag changes have been applied, below.
			f.HighestUID = maxUID(present)
			if err := e.Store.MailFolders().UpdateSyncState(ctx, f); err != nil {
				return res, err
			}
		}
	}

	// Messages moved or deleted upstream: present locally, gone on the server.
	if sameGeneration {
		localPresent, err := e.Store.MailMessages().PresentFlags(ctx, f.ID, validity)
		if err != nil {
			return res, err
		}
		var absent []uint32
		for uid := range localPresent {
			if !presentSet[uid] {
				absent = append(absent, uid)
			}
		}
		if len(absent) > 0 {
			if err := e.Store.MailMessages().MarkAbsent(ctx, f.ID, validity, absent); err != nil {
				return res, err
			}
			res.removed = len(absent)
		}

		// Flag changes made by other clients (read, flagged, answered...).
		// With CONDSTORE only messages changed since the last pass come
		// back; without it (or without a usable mod-sequence) every present
		// message's flags are fetched.
		if len(localPresent) > 0 {
			var flagUIDs []uint32
			if !condstore || f.HighestModSeq == 0 {
				flagUIDs = present
			}
			changes, err := c.FetchFlagChanges(ctx, flagUIDs, f.HighestModSeq)
			if err != nil {
				return res, fmt.Errorf("fetch flags: %w", err)
			}
			updates := make(map[uint32]store.MessageFlags, len(changes))
			for _, ch := range changes {
				local, known := localPresent[ch.UID]
				if remote := flagsFromIMAP(ch.Flags); known && remote != local {
					updates[ch.UID] = remote
				}
			}
			if len(updates) > 0 {
				if err := e.Store.MailMessages().SetFlags(ctx, f.ID, validity, updates); err != nil {
					return res, err
				}
				res.updatedFlags = len(updates)
			}
		}
	}

	// Backfill: older messages the server has but we don't yet.
	stored, err := e.Store.MailMessages().StoredUIDs(ctx, f.ID, validity)
	if err != nil {
		return res, err
	}
	storedSet := uidSetOf(stored)
	var unfetched []uint32
	for _, uid := range present {
		if !storedSet[uid] {
			unfetched = append(unfetched, uid)
		}
	}
	res.backlog = len(unfetched)
	if len(unfetched) > 0 {
		// Newest first, so a large mailbox fills in from the recent end.
		page := unfetched
		if len(unfetched) > e.Cfg.BackfillPage {
			page = unfetched[len(unfetched)-e.Cfg.BackfillPage:]
		}
		n, err := e.fetchAndStore(ctx, c, acct, f, validity, page)
		res.backfilled = n
		res.backlog -= n
		if err != nil {
			return res, err
		}
	}

	now := e.Now().UTC()
	f.UIDValidity = validity
	if hi := maxUID(present); hi > f.HighestUID {
		f.HighestUID = hi
	}
	f.HighestModSeq = st.HighestModSeq
	f.BackfillDone = res.backlog == 0
	f.LastSyncAt = &now
	return res, e.Store.MailFolders().UpdateSyncState(ctx, f)
}

// fetchAndStore downloads the given UIDs in chunks and stores each parsed
// message. It returns how many were stored before an error, if any.
func (e *Engine) fetchAndStore(ctx context.Context, c Conn, acct *store.MailAccount, f *store.MailFolder,
	validity uint32, uids []uint32) (int, error) {
	n := 0
	for i := 0; i < len(uids); i += e.Cfg.FetchChunk {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		end := min(i+e.Cfg.FetchChunk, len(uids))
		msgs, err := c.FetchMessages(ctx, uids[i:end])
		if err != nil {
			return n, fmt.Errorf("fetch %d messages: %w", end-i, err)
		}
		for _, fm := range msgs {
			m := parseMessage(fm.Raw, fm.Flags, fm.InternalDate)
			m.AccountID = acct.ID
			m.FolderID = f.ID
			m.UIDValidity = validity
			m.UID = fm.UID
			m.Present = true
			sender := ""
			if m.From != nil {
				sender = m.From.Email
			}
			after, err := e.Store.MailUnsubscribes().MatchesAfterUnsubscribe(ctx, acct.UserID,
				m.Unsubscribe.ListID, sender, m.InternalAt)
			if err != nil {
				return n, err
			}
			m.AfterUnsubscribe = after
			if err := e.Store.MailMessages().Upsert(ctx, m); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// BackfillUnsubscribeMetadata scans all not-yet-scanned stored messages of an
// account (normally only rows that predate unsubscribe detection), recording
// their unsubscribe metadata and post-unsubscribe flags. It returns how many
// messages were scanned. The server runs this on startup in the background so
// existing mail becomes searchable for unsubscribe headers without waiting for
// ordinary sync passes.
func (e *Engine) BackfillUnsubscribeMetadata(ctx context.Context, accountID int64) (int, error) {
	acct, err := e.Store.MailAccounts().GetForSync(ctx, accountID)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	}
	e.backfillMu.Lock()
	defer e.backfillMu.Unlock()
	return e.scanUnsubscribeMetadata(ctx, acct, 0), nil
}

// scanUnsubscribeMetadata scans stored raw headers in batches, storing each
// batch's unsubscribe metadata and post-unsubscribe flag in one transaction. A
// limit of 0 scans the whole backlog. It stops early if the context is
// cancelled; unscanned rows are picked up again next time. Returns the number
// of messages scanned.
func (e *Engine) scanUnsubscribeMetadata(ctx context.Context, acct *store.MailAccount, limit int) int {
	const batch = 200
	scanned := 0
	for {
		if ctx.Err() != nil {
			return scanned
		}
		want := batch
		if limit > 0 {
			remaining := limit - scanned
			if remaining <= 0 {
				return scanned
			}
			if remaining < want {
				want = remaining
			}
		}
		items, err := e.Store.MailMessages().ListUnsubscribeBacklog(ctx, acct.ID, want)
		if err != nil {
			e.Logger.Warn("could not list mail for unsubscribe scan", "account_id", acct.ID, "err", err)
			return scanned
		}
		if len(items) == 0 {
			return scanned
		}
		updates := make([]store.UnsubscribeMetadataUpdate, 0, len(items))
		for _, item := range items {
			if ctx.Err() != nil {
				return scanned
			}
			info := parseUnsubscribeHeaders(item.Raw)
			after, err := e.Store.MailUnsubscribes().MatchesAfterUnsubscribe(ctx, acct.UserID,
				info.ListID, item.FromEmail, item.InternalAt)
			if err != nil {
				e.Logger.Warn("could not match unsubscribe metadata", "account_id", acct.ID, "err", err)
				return scanned
			}
			updates = append(updates, store.UnsubscribeMetadataUpdate{
				ID: item.ID, FromEmail: item.FromEmail, Info: info, AfterUnsubscribe: after,
			})
		}
		if err := e.Store.MailMessages().SetUnsubscribeMetadata(ctx, updates); err != nil {
			e.Logger.Warn("could not store unsubscribe metadata", "account_id", acct.ID, "err", err)
			return scanned
		}
		scanned += len(items)
		if len(items) < want {
			return scanned
		}
		if limit > 0 && scanned >= limit {
			return scanned
		}
	}
}

// MarkRead sets \Seen on the server and then locally. The server comes
// first: if it can't be reached the message stays unread here too, so the
// two never disagree for longer than the next sync.
func (e *Engine) MarkRead(ctx context.Context, acct *store.MailAccount, msg *store.MailMessage) error {
	return e.setRead(ctx, acct, msg, true)
}

// MarkUnread removes \Seen on the server and then locally, by the same rule
// as MarkRead.
func (e *Engine) MarkUnread(ctx context.Context, acct *store.MailAccount, msg *store.MailMessage) error {
	return e.setRead(ctx, acct, msg, false)
}

func (e *Engine) setRead(ctx context.Context, acct *store.MailAccount, msg *store.MailMessage, seen bool) error {
	if msg.Seen != seen {
		cfg, err := e.connConfig(acct)
		if err != nil {
			return err
		}
		dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
		err = e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
			folder, err := e.Store.MailFolders().GetForSync(ctx, msg.FolderID)
			if err != nil {
				return err
			}
			st, err := c.Select(ctx, folder.Name, false)
			if err != nil {
				return err
			}
			if st.UIDValidity != msg.UIDValidity {
				return fmt.Errorf("folder %q changed on the server (UIDVALIDITY %d, expected %d); sync and retry",
					folder.Name, st.UIDValidity, msg.UIDValidity)
			}
			return c.StoreFlags(ctx, msg.UID, seen, "\\Seen")
		})
		if err != nil {
			return err
		}
	}
	_, err := e.Store.MailMessages().SetSeen(ctx, acct.UserID, msg.ID, seen)
	return err
}

// TestConnection verifies the stored credentials by logging in and listing
// folders. It returns the folder count and capabilities, or an error
// describing what failed.
func (e *Engine) TestConnection(ctx context.Context, acct *store.MailAccount) (int, []string, error) {
	cfg, err := e.connConfig(acct)
	if err != nil {
		return 0, nil, err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
	var (
		caps  []string
		count int
	)
	err = e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		caps = c.Capabilities()
		folders, err := c.ListFolders(ctx)
		if err != nil {
			return err
		}
		count = len(folders)
		return nil
	})
	return count, caps, err
}

// Move moves messages to another folder on the server without changing the
// stored rows; the next sync reconciles them.
func (e *Engine) Move(ctx context.Context, acct *store.MailAccount, folder *store.MailFolder, validity uint32,
	uids []uint32, destMailbox string) error {
	cfg, err := e.connConfig(acct)
	if err != nil {
		return err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
	return e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		st, err := c.Select(ctx, folder.Name, false)
		if err != nil {
			return err
		}
		if st.UIDValidity != validity {
			return fmt.Errorf("folder %q changed on the server; sync and retry", folder.Name)
		}
		_, err = c.Move(ctx, uids, destMailbox)
		return err
	})
}

// ValidateFolderName checks a folder name before it is sent to the server.
// delimiter is the account's hierarchy separator ("/" for most servers).
func ValidateFolderName(name, delimiter string) error {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return errors.New("folder name is required")
	case len(name) > 255:
		return errors.New("folder name must be 255 bytes or fewer")
	case strings.EqualFold(name, "INBOX"):
		return errors.New(`"INBOX" is a reserved name; choose another`)
	}
	// Control characters cannot be sent, and % and * are wildcards in IMAP
	// mailbox names.
	if strings.ContainsAny(name, "%*") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("folder name contains a character that is not allowed")
	}
	if delimiter != "" && (strings.HasPrefix(name, delimiter) || strings.HasSuffix(name, delimiter) ||
		strings.Contains(name, delimiter+delimiter)) {
		return fmt.Errorf("folder name must not start or end with %q, or leave a level empty", delimiter)
	}
	return nil
}

// CreateFolder makes a new folder on the mail server and stores it. The name
// may contain the account's delimiter to nest it under another folder, as in
// "Work/Receipts".
func (e *Engine) CreateFolder(ctx context.Context, acct *store.MailAccount, name string) (*store.MailFolder, error) {
	delimiter := "/"
	if folders, err := e.Store.MailFolders().ListForSync(ctx, acct.ID); err == nil {
		for _, f := range folders {
			if f.Present && f.Delimiter != "" {
				delimiter = f.Delimiter
				break
			}
		}
	}
	if err := ValidateFolderName(name, delimiter); err != nil {
		return nil, err
	}
	cfg, err := e.connConfig(acct)
	if err != nil {
		return nil, err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
	var serverFolders []FolderInfo
	err = e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		if err := c.CreateMailbox(ctx, name); err != nil {
			return err
		}
		var err error
		serverFolders, err = c.ListFolders(ctx)
		return err
	})
	if err != nil {
		message := strings.ToLower(err.Error())
		if strings.Contains(message, "exists") || strings.Contains(message, "already") {
			return nil, ErrFolderExists
		}
		return nil, err
	}
	folders, err := e.Store.MailFolders().SyncList(ctx, acct.ID, folderSpecs(serverFolders))
	if err != nil {
		return nil, err
	}
	for _, folder := range folders {
		if folder.Name == name {
			return folder, nil
		}
	}
	return nil, fmt.Errorf("folder %q was created on the mail server but is not in its folder list yet; it appears after the next sync", name)
}

// AppendToSent stores a copy of an outgoing message (raw RFC 5322 bytes) in
// the account's Sent folder on the mail server, marked \Seen. The next sync
// pass brings it into the mailbox like any other message. Providers whose
// SMTP server keeps a copy itself (Gmail) need no call to this.
func (e *Engine) AppendToSent(ctx context.Context, acct *store.MailAccount, raw []byte) error {
	folders, err := e.Store.MailFolders().ListForSync(ctx, acct.ID)
	if err != nil {
		return err
	}
	var sent *store.MailFolder
	for _, f := range folders {
		if f.Present && FolderKind(f.Kind) == KindSent {
			sent = f
			break
		}
	}
	if sent == nil {
		return ErrNoSentFolder
	}
	cfg, err := e.connConfig(acct)
	if err != nil {
		return err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
	return e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		return c.Append(ctx, sent.Name, []string{`\Seen`}, e.Now(), raw)
	})
}

// MoveOutcome is what happened to one message of a MoveMessages batch: Err
// is nil when the message was moved, otherwise the reason it was not.
type MoveOutcome struct {
	MessageID int64
	Err       error
}

// MoveMessages moves several messages of one account to the same destination
// folder on the mail server, then relocates the stored rows to match so each
// keeps its ID. It returns one outcome per input message, in the same order.
//
// Messages already in dest fail with ErrSameFolder; messages no longer on
// the server fail with ErrMessageGone; a message of another account fails on
// its own. The rest still move. Per source folder the pass makes one SELECT,
// one UID SEARCH and one MOVE.
func (e *Engine) MoveMessages(ctx context.Context, acct *store.MailAccount, msgs []*store.MailMessage, dest *store.MailFolder) []MoveOutcome {
	dial := func(ctx context.Context) (Conn, error) {
		cfg, err := e.connConfig(acct)
		if err != nil {
			return nil, err
		}
		return Dial(ctx, cfg)
	}
	return e.moveMessages(ctx, acct, msgs, dest, dial)
}

// moveMessages is MoveMessages with the connection supplied by the caller.
func (e *Engine) moveMessages(ctx context.Context, acct *store.MailAccount, msgs []*store.MailMessage, dest *store.MailFolder,
	dial func(context.Context) (Conn, error)) []MoveOutcome {
	outcomes := make([]MoveOutcome, len(msgs))
	done := make([]bool, len(msgs))
	for i, m := range msgs {
		outcomes[i].MessageID = m.ID
	}
	failAll := func(err error) {
		for i := range outcomes {
			outcomes[i].Err = err
		}
	}
	switch {
	case dest.AccountID != acct.ID:
		failAll(errors.New("destination folder belongs to another mail account"))
		return outcomes
	case !dest.Present:
		failAll(fmt.Errorf("folder %q is no longer on the mail server; sync and retry", dest.Name))
		return outcomes
	}

	type groupKey struct {
		folderID int64
		validity uint32
	}
	type group struct {
		key     groupKey
		indexes []int
	}
	var groups []*group
	byKey := map[groupKey]*group{}
	for i, m := range msgs {
		switch {
		case m.AccountID != acct.ID:
			outcomes[i].Err = errors.New("message belongs to another mail account")
			continue
		case m.FolderID == dest.ID:
			outcomes[i].Err = ErrSameFolder
			continue
		}
		k := groupKey{m.FolderID, m.UIDValidity}
		g := byKey[k]
		if g == nil {
			g = &group{key: k}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.indexes = append(g.indexes, i)
	}
	if len(groups) == 0 {
		return outcomes
	}

	poolErr := e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		for _, g := range groups {
			e.moveGroup(ctx, c, msgs, g.indexes, g.key.folderID, g.key.validity, dest, outcomes, done)
		}
		return nil
	})
	if poolErr != nil {
		for i := range outcomes {
			if !done[i] && outcomes[i].Err == nil {
				outcomes[i].Err = poolErr
			}
		}
	}
	return outcomes
}

// moveGroup moves the messages at indexes (all in one source folder under
// one UIDVALIDITY) on the connection c, filling outcomes (and marking
// moved ones in done).
func (e *Engine) moveGroup(ctx context.Context, c Conn, msgs []*store.MailMessage, indexes []int,
	folderID int64, validity uint32, dest *store.MailFolder, outcomes []MoveOutcome, done []bool) {
	failGroup := func(err error) {
		for _, i := range indexes {
			outcomes[i].Err = err
		}
	}
	folder, err := e.Store.MailFolders().GetForSync(ctx, folderID)
	if err != nil {
		failGroup(err)
		return
	}
	st, err := c.Select(ctx, folder.Name, false)
	if err != nil {
		failGroup(err)
		return
	}
	if st.UIDValidity != validity {
		failGroup(fmt.Errorf("folder %q changed on the server (UIDVALIDITY %d, expected %d); sync and retry",
			folder.Name, st.UIDValidity, validity))
		return
	}
	uids, err := c.SearchUIDs(ctx)
	if err != nil {
		failGroup(err)
		return
	}

	// Only messages still on the server can move; the rest are gone.
	var present []int
	var moveUIDs []uint32
	for _, i := range indexes {
		if !slices.Contains(uids, msgs[i].UID) {
			outcomes[i].Err = ErrMessageGone
			continue
		}
		present = append(present, i)
		moveUIDs = append(moveUIDs, msgs[i].UID)
	}
	if len(present) == 0 {
		return
	}
	moved, err := c.Move(ctx, moveUIDs, dest.Name)
	if err != nil {
		for _, i := range present {
			outcomes[i].Err = err
		}
		return
	}

	// Servers with UIDPLUS report where each message landed; the others
	// are found in the destination by Message-ID.
	var needLookup []int
	for _, i := range present {
		newUID, known := moved.NewUIDs[msgs[i].UID]
		if !known || moved.UIDValidity == 0 {
			needLookup = append(needLookup, i)
			continue
		}
		if err := e.Store.MailMessages().Relocate(ctx, msgs[i].ID, dest.ID, moved.UIDValidity, newUID); err != nil {
			outcomes[i].Err = err
			continue
		}
		done[i] = true
	}
	if len(needLookup) == 0 {
		return
	}
	dst, err := c.Select(ctx, dest.Name, false)
	if err != nil {
		for _, i := range needLookup {
			outcomes[i].Err = err
		}
		return
	}
	for _, i := range needLookup {
		m := msgs[i]
		found, err := c.SearchHeader(ctx, "Message-ID", m.MessageID)
		if err != nil {
			outcomes[i].Err = err
			continue
		}
		if len(found) == 0 {
			outcomes[i].Err = errors.New("message was moved on the mail server but could not be found in the destination; it appears there after the next sync")
			continue
		}
		if err := e.Store.MailMessages().Relocate(ctx, m.ID, dest.ID, dst.UIDValidity, maxUID(found)); err != nil {
			outcomes[i].Err = err
			continue
		}
		done[i] = true
	}
}

// MoveMessage moves one message to another folder of its account on the mail
// server, then moves the stored row to match, so the message keeps its ID.
//
// The server comes first. A server that reports where the message landed
// (UIDPLUS) gives the new UID directly; otherwise the destination is searched
// for the message's Message-ID. When neither works the move has still happened
// on the server and the next sync shows it, as a new message.
func (e *Engine) MoveMessage(ctx context.Context, acct *store.MailAccount, msg *store.MailMessage, dest *store.MailFolder) error {
	switch {
	case msg.FolderID == dest.ID:
		return ErrSameFolder
	case dest.AccountID != acct.ID:
		return errors.New("destination folder belongs to another mail account")
	case !dest.Present:
		return fmt.Errorf("folder %q is no longer on the mail server; sync and retry", dest.Name)
	}
	cfg, err := e.connConfig(acct)
	if err != nil {
		return err
	}
	dial := func(ctx context.Context) (Conn, error) { return Dial(ctx, cfg) }
	return e.moveMessage(ctx, acct, msg, dest, dial)
}

// moveMessage is MoveMessage with the connection supplied by the caller.
func (e *Engine) moveMessage(ctx context.Context, acct *store.MailAccount, msg *store.MailMessage, dest *store.MailFolder,
	dial func(context.Context) (Conn, error)) error {
	return e.Pool.With(ctx, acct.ID, dial, func(c Conn) error {
		folder, err := e.Store.MailFolders().GetForSync(ctx, msg.FolderID)
		if err != nil {
			return err
		}
		st, err := c.Select(ctx, folder.Name, false)
		if err != nil {
			return err
		}
		if st.UIDValidity != msg.UIDValidity {
			return fmt.Errorf("folder %q changed on the server (UIDVALIDITY %d, expected %d); sync and retry",
				folder.Name, st.UIDValidity, msg.UIDValidity)
		}
		uids, err := c.SearchUIDs(ctx)
		if err != nil {
			return err
		}
		if !slices.Contains(uids, msg.UID) {
			return ErrMessageGone
		}
		moved, err := c.Move(ctx, []uint32{msg.UID}, dest.Name)
		if err != nil {
			return err
		}
		newUID, known := moved.NewUIDs[msg.UID]
		validity := moved.UIDValidity
		if !known || validity == 0 {
			dst, err := c.Select(ctx, dest.Name, false)
			if err != nil {
				return err
			}
			found, err := c.SearchHeader(ctx, "Message-ID", msg.MessageID)
			if err != nil {
				return err
			}
			if len(found) == 0 {
				return errors.New("message was moved on the mail server but could not be found in the destination; it appears there after the next sync")
			}
			newUID, validity = maxUID(found), dst.UIDValidity
		}
		return e.Store.MailMessages().Relocate(ctx, msg.ID, dest.ID, validity, newUID)
	})
}

func flagsFromIMAP(flags []string) store.MessageFlags {
	var fl store.MessageFlags
	for _, f := range flags {
		switch strings.ToLower(f) {
		case "\\seen":
			fl.Seen = true
		case "\\flagged":
			fl.Flagged = true
		case "\\draft":
			fl.Draft = true
		case "\\answered":
			fl.Answered = true
		}
	}
	return fl
}

func uidSetOf(uids []uint32) map[uint32]bool {
	set := make(map[uint32]bool, len(uids))
	for _, u := range uids {
		set[u] = true
	}
	return set
}

// maxUID returns the highest of a non-empty list, or 0.
func maxUID(uids []uint32) uint32 {
	var hi uint32
	for _, u := range uids {
		if u > hi {
			hi = u
		}
	}
	return hi
}
