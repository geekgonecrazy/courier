package mailsync

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"sort"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
)

// TLSMode mirrors courierv1.TlsMode.
type TLSMode int32

const (
	TLSModeTLS      TLSMode = 1
	TLSModeStartTLS TLSMode = 2
	TLSModeNone     TLSMode = 3
)

// ConnConfig is everything needed to open one authenticated IMAP session.
// Exactly one of Password and OAuth2 is used to log in.
type ConnConfig struct {
	Host           string
	Port           int32
	TLS            TLSMode
	Username       string
	Password       string
	ConnectTimeout time.Duration
	// OAuth2, when set, logs in with SASL XOAUTH2 using the access token it
	// returns (a Google account), instead of a password. It is called when
	// the connection is logged in, so a cached token is reused and an
	// expired one refreshed.
	OAuth2 func(ctx context.Context) (string, error)
	// InsecureSkipVerify skips certificate verification. For tests only.
	InsecureSkipVerify bool
}

// FolderInfo is one mailbox as the server reports it.
type FolderInfo struct {
	Name      string
	Delimiter string
	Attrs     []string // SPECIAL-USE attributes such as \Sent, when advertised
}

// MailboxStatus is the state of the selected mailbox.
type MailboxStatus struct {
	Name          string
	UIDValidity   uint32
	UIDNext       uint32
	NumMessages   uint32
	HighestModSeq uint64 // requires CONDSTORE; 0 otherwise
}

// FetchedMessage is a whole message as fetched with BODY.PEEK[].
type FetchedMessage struct {
	UID          uint32
	Flags        []string
	InternalDate time.Time
	Size         int64
	Raw          []byte
}

// FlagUpdate is the current flag set of one message.
type FlagUpdate struct {
	UID   uint32
	Flags []string
}

// Conn is one authenticated IMAP session on a single connection. A session
// has one selected mailbox at a time, so a Conn must be used by one caller
// at a time; the engine gets exclusive use through the connection pool.
// MoveResult reports where moved messages ended up. UIDValidity is the
// destination folder's. NewUIDs maps each moved source UID to its UID in the
// destination when the server reported it; a server without UIDPLUS reports
// nothing.
type MoveResult struct {
	UIDValidity uint32
	NewUIDs     map[uint32]uint32
}

type Conn interface {
	// Capabilities returns the server's advertised capabilities.
	Capabilities() []string
	// ListFolders lists every mailbox the user can see.
	ListFolders(ctx context.Context) ([]FolderInfo, error)
	// Select selects a mailbox for reading and writing flags. With
	// condstore, the status includes HighestModSeq.
	Select(ctx context.Context, mailbox string, condstore bool) (*MailboxStatus, error)
	// SearchUIDs returns the UIDs of every message currently in the
	// selected mailbox, ascending.
	SearchUIDs(ctx context.Context) ([]uint32, error)
	// FetchMessages downloads whole messages by UID.
	FetchMessages(ctx context.Context, uids []uint32) ([]FetchedMessage, error)
	// FetchFlagChanges returns flags for the given UIDs (nil = every message
	// in the mailbox). When changedSince is non-zero only messages whose
	// flags changed since that mod-sequence are returned (requires CONDSTORE).
	FetchFlagChanges(ctx context.Context, uids []uint32, changedSince uint64) ([]FlagUpdate, error)
	// StoreFlags adds or removes flags on one message of the selected mailbox.
	StoreFlags(ctx context.Context, uid uint32, add bool, flags ...string) error
	// Move moves messages of the selected mailbox into destMailbox and
	// reports where they landed.
	Move(ctx context.Context, uids []uint32, destMailbox string) (*MoveResult, error)
	// SearchHeader returns the UIDs of messages in the selected mailbox that
	// carry the given header with the given value.
	SearchHeader(ctx context.Context, name, value string) ([]uint32, error)
	// CreateMailbox makes a new mailbox on the server.
	CreateMailbox(ctx context.Context, name string) error
	// Append adds a raw RFC 5322 message to mailbox with the given flags
	// and internal date (used to file a copy of sent mail in Sent).
	Append(ctx context.Context, mailbox string, flags []string, date time.Time, raw []byte) error
	// Noop checks that the session is still open.
	Noop(ctx context.Context) error
	Close() error
}

