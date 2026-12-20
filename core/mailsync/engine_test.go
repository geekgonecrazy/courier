package mailsync

// End-to-end tests of the sync engine against a real IMAP server: go-imap
// v1's in-memory server. The client is go-imap v2 (imap.go), so these tests
// also prove the two speak the same protocol. All data is synthetic.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"testing"
	"time"

	v1imap "github.com/emersion/go-imap"

	"github.com/geekgonecrazy/courier/core/imaptest"
	"github.com/geekgonecrazy/courier/store"
)

func itoa(n int) string { return strconv.Itoa(n) }

// simpleMsg is a single-part plain-text message.
func simpleMsg(n int, body string) string {
	return "From: Alice Example <alice@example.com>\r\n" +
		"To: Rita Reader <rita@example.com>\r\n" +
		"Cc: carl@example.com\r\n" +
		"Subject: Message number " + itoa(n) + "\r\n" +
		"Date: Tue, 16 Dec 2025 09:15:0" + itoa(n%10) + " +0100\r\n" +
		"Message-ID: <msg-" + itoa(n) + "@example.com>\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		body
}

// pdfBytes is the attachment payload of richMsg.
var pdfBytes = []byte("%PDF-1.7\n%PDF-1.4\n")

// richMsg is multipart/mixed containing a multipart/alternative (text +
// HTML) and a PDF attachment, with RFC 2047-encoded headers.
func richMsg() string {
	from := mime.QEncoding.Encode("utf-8", "Maria Mächado")
	return "From: " + from + " <maria@example.org>\r\n" +
		"To: rita@example.com\r\n" +
		"Subject: =?utf-8?q?R=C3=A9sum=C3=A9_and_a_PDF?=\r\n" +
		"Date: Mon, 15 Dec 2025 18:45:12 -0500\r\n" +
		"Message-ID: <rich-1@example.org>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"outer\"\r\n" +
		"\r\n" +
		"--outer\r\n" +
		"Content-Type: multipart/alternative; boundary=\"inner\"\r\n" +
		"\r\n" +
		"--inner\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" +
		"Here is the r=C3=A9sum=C3=A9 you asked for.\r\n" +
		"Second line of the body.\r\n" +
		"--inner\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<html><body><p>Here is the <b>résumé</b> you asked for.</p><script>alert(1)</script></body></html>\r\n" +
		"--inner--\r\n" +
		"--outer\r\n" +
		"Content-Type: application/pdf; name=\"resume.pdf\"\r\n" +
		"Content-Disposition: attachment; filename=\"resume.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" +
		base64.StdEncoding.EncodeToString(pdfBytes) + "\r\n" +
		"--outer--\r\n"
}

func TestSyncFirstFetchThenBackfill(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	for i := 1; i <= 6; i++ {
		h.ts.Add(inbox, simpleMsg(i, "Body of message "+itoa(i)+". Words like invoice and receipt."))
	}
	h.ts.Add(inbox, richMsg())

	// First pass: only the newest InitialFetch (3) messages, plus folder
	// discovery and account bookkeeping.
	res := h.sync(t)
	if res.Folders != 3 { // INBOX, Sent, Archive
		t.Fatalf("folders synced = %d, want 3", res.Folders)
	}
	// The first pass also fits in one backfill page.
	if res.NewMessages != 3 || res.Backfilled != 2 || res.Backlog != 2 {
		t.Fatalf("first pass = %+v, want 3 new, 2 backfilled, 2 in backlog", res)
	}
	inboxFolder := h.folderByName(t, "INBOX")
	if inboxFolder.Kind != int32(KindInbox) || inboxFolder.TotalCount != 5 || inboxFolder.UnreadCount != 5 {
		t.Fatalf("INBOX after first pass: %+v", inboxFolder)
	}
	if inboxFolder.BackfillDone {
		t.Fatal("INBOX marked backfill-done with older messages pending")
	}
	msgs := h.list(t, inboxFolder.ID)
	if len(msgs) != 5 || msgs[0].Subject != "Résumé and a PDF" || msgs[1].Subject != "Message number 6" ||
		msgs[4].Subject != "Message number 3" {
		t.Fatalf("after first pass = %v", subjects(msgs))
	}
	acct := h.account(t)
	if acct.LastSyncAt == nil || acct.LastError != "" || acct.Syncing || !acct.InitialSyncDone {
		t.Fatalf("account after sync: %+v", acct)
	}

	// The rich message: decoded headers, both bodies, the attachment, the
	// raw bytes and the content hash.
	rich := msgs[0]
	if rich.From == nil || rich.From.Name != "Maria Mächado" || rich.From.Email != "maria@example.org" {
		t.Fatalf("from = %+v", rich.From)
	}
	if rich.MessageID != "rich-1@example.org" || rich.Size != int64(len(richMsg())) {
		t.Fatalf("message-id/size = %q / %d", rich.MessageID, rich.Size)
	}
	if len(rich.Attachments) != 1 || rich.Attachments[0].Filename != "resume.pdf" ||
		rich.Attachments[0].ContentType != "application/pdf" || rich.Attachments[0].Size != int64(len(pdfBytes)) {
		t.Fatalf("attachments = %+v", rich.Attachments)
	}
	full, err := h.st.MailMessages().Get(context.Background(), h.user, rich.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(full.BodyText, "Here is the résumé you asked for.") {
		t.Fatalf("text body = %q", full.BodyText)
	}
	// HTML is stored verbatim, scripts included: sanitizing is the client's job.
	if !strings.Contains(full.BodyHTML, "<b>résumé</b>") || !strings.Contains(full.BodyHTML, "<script>alert(1)</script>") {
		t.Fatalf("html body = %q", full.BodyHTML)
	}
	if full.Preview != "Here is the résumé you asked for. Second line of the body." {
		t.Fatalf("preview = %q", full.Preview)
	}
	if got := h.rawOf(t, rich.ID); string(got) != richMsg() {
		t.Fatalf("raw MIME not stored intact: %q", got)
	}
	sum := sha256.Sum256([]byte(richMsg()))
	if got := h.columnOf(t, rich.ID, "sha256"); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 = %q", got)
	}

	// The rest arrives one backfill page per pass.
	res = h.sync(t)
	if res.Backfilled != 2 || res.Backlog != 0 || res.NewMessages != 0 {
		t.Fatalf("second pass = %+v", res)
	}
	if got := len(h.list(t, inboxFolder.ID)); got != 7 {
		t.Fatalf("messages after backfill = %d, want 7", got)
	}
	inboxFolder = h.folderByName(t, "INBOX")
	if !inboxFolder.BackfillDone || inboxFolder.TotalCount != 7 {
		t.Fatalf("INBOX after backfill: %+v", inboxFolder)
	}
	// A quiet pass does nothing.
	if res := h.sync(t); !res.Empty() {
		t.Fatalf("quiet pass should be empty: %+v", res)
	}
	// One connection served every pass (the pool reuses it).
	if d := h.eng.Pool.Dials(); d != 1 {
		t.Fatalf("pool opened %d connections, want 1", d)
	}
}

