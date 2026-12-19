package mailsync

// Test harness: a real store and engine talking to the in-memory IMAP
// server from internal/imaptest. Sample messages here are synthetic.

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/internal/imaptest"
	"github.com/geekgonecrazy/courier/store"
	"github.com/geekgonecrazy/courier/store/sqlite"
)

const testKeyMaterial = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // base64 of 32 bytes

type harness struct {
	ts     *imaptest.Server
	st     *sqlite.Store
	dbPath string
	eng    *Engine
	user   int64
	acct   int64
}

func newHarness(t *testing.T, cfg Config) *harness {
	t.Helper()
	ts := imaptest.Start(t)
	dbPath := t.TempDir() + "/mail.db"
	st, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New(testKeyMaterial)
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(st, box, cfg, nil)
	t.Cleanup(eng.Close)
	u, err := st.Users().Create(context.Background(), "user@example.com", "hash", "User")
	if err != nil {
		t.Fatal(err)
	}
	// The test server is plaintext on loopback.
	enc, err := box.Encrypt([]byte(imaptest.Password))
	if err != nil {
		t.Fatal(err)
	}
	acctID, err := st.MailAccounts().Create(context.Background(), &store.MailAccount{
		UserID: u.ID, Label: "Test", Host: ts.Host(), Port: ts.Port(), TLSMode: int32(TLSModeNone),
		Username: imaptest.Username, PasswordEnc: enc, Enabled: true, CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{ts: ts, st: st, dbPath: dbPath, eng: eng, user: u.ID, acct: acctID}
}

// smallConfig keeps the test data tiny: 3 newest on the first sync, then
// 2 per backfill page, fetched 2 at a time.
func smallConfig() Config {
	return Config{InitialFetch: 3, BackfillPage: 2, FetchChunk: 2}
}

// sync runs a pass and fails the test when it errors.
func (h *harness) sync(t *testing.T) *SyncResult {
	t.Helper()
	res, err := h.eng.Sync(context.Background(), h.acct)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return res
}

func (h *harness) account(t *testing.T) *store.MailAccount {
	t.Helper()
	a, err := h.st.MailAccounts().Get(context.Background(), h.user, h.acct)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (h *harness) folders(t *testing.T) []*store.MailFolder {
	t.Helper()
	fs, err := h.st.MailFolders().List(context.Background(), h.user, h.acct)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func (h *harness) folderByName(t *testing.T, name string) *store.MailFolder {
	t.Helper()
	for _, f := range h.folders(t) {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("folder %q not found", name)
	return nil
}

func (h *harness) list(t *testing.T, folderID int64) []*store.MailMessage {
	t.Helper()
	msgs, next, err := h.st.MailMessages().List(context.Background(), h.user,
		store.MessageListFilter{FolderID: folderID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if next != nil {
		t.Fatalf("unexpected second page")
	}
	return msgs
}

// rawOf reads a message's stored MIME bytes straight from SQLite.
func (h *harness) rawOf(t *testing.T, id int64) []byte {
	t.Helper()
	var raw []byte
	h.readRow(t, id, "raw", &raw)
	return raw
}

// columnOf reads one text column of a message row straight from SQLite.
func (h *harness) columnOf(t *testing.T, id int64, col string) string {
	t.Helper()
	var v string
	h.readRow(t, id, col, &v)
	return v
}

func (h *harness) readRow(t *testing.T, id int64, col string, dest any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT `+col+` FROM mail_messages WHERE id = ?`, id).Scan(dest); err != nil {
		t.Fatal(err)
	}
}
