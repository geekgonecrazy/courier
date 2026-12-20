package mailsync

import (
	"context"
	"io"
	"sort"
	"testing"
	"time"
)

// fakeConn is an in-memory Conn with CONDSTORE bookkeeping, to test the
// engine's CONDSTORE paths (the go-imap test server has no CONDSTORE).

type fakeMsg struct {
	raw    string
	flags  []string
	modseq uint64
}

type fakeConn struct {
	caps         []string
	msgs         map[uint32]*fakeMsg
	nextUID      uint32
	modseq       uint64
	validity     uint32
	searches     int
	flagFetches  int
	lastSince    uint64
	flagFetchAll bool
	stores       int
	// noModSeq simulates a server that advertises CONDSTORE but reports
	// no HIGHESTMODSEQ.
	noModSeq bool
}

func newFakeConn() *fakeConn {
	return &fakeConn{caps: []string{"IMAP4rev1", "CONDSTORE", "UIDPLUS"}, msgs: map[uint32]*fakeMsg{}, nextUID: 1, validity: 7}
}

func (f *fakeConn) add(raw string, flags ...string) uint32 {
	f.modseq++
	uid := f.nextUID
	f.nextUID++
	f.msgs[uid] = &fakeMsg{raw: raw, flags: flags, modseq: f.modseq}
	return uid
}

func (f *fakeConn) setFlags(uid uint32, flags ...string) {
	f.modseq++
	f.msgs[uid].flags = flags
	f.msgs[uid].modseq = f.modseq
}

func (f *fakeConn) Capabilities() []string { return f.caps }

func (f *fakeConn) ListFolders(ctx context.Context) ([]FolderInfo, error) {
	return []FolderInfo{{Name: "INBOX", Delimiter: "/"}}, nil
}

func (f *fakeConn) Select(ctx context.Context, mailbox string, condstore bool) (*MailboxStatus, error) {
	if !condstore {
		return nil, io.EOF // the engine must select with CONDSTORE when advertised
	}
	highest := f.modseq
	if f.noModSeq {
		highest = 0
	}
	return &MailboxStatus{Name: mailbox, UIDValidity: f.validity, UIDNext: f.nextUID, NumMessages: uint32(len(f.msgs)), HighestModSeq: highest}, nil
}