func TestSyncNewMailFlagsAndRemovals(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	for i := 1; i <= 4; i++ {
		h.ts.Add(inbox, simpleMsg(i, "body "+itoa(i)))
	}
	h.sync(t)
	folder := h.folderByName(t, "INBOX")
	before := h.list(t, folder.ID) // newest first: UIDs 4,3,2,1
	if len(before) != 4 || before[3].UID != 1 || before[0].Seen || before[0].Flagged {
		t.Fatalf("initial state = %+v", before)
	}

	// Another client reads one message and stars another.
	h.ts.SetFlags(inbox, []uint32{1}, v1imap.AddFlags, v1imap.SeenFlag)
	h.ts.SetFlags(inbox, []uint32{2}, v1imap.AddFlags, v1imap.FlaggedFlag, v1imap.AnsweredFlag)
	// New mail arrives (before the expunge: the test backend would reuse
	// the freed UIDs, which real servers never do).
	newUID := h.ts.Add(inbox, simpleMsg(9, "fresh"))
	// It deletes one and moves one to Archive (copy + expunge).
	h.ts.SetFlags(inbox, []uint32{3}, v1imap.AddFlags, v1imap.DeletedFlag)
	h.ts.Copy(inbox, []uint32{4}, "Archive")
	h.ts.SetFlags(inbox, []uint32{4}, v1imap.AddFlags, v1imap.DeletedFlag)
	h.ts.Expunge(inbox)

	res := h.sync(t)
	// One new message in INBOX and the moved copy in Archive.
	if res.NewMessages != 2 || res.UpdatedFlags != 2 || res.Removed != 2 {
		t.Fatalf("sync result = %+v", res)
	}
	after := h.list(t, folder.ID)
	if len(after) != 3 {
		t.Fatalf("present messages = %d, want 3: %v", len(after), subjects(after))
	}
	byUID := map[uint32]*store.MailMessage{}
	for _, m := range after {
		byUID[m.UID] = m
	}
	if m := byUID[1]; m == nil || !m.Seen {
		t.Fatalf("read flag not synced: %+v", m)
	}
	if m := byUID[2]; m == nil || !m.Flagged || !m.Answered || m.Seen {
		t.Fatalf("flagged/answered not synced: %+v", m)
	}
	if m := byUID[newUID]; m == nil || m.Subject != "Message number 9" {
		t.Fatalf("new message missing: %+v", m)
	}

	// Moved/deleted messages keep their rows but are absent.
	stored, err := h.st.MailMessages().StoredUIDs(context.Background(), folder.ID, folder.UIDValidity)
	if err != nil || len(stored) != 5 {
		t.Fatalf("stored uids = %v (%v), want 5", stored, err)
	}
	for _, gone := range []uint32{3, 4} {
		if _, err := h.st.MailMessages().Get(context.Background(), h.user, idOfUID(before, gone)); err == nil {
			t.Fatalf("absent message %d is still returned by Get", gone)
		}
	}
	archive := h.folderByName(t, "Archive")
	if archive.Kind != int32(KindArchive) || archive.TotalCount != 1 {
		t.Fatalf("archive folder = %+v", archive)
	}
	if am := h.list(t, archive.ID); len(am) != 1 || am[0].Subject != "Message number 4" {
		t.Fatalf("archived message = %v", subjects(am))
	}
	if f := h.folderByName(t, "INBOX"); f.UnreadCount != 2 {
		t.Fatalf("unread = %d, want 2", f.UnreadCount)
	}
}