// Dial opens a connection and logs in. The credentials are used here and
// now; they are never stored on the Conn.
func Dial(ctx context.Context, cfg ConnConfig) (Conn, error) {
	if cfg.Port <= 0 {
		cfg.Port = 993
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 30 * time.Second
	}
	opts := &imapclient.Options{
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
		Dialer:      &net.Dialer{Timeout: cfg.ConnectTimeout},
		TLSConfig:   &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify}, //nolint:gosec // opt-in for tests
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))

	var (
		c   *imapclient.Client
		err error
	)
	switch cfg.TLS {
	case TLSModeTLS:
		c, err = imapclient.DialTLS(addr, opts)
	case TLSModeStartTLS:
		c, err = imapclient.DialStartTLS(addr, opts)
	case TLSModeNone:
		c, err = imapclient.DialInsecure(addr, opts)
	default:
		return nil, fmt.Errorf("unknown TLS mode %d", cfg.TLS)
	}
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", addr, err)
	}

	ic := &imapConn{c: c}
	if err := ic.run(ctx, func() error {
		if err := c.WaitGreeting(); err != nil {
			return err
		}
		if cfg.OAuth2 != nil {
			return loginOAuth2(ctx, c, cfg)
		}
		return c.Login(cfg.Username, cfg.Password).Wait()
	}); err != nil {
		_ = c.Close()
		return nil, err
	}
	return ic, nil
}

// loginOAuth2 logs in with SASL XOAUTH2 and an access token from the config's
// token source. An error from the token source (access revoked, Google
// unreachable) is returned as is: it is the account's last_error.
func loginOAuth2(ctx context.Context, c *imapclient.Client, cfg ConnConfig) error {
	token, err := cfg.OAuth2(ctx)
	if err != nil {
		return err
	}
	sasl := newXOAuth2Client(cfg.Username, token)
	if err := c.Authenticate(sasl); err != nil {
		if sasl.refusal != "" {
			// Gmail says why it refused the token (401: unknown or expired
			// token; 403: the token lacks the Gmail scope).
			return fmt.Errorf("%w (server answered %s)", err, sasl.refusal)
		}
		return err
	}
	return nil
}

type imapConn struct {
	c *imapclient.Client
}

func (ic *imapConn) Capabilities() []string {
	caps := ic.c.Caps()
	out := make([]string, 0, len(caps))
	for cap := range caps {
		out = append(out, string(cap))
	}
	sort.Strings(out)
	return out
}

func (ic *imapConn) ListFolders(ctx context.Context) ([]FolderInfo, error) {
	var out []FolderInfo
	err := ic.run(ctx, func() error {
		data, err := ic.c.List("", "*", nil).Collect()
		if err != nil {
			return fmt.Errorf("LIST: %w", err)
		}
		for _, d := range data {
			delim := "/"
			if d.Delim != 0 {
				delim = string(d.Delim)
			}
			attrs := make([]string, 0, len(d.Attrs))
			for _, a := range d.Attrs {
				attrs = append(attrs, string(a))
			}
			out = append(out, FolderInfo{Name: d.Mailbox, Delimiter: delim, Attrs: attrs})
		}
		return nil
	})
	return out, err
}

