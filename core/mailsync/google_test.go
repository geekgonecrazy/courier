package mailsync

// Tests for Google (Gmail) accounts: the SASL XOAUTH2 login against the
// in-memory IMAP server standing in for Gmail, and the folder filter. The
// tokens and addresses here are synthetic.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/store"
)

// fakeTokens stands in for the Google token source.
type fakeTokens struct {
	token string
	err   error
	seen  []string // the encrypted refresh tokens it was asked about
}

func (f *fakeTokens) AccessToken(_ context.Context, tokenEnc string) (string, error) {
	f.seen = append(f.seen, tokenEnc)
	return f.token, f.err
}

const googleEmail = "person@example.com"

// addGoogleAccount stores a Google mail account pointing at the test server
// (standing in for imap.gmail.com), with an encrypted refresh token.
func (h *harness) addGoogleAccount(t *testing.T) *store.MailAccount {
	t.Helper()
	enc, err := h.eng.Secrets.Encrypt([]byte("refresh-token-1"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.st.MailAccounts().Create(context.Background(), &store.MailAccount{
		UserID: h.user, Label: googleEmail, Host: h.ts.Host(), Port: h.ts.Port(), TLSMode: int32(TLSModeNone),
		Username: googleEmail, PasswordEnc: enc, Enabled: true, CreatedAt: time.Now(),
		AuthType: store.AuthTypeGoogle, Email: googleEmail, GoogleLink: store.GoogleLink(h.user, googleEmail),
	})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := h.st.MailAccounts().GetForSync(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

// seedGmailMailboxes creates Gmail's folder layout on the test server, with
// one message in each folder and the same message in INBOX and All Mail (as
// Gmail keeps a message under several system folders at once).
func (h *harness) seedGmailMailboxes() {
	for _, name := range []string{"[Gmail]", "[Gmail]/All Mail", "[Gmail]/Sent Mail", "[Gmail]/Drafts", "[Gmail]/Spam",
		"[Gmail]/Trash", "[Gmail]/Starred", "[Gmail]/Important", "[Gmail]/Chats", "Work"} {
		h.ts.Mailbox(name)
	}
	h.ts.Add(h.ts.Mailbox("INBOX"), simpleMsg(1, "In the inbox"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/All Mail"), simpleMsg(1, "In the inbox"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/All Mail"), simpleMsg(2, "Only in All Mail"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Sent Mail"), simpleMsg(3, "Sent"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Drafts"), simpleMsg(4, "Draft"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Spam"), simpleMsg(5, "Spam"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Trash"), simpleMsg(6, "Trashed"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Starred"), simpleMsg(7, "Starred"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Important"), simpleMsg(8, "Important"))
	h.ts.Add(h.ts.Mailbox("[Gmail]/Chats"), simpleMsg(9, "Chat"))
	h.ts.Add(h.ts.Mailbox("Work"), simpleMsg(10, "Work label"))
}

// accountOf loads a mail account by id, without an ownership check.
func accountOf(t *testing.T, h *harness, id int64) *store.MailAccount {
	t.Helper()
	a, err := h.st.MailAccounts().GetForSync(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// foldersOf lists the present folders of one account of the harness.
func foldersOf(t *testing.T, h *harness, accountID int64) []*store.MailFolder {
	t.Helper()
	fs, err := h.st.MailFolders().List(context.Background(), h.user, accountID)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestXOAuth2Response(t *testing.T) {
	want := "user=person@example.com\x01auth=Bearer ya29.token\x01\x01"
	if got := string(xoauth2Response("person@example.com", "ya29.token")); got != want {
		t.Fatalf("XOAUTH2 response = %q, want %q", got, want)
	}
	c := newXOAuth2Client("person@example.com", "ya29.token")
	mech, ir, err := c.Start()
	if err != nil || mech != "XOAUTH2" || string(ir) != want {
		t.Fatalf("Start = %q, %q, %v", mech, ir, err)
	}
	// A refused token: answer Google's challenge with an empty response.
	if resp, err := c.Next([]byte(`{"status":"401"}`)); err != nil || len(resp) != 0 || c.refusal != `{"status":"401"}` {
		t.Fatalf("Next = %q, %v (refusal %q)", resp, err, c.refusal)
	}
	if _, _, err := newXOAuth2Client("", "token").Start(); err == nil {
		t.Fatal("XOAUTH2 without a username was accepted")
	}
}

func TestGoogleAccountSyncsWithXOAUTH2(t *testing.T) {
	h := newHarness(t, smallConfig())
	acct := h.addGoogleAccount(t)
	h.seedGmailMailboxes()
	h.ts.EnableXOAUTH2(googleEmail, "access-token-1")
	tokens := &fakeTokens{token: "access-token-1"}
	h.eng.Tokens = tokens

	res, err := h.eng.Sync(context.Background(), acct.ID)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// Six folders of our own plus "Sent" and "Archive", which the test
	// server always starts with (ordinary folders, synced like a user label).
	if res.Folders != 8 || res.NewMessages != 6 {
		t.Fatalf("sync result = %+v, want 8 folders and 6 messages", res)
	}
	if a := accountOf(t, h, acct.ID); a.LastError != "" || !a.InitialSyncDone {
		t.Fatalf("account after sync = %+v", a)
	}

	// Logged in once, with SASL XOAUTH2 and the access token the token
	// source produced from the encrypted refresh token; never with a password.
	attempts := h.ts.XOAUTH2Attempts()
	want := "user=" + googleEmail + "\x01auth=Bearer access-token-1\x01\x01"
	if len(attempts) != 1 || !attempts[0].OK || attempts[0].Response != want {
		t.Fatalf("XOAUTH2 attempts = %+v, want one accepted %q", attempts, want)
	}
	if h.ts.Logins() != 0 {
		t.Fatalf("the Google account used a password login (%d times)", h.ts.Logins())
	}
	if len(tokens.seen) != 1 || tokens.seen[0] != acct.PasswordEnc || tokens.seen[0] == "refresh-token-1" {
		t.Fatalf("the token source was asked about %q, want the account's encrypted refresh token", tokens.seen)
	}

	// Gmail's system folders are left out; what remains is classified.
	folders := foldersOf(t, h, acct.ID)
	kinds := map[string]int32{}
	for _, f := range folders {
		kinds[f.Name] = f.Kind
	}
	for name, want := range map[string]FolderKind{
		"INBOX": KindInbox, "[Gmail]/Sent Mail": KindSent, "[Gmail]/Drafts": KindDrafts,
		"[Gmail]/Spam": KindJunk, "[Gmail]/Trash": KindTrash, "Work": KindOther,
	} {
		if got, ok := kinds[name]; !ok || got != int32(want) {
			t.Errorf("folder %q: present = %v, kind = %d; want kind %d", name, ok, got, want)
		}
	}
	for _, name := range []string{"[Gmail]", "[Gmail]/All Mail", "[Gmail]/Starred", "[Gmail]/Important", "[Gmail]/Chats"} {
		if _, ok := kinds[name]; ok {
			t.Errorf("Gmail system folder %q was synced", name)
		}
	}
	if len(folders) != 8 {
		t.Fatalf("folders = %v, want 8", folderNames(folders))
	}

	// The message that Gmail keeps in INBOX and All Mail is stored once.
	var inbox *store.MailFolder
	for _, f := range folders {
		if f.Name == "INBOX" {
			inbox = f
		}
	}
	if msgs := h.list(t, inbox.ID); len(msgs) != 1 || msgs[0].Subject != "Message number 1" {
		t.Fatalf("inbox messages = %v, want the one inbox message", subjects(msgs))
	}
	var total int
	for _, f := range folders {
		total += len(h.list(t, f.ID))
	}
	if total != 6 {
		t.Fatalf("stored %d messages, want 6 (one per synced folder)", total)
	}

	// Reading a message marks it read on the server, over the same XOAUTH2 session.
	msg := h.list(t, inbox.ID)[0]
	if err := h.eng.MarkRead(context.Background(), accountOf(t, h, acct.ID), msg); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if !h.ts.HasFlag(h.ts.Mailbox("INBOX"), 1, `\Seen`) {
		t.Fatal("the message was not marked read on the server")
	}
}

func TestGoogleAccountWithABadOrRevokedToken(t *testing.T) {
	h := newHarness(t, smallConfig())
	acct := h.addGoogleAccount(t)
	h.ts.Add(h.ts.Mailbox("INBOX"), simpleMsg(1, "In the inbox"))

	// Google refused the refresh token (the person revoked access): the sync
	// fails with a clear message on the account and never reaches IMAP.
	h.ts.EnableXOAUTH2(googleEmail, "access-token-1")
	h.eng.Tokens = &fakeTokens{err: google.ErrRevoked}
	if _, err := h.eng.Sync(context.Background(), acct.ID); err == nil || err.Error() != "Google access was revoked; sign in again" {
		t.Fatalf("Sync with a revoked token = %v", err)
	}
	if a := accountOf(t, h, acct.ID); a.LastError != "Google access was revoked; sign in again" {
		t.Fatalf("last_error = %q", a.LastError)
	}
	if n := len(h.ts.XOAUTH2Attempts()); n != 0 {
		t.Fatalf("a revoked token still led to %d IMAP login attempts", n)
	}

	// A token Gmail refuses (expired, or without the Gmail scope): the
	// refusal is part of the error.
	h.eng.Tokens = &fakeTokens{token: "wrong-token"}
	_, err := h.eng.Sync(context.Background(), acct.ID)
	if err == nil || !strings.Contains(err.Error(), `"status":"401"`) {
		t.Fatalf("Sync with a refused token = %v, want Gmail's status in the error", err)
	}
	if a := accountOf(t, h, acct.ID); !strings.Contains(a.LastError, `"status":"401"`) {
		t.Fatalf("last_error = %q", a.LastError)
	}
	if attempts := h.ts.XOAUTH2Attempts(); len(attempts) != 1 || attempts[0].OK {
		t.Fatalf("XOAUTH2 attempts = %+v, want one refused", attempts)
	}
	if h.ts.Logins() != 0 {
		t.Fatal("a refused XOAUTH2 token fell back to a password login")
	}

	// Without a token source (a server built without Google support) a
	// Google account cannot connect, and says so.
	h.eng.Tokens = nil
	if _, err := h.eng.Sync(context.Background(), acct.ID); err == nil || !strings.Contains(err.Error(), "Google account") {
		t.Fatalf("Sync without a token source = %v", err)
	}
}

func TestWithoutGmailSystemFolders(t *testing.T) {
	names := []string{"INBOX", "[Gmail]", "[Gmail]/All Mail", "[Gmail]/Drafts", "[Gmail]/Important", "[Gmail]/Sent Mail",
		"[Gmail]/Spam", "[Gmail]/Starred", "[Gmail]/Trash", "[Gmail]/Chats", "Work", "Work/Receipts", "Archive"}
	var kept []string
	for _, f := range withoutGmailSystemFolders(folderInfos(names)) {
		kept = append(kept, f.Name)
	}
	want := []string{"INBOX", "[Gmail]/Drafts", "[Gmail]/Sent Mail", "[Gmail]/Spam", "[Gmail]/Trash", "Work", "Work/Receipts", "Archive"}
	if strings.Join(kept, "|") != strings.Join(want, "|") {
		t.Fatalf("kept = %v, want %v", kept, want)
	}
	// The names of Gmail's folders do not depend on case.
	if withoutGmailSystemFolders(folderInfos([]string{"[GMAIL]/All Mail", "[gmail]/Sent Mail"}))[0].Name != "[gmail]/Sent Mail" {
		t.Fatal("matching is case-sensitive")
	}
}

func folderInfos(names []string) []FolderInfo {
	out := make([]FolderInfo, 0, len(names))
	for _, n := range names {
		out = append(out, FolderInfo{Name: n, Delimiter: "/"})
	}
	return out
}

func folderNames(folders []*store.MailFolder) []string {
	out := make([]string, 0, len(folders))
	for _, f := range folders {
		out = append(out, f.Name)
	}
	return out
}