func (f *fakeConn) SearchUIDs(ctx context.Context) ([]uint32, error) {
	f.searches++
	out := make([]uint32, 0, len(f.msgs))
	for uid := range f.msgs {
		out = append(out, uid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (f *fakeConn) FetchMessages(ctx context.Context, uids []uint32) ([]FetchedMessage, error) {
	out := make([]FetchedMessage, 0, len(uids))
	for _, uid := range uids {
		m := f.msgs[uid]
		out = append(out, FetchedMessage{UID: uid, Flags: m.flags, InternalDate: time.Unix(int64(uid), 0).UTC(), Size: int64(len(m.raw)), Raw: []byte(m.raw)})
	}
	return out, nil
}

func (f *fakeConn) FetchFlagChanges(ctx context.Context, uids []uint32, changedSince uint64) ([]FlagUpdate, error) {
	f.flagFetches++
	f.lastSince = changedSince
	if uids == nil {
		f.flagFetchAll = true
		for uid := range f.msgs {
			uids = append(uids, uid)
		}
	}
	var out []FlagUpdate
	for _, uid := range uids {
		if m, ok := f.msgs[uid]; ok && (changedSince == 0 || m.modseq > changedSince) {
			out = append(out, FlagUpdate{UID: uid, Flags: m.flags})
		}
	}
	return out, nil
}

func (f *fakeConn) StoreFlags(ctx context.Context, uid uint32, add bool, flags ...string) error {
	f.stores++
	f.modseq++
	m := f.msgs[uid]
	if add {
		m.flags = append(m.flags, flags...)
	} else {
		m.flags = nil
	}
	m.modseq = f.modseq
	return nil
}

func (f *fakeConn) Move(ctx context.Context, uids []uint32, destMailbox string) (*MoveResult, error) {
	return &MoveResult{}, nil
}
func (f *fakeConn) SearchHeader(ctx context.Context, name, value string) ([]uint32, error) {
	return nil, nil
}
func (f *fakeConn) CreateMailbox(ctx context.Context, name string) error { return nil }
func (f *fakeConn) Append(ctx context.Context, mailbox string, flags []string, date time.Time, raw []byte) error {
	return nil
}
func (f *fakeConn) Noop(ctx context.Context) error { return nil }
func (f *fakeConn) Close() error                   { return nil }

func TestSyncUsesCondstoreToSkipWork(t *testing.T) {
	h := newHarness(t, Config{InitialFetch: 100, BackfillPage: 10})
	conn := newFakeConn()
	for i := 1; i <= 4; i++ {
		conn.add(simpleMsg(i, "condstore body"))
	}
	// Swap the pool's dialer for the fake by replacing the engine's pool dial:
	// the engine dials through Pool.With, so run the sync body directly.
	res := &SyncResult{}
	if err := h.eng.sync(context.Background(), h.account(t), func(context.Context) (Conn, error) { return conn, nil }, res); err != nil {
		t.Fatal(err)
	}
	if res.NewMessages != 4 || res.Backlog != 0 {
		t.Fatalf("first pass = %+v", res)
	}
	// First sync of the folder: no flag scan is needed.
	if conn.flagFetches != 0 {
		t.Fatalf("first pass fetched flags %d times, want 0", conn.flagFetches)
	}

	// Nothing changed: SELECT reports the same HIGHESTMODSEQ, so the pass
	// stops there — no SEARCH, no FETCH.
	searches, fetches := conn.searches, conn.flagFetches
	res = &SyncResult{}
	if err := h.eng.sync(context.Background(), h.account(t), func(context.Context) (Conn, error) { return conn, nil }, res); err != nil {
		t.Fatal(err)
	}
	if !res.Empty() || conn.searches != searches || conn.flagFetches != fetches {
		t.Fatalf("quiet pass did work: %+v (searches %d→%d, flag fetches %d→%d)",
			res, searches, conn.searches, fetches, conn.flagFetches)
	}

	// A flag changed elsewhere: HIGHESTMODSEQ moved, and only messages
	// changed since the last pass come back.
	since := conn.modseq
	conn.setFlags(2, "\\Seen")
	res = &SyncResult{}
	if err := h.eng.sync(context.Background(), h.account(t), func(context.Context) (Conn, error) { return conn, nil }, res); err != nil {
		t.Fatal(err)
	}
	if res.UpdatedFlags != 1 || conn.flagFetches != fetches+1 || conn.lastSince != since || !conn.flagFetchAll {
		t.Fatalf("after a flag change: %+v, flag fetches %+v", res, conn)
	}
	folder := h.folderByName(t, "INBOX")
	msgs := h.list(t, folder.ID)
	for _, m := range msgs {
		if (m.UID == 2) != m.Seen {
			t.Fatalf("flags after sync: uid=%d seen=%v", m.UID, m.Seen)
		}
	}
	if folder.UnreadCount != 3 {
		t.Fatalf("unread = %d, want 3", folder.UnreadCount)
	}

	// New mail bumps the mod-sequence too.
	newUID := conn.add(simpleMsg(9, "new"))
	res = &SyncResult{}
	if err := h.eng.sync(context.Background(), h.account(t), func(context.Context) (Conn, error) { return conn, nil }, res); err != nil {
		t.Fatal(err)
	}
	if res.NewMessages != 1 || len(h.list(t, folder.ID)) != 5 {
		t.Fatalf("after new mail: %+v", res)
	}
	for _, m := range h.list(t, folder.ID) {
		if m.UID == newUID && m.Subject != "Message number 9" {
			t.Fatalf("new message = %+v", m)
		}
	}
}

func TestSyncReusesConnectionAcrossAccountsSeparately(t *testing.T) {
	// The pool keeps one idle connection per account.
	p := NewPool(time.Minute)
	dials := 0
	dial := func(context.Context) (Conn, error) { dials++; return newFakeConn(), nil }
	for i := 0; i < 3; i++ {
		if err := p.With(context.Background(), 1, dial, func(c Conn) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if dials != 1 {
		t.Fatalf("dials = %d, want 1", dials)
	}
	if err := p.With(context.Background(), 2, dial, func(c Conn) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if dials != 2 {
		t.Fatalf("dials = %d, want 2", dials)
	}
	// A failed use drops the connection instead of pooling a broken one.
	if err := p.With(context.Background(), 1, dial, func(c Conn) error { return io.EOF }); err == nil {
		t.Fatal("expected error")
	}
	if err := p.With(context.Background(), 1, dial, func(c Conn) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if dials != 3 {
		t.Fatalf("dials = %d, want 3", dials)
	}
	// Idle connections expire.
	if n := p.CloseIdle(0); n != 2 {
		t.Fatalf("closed %d idle connections, want 2", n)
	}
	p.Close()
}

func TestUidSetCoalescesRanges(t *testing.T) {
	cases := []struct {
		in   []uint32
		want string
	}{
		{nil, ""},
		{[]uint32{5}, "5"},
		{[]uint32{1, 2, 3}, "1:3"},
		{[]uint32{1, 2, 3, 7, 9, 10}, "1:3,7,9:10"},
		{[]uint32{10, 1, 9, 2}, "1:2,9:10"}, // unsorted input
	}
	for _, c := range cases {
		if got := uidSet(c.in).String(); got != c.want {
			t.Errorf("uidSet(%v) = %q, want %q", c.in, got, c.want)
		}
	}
	// A set of 100k consecutive UIDs is one range: short on the wire.
	uids := make([]uint32, 100000)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	if s := uidSet(uids).String(); s != "1:100000" {
		t.Fatalf("large set = %q", s)
	}
}

// A server that advertises CONDSTORE but reports no mod-sequence must not
// trap the engine in the "nothing changed" fast path: flags are then
// fetched in full on every pass, so changes still arrive.
func TestSyncWithoutUsableModSeqStillSyncsFlags(t *testing.T) {
	h := newHarness(t, Config{InitialFetch: 100})
	conn := newFakeConn()
	conn.noModSeq = true
	for i := 1; i <= 3; i++ {
		conn.add(simpleMsg(i, "body"))
	}
	run := func() {
		t.Helper()
		res := &SyncResult{}
		if err := h.eng.sync(context.Background(), h.account(t), func(context.Context) (Conn, error) { return conn, nil }, res); err != nil {
			t.Fatal(err)
		}
	}
	run()
	conn.setFlags(3, "\\Seen")
	fetches := conn.flagFetches
	run()
	// Flags for every present message were fetched (no CHANGEDSINCE filter).
	if conn.flagFetches != fetches+1 || conn.lastSince != 0 {
		t.Fatalf("flags were not fetched in full without a mod-sequence: %+v", conn)
	}
	for _, m := range h.list(t, h.folderByName(t, "INBOX").ID) {
		if (m.UID == 3) != m.Seen {
			t.Fatalf("flag change missed: uid=%d seen=%v", m.UID, m.Seen)
		}
	}
}