func TestMarkReadSetsSeenOnServerAndLocally(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	h.ts.Add(inbox, simpleMsg(1, "unread one"))
	uid := h.ts.Add(inbox, simpleMsg(2, "unread two"))
	h.sync(t)
	folder := h.folderByName(t, "INBOX")
	var target *store.MailMessage
	for _, m := range h.list(t, folder.ID) {
		if m.UID == uid {
			target = m
		}
	}
	if target == nil || target.Seen {
		t.Fatalf("target = %+v", target)
	}

	if err := h.eng.MarkRead(context.Background(), h.account(t), target); err != nil {
		t.Fatal(err)
	}
	// Locally: seen.
	got, err := h.st.MailMessages().Get(context.Background(), h.user, target.ID)
	if err != nil || !got.Seen {
		t.Fatalf("after MarkRead: %+v (%v)", got, err)
	}
	if f := h.folderByName(t, "INBOX"); f.UnreadCount != 1 {
		t.Fatalf("unread count after mark-read = %d, want 1", f.UnreadCount)
	}
	// On the server: \Seen is set, so Apple Mail and other clients agree.
	flags := h.ts.FlagsOf(inbox, uid)
	seen := false
	for _, f := range flags {
		if f == v1imap.SeenFlag {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("server flags = %v, want \\Seen", flags)
	}
	// A later sync pass doesn't flip it back.
	h.sync(t)
	if f := h.folderByName(t, "INBOX"); f.UnreadCount != 1 {
		t.Fatalf("unread count after sync = %d, want 1", f.UnreadCount)
	}
}

func TestSyncUIDValidityChangeKeepsOldRows(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	for i := 1; i <= 3; i++ {
		h.ts.Add(inbox, simpleMsg(i, "old generation"))
	}
	h.sync(t)
	folder := h.folderByName(t, "INBOX")
	if n := len(h.list(t, folder.ID)); n != 3 {
		t.Fatalf("messages = %d", n)
	}
	oldIDs := ids(h.list(t, folder.ID))

	// The server recreates the mailbox: same UIDs, different messages.
	h.ts.SetValidity(2)
	inbox.Messages = nil
	for i := 1; i <= 2; i++ {
		h.ts.Add(inbox, simpleMsg(10+i, "new generation"))
	}
	res := h.sync(t)
	if res.NewMessages != 2 {
		t.Fatalf("after UIDVALIDITY change = %+v", res)
	}
	folder = h.folderByName(t, "INBOX")
	msgs := h.list(t, folder.ID)
	if len(msgs) != 2 || msgs[0].Subject != "Message number 12" || folder.TotalCount != 2 {
		t.Fatalf("new generation = %v", subjects(msgs))
	}
	if folder.UIDValidity != 2 {
		t.Fatalf("uidvalidity = %d, want 2", folder.UIDValidity)
	}
	// The old messages are kept (absent), not deleted.
	stored, err := h.st.MailMessages().StoredUIDs(context.Background(), folder.ID, 1)
	if err != nil || len(stored) != 3 {
		t.Fatalf("old generation rows = %v (%v), want 3 kept", stored, err)
	}
	for _, id := range oldIDs {
		if _, err := h.st.MailMessages().Get(context.Background(), h.user, id); err == nil {
			t.Fatalf("old message %d is still present", id)
		}
	}
	// Search only sees the current generation.
	hits, _, err := h.st.MailMessages().Search(context.Background(), h.user, store.MessageSearchFilter{Query: "generation", Limit: 10})
	if err != nil || len(hits) != 2 {
		t.Fatalf("search hits = %v (%v)", subjects(hits), err)
	}
}

func TestSyncFailureIsRecorded(t *testing.T) {
	h := newHarness(t, smallConfig())
	h.ts.Add(h.ts.Mailbox("INBOX"), simpleMsg(1, "x"))

	// A wrong password: the pass fails and the reason lands on the account.
	acct := h.account(t)
	bad, err := h.eng.Secrets.Encrypt([]byte("wrong-password"))
	if err != nil {
		t.Fatal(err)
	}
	patch := store.MailAccountPatch{Label: acct.Label, Host: acct.Host, Port: acct.Port, TLSMode: acct.TLSMode,
		Username: acct.Username, Enabled: true, PasswordEnc: bad}
	if err := h.st.MailAccounts().Update(context.Background(), h.user, h.acct, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Sync(context.Background(), h.acct); err == nil {
		t.Fatal("sync with a wrong password should fail")
	}
	acct = h.account(t)
	if acct.LastError == "" || acct.LastSyncAt == nil {
		t.Fatalf("failure not recorded: %+v", acct)
	}
	if strings.Contains(acct.LastError, "wrong-password") {
		t.Fatalf("error message leaks the password: %q", acct.LastError)
	}
	if acct.Syncing {
		t.Fatal("account stuck in syncing state after a failure")
	}

	// A disabled account is never synced.
	patch.Enabled, patch.PasswordEnc = false, ""
	if err := h.st.MailAccounts().Update(context.Background(), h.user, h.acct, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Sync(context.Background(), h.acct); err != ErrAccountDisabled {
		t.Fatalf("disabled account: err = %v", err)
	}
	if _, err := h.eng.Sync(context.Background(), 9999); err == nil {
		t.Fatal("unknown account should fail")
	}
}

func TestTestConnectionAndSearch(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	h.ts.Add(inbox, simpleMsg(1, "Please pay invoice 42 soon"))
	h.ts.Add(inbox, simpleMsg(2, "Lunch tomorrow?"))
	h.sync(t)

	count, caps, err := h.eng.TestConnection(context.Background(), h.account(t))
	if err != nil || count != 3 || len(caps) == 0 {
		t.Fatalf("TestConnection = %d folders, %v caps, err %v", count, caps, err)
	}

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"invoice", 1}, // whole word
		{"invo", 1},    // prefix
		{"INV", 1},     // case-insensitive
		{"lunch tomorrow", 1},
		{"invoice lunch", 0}, // terms are ANDed
		{"nothing-matches", 0},
		{`"*) OR (a`, 0}, // FTS5 syntax in the query is inert
		{`***(`, 0},
	} {
		hits, _, err := h.st.MailMessages().Search(context.Background(), h.user, store.MessageSearchFilter{Query: tc.query, Limit: 10})
		if err != nil {
			t.Fatalf("search %q: %v", tc.query, err)
		}
		if len(hits) != tc.want {
			t.Errorf("search %q = %d hits (%v), want %d", tc.query, len(hits), subjects(hits), tc.want)
		}
	}
}

// TestMoveAndFallback moves messages with UID MOVE, then with the COPY +
// \Deleted + EXPUNGE sequence used when a server rejects MOVE.
func TestMoveAndFallback(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	for i := 1; i <= 4; i++ {
		h.ts.Add(inbox, simpleMsg(i, "to move"))
	}
	h.sync(t)
	folder := h.folderByName(t, "INBOX")
	acct := h.account(t)
	firstTwo := func() []uint32 {
		return []uint32{inbox.Messages[0].Uid, inbox.Messages[1].Uid}
	}

	if err := h.eng.Move(context.Background(), acct, folder, folder.UIDValidity, firstTwo(), "Archive"); err != nil {
		t.Fatalf("UID MOVE: %v", err)
	}
	if n := len(h.ts.Mailbox("Archive").Messages); n != 2 {
		t.Fatalf("archive after UID MOVE = %d, want 2", n)
	}

	// Force the fallback path on a raw connection.
	cfg, err := h.eng.connConfig(acct)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ic := conn.(*imapConn)
	if _, err := ic.c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ic.moveWithFallback(context.Background(), uidSet(firstTwo()), "Archive", false); err != nil {
		t.Fatalf("COPY+EXPUNGE fallback: %v", err)
	}
	if n := len(h.ts.Mailbox("Archive").Messages); n != 4 {
		t.Fatalf("archive after fallback = %d, want 4", n)
	}
	if n := len(inbox.Messages); n != 0 {
		t.Fatalf("inbox after moves = %d, want 0", n)
	}
}

// --- helpers ---

func subjects(msgs []*store.MailMessage) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Subject)
	}
	return out
}