func (ic *imapConn) Select(ctx context.Context, mailbox string, condstore bool) (*MailboxStatus, error) {
	st := &MailboxStatus{Name: mailbox}
	err := ic.run(ctx, func() error {
		var opts *imap.SelectOptions
		if condstore {
			opts = &imap.SelectOptions{CondStore: true}
		}
		data, err := ic.c.Select(mailbox, opts).Wait()
		if err != nil {
			return fmt.Errorf("SELECT %q: %w", mailbox, err)
		}
		st.UIDValidity = data.UIDValidity
		st.UIDNext = uint32(data.UIDNext)
		st.NumMessages = data.NumMessages
		st.HighestModSeq = data.HighestModSeq
		return nil
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (ic *imapConn) SearchUIDs(ctx context.Context) ([]uint32, error) {
	var out []uint32
	err := ic.run(ctx, func() error {
		data, err := ic.c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return fmt.Errorf("UID SEARCH: %w", err)
		}
		out = numSetUIDs(data.All)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, err
}

func (ic *imapConn) FetchMessages(ctx context.Context, uids []uint32) ([]FetchedMessage, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	opts := &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection:  []*imap.FetchItemBodySection{{Peek: true}}, // BODY.PEEK[]: never set \Seen
	}
	var out []FetchedMessage
	err := ic.run(ctx, func() error {
		msgs, err := ic.c.Fetch(uidSet(uids), opts).Collect()
		if err != nil {
			return fmt.Errorf("UID FETCH: %w", err)
		}
		for _, m := range msgs {
			f := FetchedMessage{UID: uint32(m.UID), InternalDate: m.InternalDate, Size: m.RFC822Size}
			for _, flag := range m.Flags {
				f.Flags = append(f.Flags, string(flag))
			}
			f.Raw = m.FindBodySection(opts.BodySection[0])
			if f.Raw == nil {
				f.Raw = []byte{}
			}
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

func (ic *imapConn) FetchFlagChanges(ctx context.Context, uids []uint32, changedSince uint64) ([]FlagUpdate, error) {
	if uids != nil && len(uids) == 0 && changedSince == 0 {
		return nil, nil // an explicit empty selection: nothing to ask about
	}
	set := uidSet(uids)
	if uids == nil {
		// Every message in the mailbox.
		set = imap.UIDSet{}
		set.AddRange(1, 0)
	}
	opts := &imap.FetchOptions{UID: true, Flags: true, ChangedSince: changedSince}
	var out []FlagUpdate
	err := ic.run(ctx, func() error {
		msgs, err := ic.c.Fetch(set, opts).Collect()
		if err != nil {
			return fmt.Errorf("UID FETCH FLAGS: %w", err)
		}
		for _, m := range msgs {
			u := FlagUpdate{UID: uint32(m.UID)}
			for _, flag := range m.Flags {
				u.Flags = append(u.Flags, string(flag))
			}
			out = append(out, u)
		}
		return nil
	})
	return out, err
}

func (ic *imapConn) StoreFlags(ctx context.Context, uid uint32, add bool, flags ...string) error {
	op := imap.StoreFlagsDel
	if add {
		op = imap.StoreFlagsAdd
	}
	fl := make([]imap.Flag, 0, len(flags))
	for _, f := range flags {
		fl = append(fl, imap.Flag(f))
	}
	return ic.run(ctx, func() error {
		if _, err := ic.c.Store(imap.UIDSetNum(imap.UID(uid)), &imap.StoreFlags{Op: op, Flags: fl}, nil).Collect(); err != nil {
			return fmt.Errorf("UID STORE: %w", err)
		}
		return nil
	})
}

// Move moves messages, trying UID MOVE first and falling back to COPY +
// \Deleted + EXPUNGE for servers that don't accept MOVE (iCloud, for one,
// doesn't advertise MOVE although UID MOVE works, so trying is worthwhile).
func (ic *imapConn) Move(ctx context.Context, uids []uint32, destMailbox string) (*MoveResult, error) {
	if len(uids) == 0 {
		return &MoveResult{}, nil
	}
	return ic.moveWithFallback(ctx, uidSet(uids), destMailbox, true)
}

// moveResult pairs the source and destination UID sets of a COPYUID-style
// reply. The server lists them in the same order.
func moveResult(validity uint32, source, dest imap.NumSet) *MoveResult {
	result := &MoveResult{UIDValidity: validity, NewUIDs: map[uint32]uint32{}}
	from, to := numSetUIDs(source), numSetUIDs(dest)
	for i := 0; i < len(from) && i < len(to); i++ {
		result.NewUIDs[from[i]] = to[i]
	}
	return result
}

func (ic *imapConn) moveWithFallback(ctx context.Context, set imap.UIDSet, destMailbox string, tryMove bool) (*MoveResult, error) {
	if tryMove {
		result := &MoveResult{}
		err := ic.run(ctx, func() error {
			data, err := ic.c.Move(set, destMailbox).Wait()
			if err != nil {
				return err
			}
			if data != nil {
				result = moveResult(data.UIDValidity, data.SourceUIDs, data.DestUIDs)
			}
			return nil
		})
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return result, err
		}
	}

	// Fallback: copy, mark \Deleted, then expunge only those messages when
	// the server has UIDPLUS (plain EXPUNGE would also remove unrelated
	// messages flagged for deletion).
	result := &MoveResult{}
	err := ic.run(ctx, func() error {
		data, err := ic.c.Copy(set, destMailbox).Wait()
		if err != nil {
			return fmt.Errorf("UID COPY to %q: %w", destMailbox, err)
		}
		if data != nil {
			result = moveResult(data.UIDValidity, data.SourceUIDs, data.DestUIDs)
		}
		if _, err := ic.c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Collect(); err != nil {
			return fmt.Errorf("UID STORE \\Deleted: %w", err)
		}
		if ic.c.Caps().Has(imap.CapUIDPlus) {
			if _, err := ic.c.UIDExpunge(set).Collect(); err != nil {
				return fmt.Errorf("UID EXPUNGE: %w", err)
			}
			return nil
		}
		cmd := ic.c.Expunge()
		for cmd.Next() != 0 {
			// Drain sequence numbers of removed messages.
		}
		return cmd.Close()
	})
	return result, err
}

// SearchHeader runs a UID SEARCH for one header in the selected mailbox.
func (ic *imapConn) SearchHeader(ctx context.Context, name, value string) ([]uint32, error) {
	criteria := &imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: name, Value: value}}}
	var out []uint32
	err := ic.run(ctx, func() error {
		data, err := ic.c.UIDSearch(criteria, nil).Wait()
		if err != nil {
			return fmt.Errorf("UID SEARCH HEADER %s: %w", name, err)
		}
		out = numSetUIDs(data.All)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, err
}

// CreateMailbox runs CREATE for one mailbox name.
func (ic *imapConn) CreateMailbox(ctx context.Context, name string) error {
	return ic.run(ctx, func() error {
		return ic.c.Create(name, nil).Wait()
	})
}

// Append adds a message to a mailbox with the given flags and internal
// date.
func (ic *imapConn) Append(ctx context.Context, mailbox string, flags []string, date time.Time, raw []byte) error {
	opts := &imap.AppendOptions{Time: date}
	for _, f := range flags {
		opts.Flags = append(opts.Flags, imap.Flag(f))
	}
	return ic.run(ctx, func() error {
		cmd := ic.c.Append(mailbox, int64(len(raw)), opts)
		if _, err := cmd.Write(raw); err != nil {
			return fmt.Errorf("UID APPEND to %q: %w", mailbox, err)
		}
		if err := cmd.Close(); err != nil {
			return fmt.Errorf("UID APPEND to %q: %w", mailbox, err)
		}
		if _, err := cmd.Wait(); err != nil {
			return fmt.Errorf("UID APPEND to %q: %w", mailbox, err)
		}
		return nil
	})
}

func (ic *imapConn) Noop(ctx context.Context) error {
	return ic.run(ctx, func() error {
		if err := ic.c.Noop().Wait(); err != nil {
			return fmt.Errorf("NOOP: %w", err)
		}
		return nil
	})
}

func (ic *imapConn) Close() error { return ic.c.Close() }

// run executes fn (one or more blocking IMAP commands) and gives up when ctx
// ends: the connection is closed, which makes any blocked command fail.
func (ic *imapConn) run(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = ic.c.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// The command never returned even after the connection closed;
			// abandon it rather than block the caller.
		}
		return ctx.Err()
	}
}

// numSetUIDs expands a UID set returned by the server into a slice.
func numSetUIDs(ns imap.NumSet) []uint32 {
	set, ok := ns.(imap.UIDSet)
	if !ok {
		return nil
	}
	nums, ok := set.Nums()
	if !ok {
		return nil
	}
	out := make([]uint32, 0, len(nums))
	for _, n := range nums {
		out = append(out, uint32(n))
	}
	return out
}

// uidSet builds a compact UID set: sorted, with consecutive UIDs coalesced
// into ranges so large selections stay short on the wire.
func uidSet(uids []uint32) imap.UIDSet {
	if len(uids) == 0 {
		return imap.UIDSet{}
	}
	sorted := make([]uint32, len(uids))
	copy(sorted, uids)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	var set imap.UIDSet
	start, prev := sorted[0], sorted[0]
	for _, u := range sorted[1:] {
		if u == prev+1 {
			prev = u
			continue
		}
		set.AddRange(imap.UID(start), imap.UID(prev))
		start, prev = u, u
	}
	set.AddRange(imap.UID(start), imap.UID(prev))
	return set
}