func ids(msgs []*store.MailMessage) []int64 {
	out := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

func idOfUID(msgs []*store.MailMessage, uid uint32) int64 {
	for _, m := range msgs {
		if m.UID == uid {
			return m.ID
		}
	}
	return 0
}

// TestMoveMessageMovesOnServerAndKeepsItsID files one message from the inbox
// into another folder: the move is made on the mail server, the stored row
// follows it under its new UID without changing ID, and a later sync does not
// store a second copy.
func TestMoveMessageMovesOnServerAndKeepsItsID(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	inbox := h.ts.Mailbox("INBOX")
	archive := h.ts.Mailbox("Archive")
	for i := 1; i <= 3; i++ {
		h.ts.Add(inbox, simpleMsg(i, "to file"))
	}
	h.sync(t)
	acct := h.account(t)
	inboxFolder := h.folderByName(t, "INBOX")
	archiveFolder := h.folderByName(t, "Archive")
	list := func(folder *store.MailFolder) []*store.MailMessage {
		t.Helper()
		msgs, _, err := h.st.MailMessages().List(ctx, h.user, store.MessageListFilter{FolderID: folder.ID})
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}

	all := list(inboxFolder)
	if len(all) != 3 {
		t.Fatalf("inbox holds %d stored messages, want 3", len(all))
	}
	target := all[2] // the listing is newest first, so this is the oldest
	if err := h.eng.MoveMessage(ctx, acct, target, archiveFolder); err != nil {
		t.Fatalf("MoveMessage: %v", err)
	}

	if n := len(archive.Messages); n != 1 {
		t.Fatalf("archive on the server holds %d messages, want 1", n)
	}
	if n := len(inbox.Messages); n != 2 {
		t.Fatalf("inbox on the server holds %d messages, want 2", n)
	}
	filed := list(archiveFolder)
	if len(filed) != 1 || filed[0].ID != target.ID || filed[0].Subject != target.Subject {
		t.Fatalf("stored copy in the destination = %+v, want the moved message with ID %d", filed, target.ID)
	}
	if n := len(list(inboxFolder)); n != 2 {
		t.Fatalf("stored inbox holds %d messages after the move, want 2", n)
	}

	h.sync(t)
	filed = list(archiveFolder)
	if len(filed) != 1 || filed[0].ID != target.ID {
		t.Fatalf("after a sync the destination holds %+v, want one copy with ID %d", ids(filed), target.ID)
	}
	if n := len(list(inboxFolder)); n != 2 {
		t.Fatalf("after a sync the stored inbox holds %d messages, want 2", n)
	}

	// Moving it to the folder it is already in is refused without touching
	// the server.
	if err := h.eng.MoveMessage(ctx, acct, filed[0], archiveFolder); !errors.Is(err, ErrSameFolder) {
		t.Fatalf("moving to the same folder gave %v, want ErrSameFolder", err)
	}

	// A message deleted on the server since the last sync cannot be moved.
	remaining := list(inboxFolder)
	gone := remaining[0]
	h.ts.SetFlags(inbox, []uint32{gone.UID}, v1imap.AddFlags, v1imap.DeletedFlag)
	h.ts.Expunge(inbox)
	if err := h.eng.MoveMessage(ctx, acct, gone, archiveFolder); !errors.Is(err, ErrMessageGone) {
		t.Fatalf("moving a deleted message gave %v, want ErrMessageGone", err)
	}
}

// reportingConn stands in for a server with UIDPLUS (iCloud, for one): its
// move reply says where each message landed, so no search is needed.
type reportingConn struct{ *fakeConn }

func (c *reportingConn) Select(ctx context.Context, mailbox string, condstore bool) (*MailboxStatus, error) {
	return &MailboxStatus{Name: mailbox, UIDValidity: c.validity, UIDNext: c.nextUID, NumMessages: uint32(len(c.msgs))}, nil
}

func (c *reportingConn) Move(ctx context.Context, uids []uint32, destMailbox string) (*MoveResult, error) {
	if destMailbox != "Archive" {
		return nil, fmt.Errorf("unexpected destination %q", destMailbox)
	}
	return &MoveResult{UIDValidity: 11, NewUIDs: map[uint32]uint32{41: 7}}, nil
}

func (c *reportingConn) SearchHeader(ctx context.Context, name, value string) ([]uint32, error) {
	return nil, errors.New("the server already reported where the message landed")
}

// TestMoveMessageUsesReportedUIDs checks the path taken with servers that
// report a moved message's new UID: that UID is stored as given.
func TestMoveMessageUsesReportedUIDs(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	folders, err := h.st.MailFolders().SyncList(ctx, h.acct, []store.FolderSpec{
		{Name: "INBOX", Delimiter: "/", Kind: 1}, {Name: "Archive", Delimiter: "/", Kind: 5},
	})
	if err != nil || len(folders) != 2 {
		t.Fatalf("folders = %v (%v)", folders, err)
	}
	message := &store.MailMessage{
		AccountID: h.acct, FolderID: folders[0].ID, UIDValidity: 7, UID: 41,
		MessageID: "<msg-41@example.com>", Subject: "Reported", Preview: "p", BodyText: "b",
		From: &store.MailAddress{Name: "Alice", Email: "alice@example.com"}, Participants: "Alice <alice@example.com>",
		InternalAt: time.Now(), Present: true,
	}
	if err := h.st.MailMessages().Upsert(ctx, message); err != nil {
		t.Fatal(err)
	}
	stored, _, err := h.st.MailMessages().List(ctx, h.user, store.MessageListFilter{FolderID: folders[0].ID})
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored messages = %d (%v), want 1", len(stored), err)
	}
	target := stored[0]

	conn := &reportingConn{fakeConn: newFakeConn()}
	conn.nextUID = 41 // the message being moved has UID 41 in its folder
	conn.add(simpleMsg(41, "x"))
	dial := func(context.Context) (Conn, error) { return conn, nil }
	if err := h.eng.moveMessage(ctx, h.account(t), target, folders[1], dial); err != nil {
		t.Fatalf("moveMessage: %v", err)
	}

	moved, err := h.st.MailMessages().GetForSync(ctx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != target.ID || moved.FolderID != folders[1].ID || moved.UID != 7 || moved.UIDValidity != 11 || !moved.Present {
		t.Fatalf("stored row after the move = id %d folder %d uid %d validity %d present %v; want the same ID in folder %d with uid 7 and validity 11",
			moved.ID, moved.FolderID, moved.UID, moved.UIDValidity, moved.Present, folders[1].ID)
	}
	if rows, _, err := h.st.MailMessages().List(ctx, h.user, store.MessageListFilter{FolderID: folders[0].ID}); err != nil || len(rows) != 0 {
		t.Fatalf("the source folder still lists %d messages (%v)", len(rows), err)
	}
}

// TestMoveMessagesBatch files several messages from different folders of an
// account into one folder in a single pass; each keeps its ID, the source
// folders are left with what did not move, and a message that cannot move
// does not stop the rest.
func TestMoveMessagesBatch(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	inbox := h.ts.Mailbox("INBOX")
	archive := h.ts.Mailbox("Archive")
	work := h.ts.Mailbox("Work")
	for i := 1; i <= 3; i++ {
		h.ts.Add(inbox, simpleMsg(i, "to file"))
	}
	for i := 10; i <= 11; i++ {
		h.ts.Add(archive, simpleMsg(i, "archived"))
	}
	h.sync(t)
	acct := h.account(t)
	inboxFolder := h.folderByName(t, "INBOX")
	archiveFolder := h.folderByName(t, "Archive")
	workFolder := h.folderByName(t, "Work")

	inboxMsgs := h.list(t, inboxFolder.ID) // newest first
	archiveMsgs := h.list(t, archiveFolder.ID)
	if len(inboxMsgs) != 3 || len(archiveMsgs) != 2 {
		t.Fatalf("seeded inbox %d / archive %d, want 3 and 2", len(inboxMsgs), len(archiveMsgs))
	}
	// Mixed source folders, in an order that is not folder order.
	want := []*store.MailMessage{inboxMsgs[0], archiveMsgs[0], inboxMsgs[2]}
	outcomes := h.eng.MoveMessages(ctx, acct, want, workFolder)
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %d, want %d", len(outcomes), len(want))
	}
	for i, o := range outcomes {
		if o.Err != nil || o.MessageID != want[i].ID {
			t.Fatalf("outcome %d = %+v, want message %d moved", i, o, want[i].ID)
		}
	}
	if n := len(work.Messages); n != 3 {
		t.Fatalf("work on the server holds %d messages, want 3", n)
	}
	if n := len(inbox.Messages); n != 1 {
		t.Fatalf("inbox on the server holds %d messages, want 1", n)
	}
	if n := len(archive.Messages); n != 1 {
		t.Fatalf("archive on the server holds %d messages, want 1", n)
	}
	filed := h.list(t, workFolder.ID)
	if len(filed) != 3 || len(h.list(t, inboxFolder.ID)) != 1 || len(h.list(t, archiveFolder.ID)) != 1 {
		t.Fatalf("stored rows: work %d, inbox %d, archive %d; want 3, 1, 1",
			len(filed), len(h.list(t, inboxFolder.ID)), len(h.list(t, archiveFolder.ID)))
	}
	filedIDs := map[int64]bool{}
	for _, m := range filed {
		filedIDs[m.ID] = true
	}
	for _, m := range want {
		if !filedIDs[m.ID] {
			t.Fatalf("message %d is not in the destination with its ID kept", m.ID)
		}
	}

	// The next sync leaves the move alone: no duplicates in either place.
	h.sync(t)
	if len(h.list(t, workFolder.ID)) != 3 || len(h.list(t, inboxFolder.ID)) != 1 || len(h.list(t, archiveFolder.ID)) != 1 {
		t.Fatalf("after sync: work %d, inbox %d, archive %d; want 3, 1, 1",
			len(h.list(t, workFolder.ID)), len(h.list(t, inboxFolder.ID)), len(h.list(t, archiveFolder.ID)))
	}
	if len(work.Messages) != 3 {
		t.Fatalf("after sync work on the server holds %d messages, want 3", len(work.Messages))
	}

	// Already in the destination: the refused message does not stop the
	// other one, which moves.
	alreadyMoved := h.list(t, workFolder.ID)[0]
	remainingInbox := inboxMsgs[1]
	outcomes = h.eng.MoveMessages(ctx, acct, []*store.MailMessage{alreadyMoved, remainingInbox}, workFolder)
	if len(outcomes) != 2 || !errors.Is(outcomes[0].Err, ErrSameFolder) || outcomes[1].Err != nil {
		t.Fatalf("partial outcomes = [%v, %v], want ErrSameFolder then a move", outcomes[0].Err, outcomes[1].Err)
	}
	if _, err := h.st.MailMessages().GetForSync(ctx, remainingInbox.ID); err != nil {
		t.Fatal(err)
	}
	movedRow, _ := h.st.MailMessages().GetForSync(ctx, remainingInbox.ID)
	if movedRow.FolderID != workFolder.ID || !movedRow.Present {
		t.Fatalf("second message row = folder %d present %v, want folder %d", movedRow.FolderID, movedRow.Present, workFolder.ID)
	}

	// A folder whose UIDVALIDITY changed on the server fails its messages
	// without touching the server's contents.
	remainingArchive := archiveMsgs[1]
	h.ts.SetValidity(2)
	outcomes = h.eng.MoveMessages(ctx, acct, []*store.MailMessage{remainingArchive}, workFolder)
	h.ts.SetValidity(1)
	if len(outcomes) != 1 || outcomes[0].Err == nil || !strings.Contains(outcomes[0].Err.Error(), "changed on the server") {
		t.Fatalf("changed folder outcome = %v, want a UIDVALIDITY error", outcomes[0].Err)
	}
	if n := len(archive.Messages); n != 1 {
		t.Fatalf("archive after the refused move holds %d messages, want 1", n)
	}

	// A message deleted on the server since the last sync is reported gone.
	h.ts.SetFlags(archive, []uint32{remainingArchive.UID}, v1imap.AddFlags, v1imap.DeletedFlag)
	h.ts.Expunge(archive)
	outcomes = h.eng.MoveMessages(ctx, acct, []*store.MailMessage{remainingArchive}, workFolder)
	if len(outcomes) != 1 || !errors.Is(outcomes[0].Err, ErrMessageGone) {
		t.Fatalf("deleted message outcome = %v, want ErrMessageGone", outcomes[0].Err)
	}

	// No messages: no outcomes.
	if outcomes := h.eng.MoveMessages(ctx, acct, nil, workFolder); len(outcomes) != 0 {
		t.Fatalf("empty batch = %d outcomes", len(outcomes))
	}
}

// batchReportingConn stands in for a server with UIDPLUS that reports the
// destination UID of every moved message.
type batchReportingConn struct{ *fakeConn }

func (c *batchReportingConn) Select(ctx context.Context, mailbox string, condstore bool) (*MailboxStatus, error) {
	if mailbox == "Archive" {
		return &MailboxStatus{Name: mailbox, UIDValidity: 11, UIDNext: 10}, nil
	}
	return &MailboxStatus{Name: mailbox, UIDValidity: c.validity, UIDNext: c.nextUID, NumMessages: uint32(len(c.msgs))}, nil
}

func (c *batchReportingConn) Move(ctx context.Context, uids []uint32, destMailbox string) (*MoveResult, error) {
	return &MoveResult{UIDValidity: 11, NewUIDs: map[uint32]uint32{41: 7, 42: 8}}, nil
}

func (c *batchReportingConn) SearchHeader(ctx context.Context, name, value string) ([]uint32, error) {
	return nil, errors.New("the server already reported where the messages landed")
}

// TestMoveMessagesUsesReportedUIDs checks the batch path on servers that
// report where each moved message landed: every new UID is stored as given.
func TestMoveMessagesUsesReportedUIDs(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	folders, err := h.st.MailFolders().SyncList(ctx, h.acct, []store.FolderSpec{
		{Name: "INBOX", Delimiter: "/", Kind: 1}, {Name: "Archive", Delimiter: "/", Kind: 5},
	})
	if err != nil || len(folders) != 2 {
		t.Fatalf("folders = %v (%v)", folders, err)
	}
	var targets []*store.MailMessage
	for _, uid := range []uint32{41, 42} {
		m := &store.MailMessage{
			AccountID: h.acct, FolderID: folders[0].ID, UIDValidity: 7, UID: uid,
			MessageID: "<msg-" + itoa(int(uid)) + "@example.com>", Subject: "Reported " + itoa(int(uid)),
			Preview: "p", BodyText: "b", From: &store.MailAddress{Name: "Alice", Email: "alice@example.com"},
			Participants: "Alice <alice@example.com>", InternalAt: time.Unix(int64(uid), 0).UTC(), Present: true,
		}
		if err := h.st.MailMessages().Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
		stored, _, err := h.st.MailMessages().List(ctx, h.user, store.MessageListFilter{FolderID: folders[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range stored {
			if s.UID == uid {
				targets = append(targets, s)
			}
		}
	}
	if len(targets) != 2 {
		t.Fatalf("stored targets = %d, want 2", len(targets))
	}

	conn := &batchReportingConn{fakeConn: newFakeConn()}
	conn.nextUID = 41 // the stored messages being moved are UIDs 41 and 42
	conn.add(simpleMsg(41, "x"))
	conn.add(simpleMsg(42, "y"))
	dial := func(context.Context) (Conn, error) { return conn, nil }
	outcomes := h.eng.moveMessages(ctx, h.account(t), targets, folders[1], dial)
	for i, o := range outcomes {
		if o.Err != nil {
			t.Fatalf("outcome %d: %v", i, o.Err)
		}
	}
	for i, uid := range []uint32{7, 8} {
		moved, err := h.st.MailMessages().GetForSync(ctx, targets[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		if moved.FolderID != folders[1].ID || moved.UID != uid || moved.UIDValidity != 11 || !moved.Present {
			t.Fatalf("message %d row after move = folder %d uid %d validity %d present %v; want folder %d uid %d validity 11",
				i, moved.FolderID, moved.UID, moved.UIDValidity, moved.Present, folders[1].ID, uid)
		}
	}
	if rows, _, err := h.st.MailMessages().List(ctx, h.user, store.MessageListFilter{FolderID: folders[0].ID}); err != nil || len(rows) != 0 {
		t.Fatalf("the source folder still lists %d messages (%v)", len(rows), err)
	}
}

// TestAppendToSent files a copy of an outgoing message in the Sent folder on
// the server; the next sync pass stores it in the mailbox.
func TestAppendToSent(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	h.sync(t)
	acct := h.account(t)
	raw := []byte("From: alice@example.com\r\nTo: bob@example.com\r\nSubject: Sent copy\r\n\r\nhello there\r\n")
	if err := h.eng.AppendToSent(ctx, acct, raw); err != nil {
		t.Fatalf("AppendToSent: %v", err)
	}
	if n := len(h.ts.Mailbox("Sent").Messages); n != 1 {
		t.Fatalf("Sent on the server holds %d messages, want 1", n)
	}
	h.sync(t)
	sentFolder := h.folderByName(t, "Sent")
	msgs := h.list(t, sentFolder.ID)
	if len(msgs) != 1 || msgs[0].Subject != "Sent copy" {
		t.Fatalf("stored Sent messages = %v, want the appended copy", subjects(msgs))
	}

	// An account with no folders yet has no Sent folder to append to.
	emptyID, err := h.st.MailAccounts().Create(ctx, &store.MailAccount{
		UserID: h.user, Label: "empty", Host: h.ts.Host(), Port: h.ts.Port(), TLSMode: int32(TLSModeNone),
		Username: imaptest.Username, PasswordEnc: acct.PasswordEnc, Enabled: true, CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := h.st.MailAccounts().GetForSync(ctx, emptyID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.eng.AppendToSent(ctx, empty, raw); !errors.Is(err, ErrNoSentFolder) {
		t.Fatalf("AppendToSent without a Sent folder = %v, want ErrNoSentFolder", err)
	}
}

// TestCreateFolderCreatesItOnServerAndStoresIt creates a folder, nests one
// under it, and checks the refusals that never reach the server.
func TestCreateFolderCreatesItOnServerAndStoresIt(t *testing.T) {
	h := newHarness(t, smallConfig())
	ctx := context.Background()
	acct := h.account(t)

	folder, err := h.eng.CreateFolder(ctx, acct, "Receipts")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	stored := h.folderByName(t, "Receipts")
	if stored.ID != folder.ID || !stored.Present {
		t.Fatalf("stored folder = %+v, want the created folder (%d) to be present", stored, folder.ID)
	}

	// A later sync still lists it, because it is on the server.
	h.sync(t)
	if stored = h.folderByName(t, "Receipts"); stored.ID != folder.ID || !stored.Present {
		t.Fatalf("after a sync the folder is %+v, want it present with ID %d", stored, folder.ID)
	}

	if _, err := h.eng.CreateFolder(ctx, acct, "Receipts"); !errors.Is(err, ErrFolderExists) {
		t.Fatalf("creating the same folder again gave %v, want ErrFolderExists", err)
	}

	nested, err := h.eng.CreateFolder(ctx, acct, "Receipts/2026")
	if err != nil || nested.Name != "Receipts/2026" {
		t.Fatalf("nested folder = %+v (%v), want \"Receipts/2026\"", nested, err)
	}

	for _, name := range []string{"", "INBOX", "inbox", "/Lead", "Receipts//x", "Trailing/", "a%b", "a\tb"} {
		if _, err := h.eng.CreateFolder(ctx, acct, name); err == nil || errors.Is(err, ErrFolderExists) {
			t.Errorf("creating %q gave %v, want the name to be rejected", name, err)
		}
	}
}

// TestMarkUnreadClearsSeenOnServerAndLocally marks a read message unread:
// the flag is removed on the server, so other clients agree, and the folder's
// unread count follows.
func TestMarkUnreadClearsSeenOnServerAndLocally(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	uid := h.ts.Add(inbox, simpleMsg(1, "read one"), v1imap.SeenFlag)
	h.sync(t)
	target := h.list(t, h.folderByName(t, "INBOX").ID)[0]
	if target.UID != uid || !target.Seen {
		t.Fatalf("target = %+v, want the seen message", target)
	}

	if err := h.eng.MarkUnread(context.Background(), h.account(t), target); err != nil {
		t.Fatal(err)
	}
	got, err := h.st.MailMessages().Get(context.Background(), h.user, target.ID)
	if err != nil || got.Seen {
		t.Fatalf("after MarkUnread: seen = %v (%v), want false", got.Seen, err)
	}
	if f := h.folderByName(t, "INBOX"); f.UnreadCount != 1 {
		t.Fatalf("unread count after mark-unread = %d, want 1", f.UnreadCount)
	}
	for _, flag := range h.ts.FlagsOf(inbox, uid) {
		if flag == v1imap.SeenFlag {
			t.Fatal("\\Seen is still set on the server")
		}
	}
}

// TestUnsubscribeMetadataBackfill covers messages stored before unsubscribe
// detection existed: their raw headers are scanned on the next sync, restoring
// their metadata and post-unsubscribe flag.
func TestUnsubscribeMetadataBackfill(t *testing.T) {
	h := newHarness(t, smallConfig())
	inbox := h.ts.Mailbox("INBOX")
	h.ts.Add(inbox, "From: News <news@example.com>\r\n"+
		"To: user@example.com\r\n"+
		"Subject: Old newsletter\r\n"+
		"List-ID: Example News <news.example.com>\r\n"+
		"List-Unsubscribe: <https://example.com/u?token=1>\r\n"+
		"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"+
		"Content-Type: text/plain\r\n\r\nOld body\r\n")
	h.sync(t)
	folder := h.folderByName(t, "INBOX")
	msg := h.list(t, folder.ID)[0]
	if !msg.Unsubscribe.HasUnsubscribe() || !msg.Unsubscribe.OneClick || msg.AfterUnsubscribe {
		t.Fatalf("initial metadata = %+v", msg.Unsubscribe)
	}

	// Simulate a row from before the metadata table existed: it has no
	// unsubscribe metadata row yet, so the next sync must scan its headers.
	if _, err := h.st.DB().Exec(`DELETE FROM mail_message_unsubscribe WHERE message_id = ?`, msg.ID); err != nil {
		t.Fatal(err)
	}
	// A successful unsubscribe from the same list, requested before this
	// message arrived, should be recognized when the row is scanned.
	rec := &store.MailUnsubscribeRecord{
		UserID: h.user, SourceAccountID: h.acct, SourceMessageID: msg.ID,
		ListID: "news.example.com", SenderEmail: "news@example.com",
		Method: "one_click", Target: "https://example.com/u?token=1", Status: "succeeded",
		RequestedAt: msg.InternalAt.Add(-time.Minute),
	}
	if _, err := h.st.MailUnsubscribes().Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}

	h.sync(t)
	got, err := h.st.MailMessages().Get(context.Background(), h.user, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Unsubscribe.HasUnsubscribe() || !got.Unsubscribe.OneClick || got.Unsubscribe.ListID != "news.example.com" {
		t.Fatalf("backfilled unsubscribe metadata = %+v", got.Unsubscribe)
	}
	if !got.AfterUnsubscribe {
		t.Fatal("backfilled message was not flagged as arriving after the unsubscribe")
	}
}
