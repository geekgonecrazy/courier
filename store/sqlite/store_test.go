package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

func openTestStore(t *testing.T) (*Store, *store.User) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "mail.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// The database holds encrypted passwords and the mail cache: owner-only.
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("db file mode = %o, want 600", perm)
	}
	if dirPerm, err := os.Stat(filepath.Dir(path)); err != nil || dirPerm.Mode().Perm() != 0o700 {
		t.Errorf("db dir mode = %v (%v), want 700", dirPerm, err)
	}
	u, err := st.Users().Create(context.Background(), "owner@example.com", "hash", "")
	if err != nil {
		t.Fatal(err)
	}
	return st, u
}

func seedMail(t *testing.T, st *Store, u *store.User) (*store.MailAccount, *store.MailFolder) {
	t.Helper()
	ctx := context.Background()
	acctID, err := st.MailAccounts().Create(ctx, &store.MailAccount{UserID: u.ID, Label: "A", Host: "h", Port: 993,
		TLSMode: 1, Username: "u", PasswordEnc: "enc", Enabled: true, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	folders, err := st.MailFolders().SyncList(ctx, acctID, []store.FolderSpec{{Name: "INBOX", Delimiter: "/", Kind: 1}})
	if err != nil || len(folders) != 1 {
		t.Fatalf("sync list: %v %v", folders, err)
	}
	return st.mustAccount(t, acctID), folders[0]
}

func (s *Store) mustAccount(t *testing.T, id int64) *store.MailAccount {
	t.Helper()
	a, err := s.MailAccounts().GetForSync(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func msg(folder *store.MailFolder, uid uint32, subject, body string, seen bool) *store.MailMessage {
	return &store.MailMessage{
		AccountID: folder.AccountID, FolderID: folder.ID, UIDValidity: 1, UID: uid,
		Subject: subject, From: &store.MailAddress{Name: "Alice", Email: "alice@example.com"},
		Participants: "Alice <alice@example.com>", BodyText: body, Preview: body,
		InternalAt: time.Unix(int64(uid), 0).UTC(), Seen: seen, Present: true,
	}
}

func TestMessagesListSearchAndFlags(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	acct, folder := seedMail(t, st, u)
	for i := 1; i <= 5; i++ {
		m := msg(folder, uint32(i), "Invoice "+string(rune('0'+i)), "Please pay invoice number "+string(rune('0'+i)), i == 5)
		if err := st.MailMessages().Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	// Pages of two, newest first.
	var got []string
	offset := int32(0)
	for page := 0; page < 3; page++ {
		msgs, next, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID, Limit: 2, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			got = append(got, m.Subject)
		}
		if next == nil {
			break
		}
		offset = *next
	}
	if len(got) != 5 || got[0] != "Invoice 5" || got[4] != "Invoice 1" {
		t.Fatalf("paged list = %v", got)
	}
	unread, _, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID, UnreadOnly: true})
	if err != nil || len(unread) != 4 {
		t.Fatalf("unread = %d (%v)", len(unread), err)
	}
	// Bodies are not loaded for lists.
	if unread[0].BodyText != "" {
		t.Fatal("list results should not carry bodies")
	}

	// Search: prefix, case-insensitive, AND of terms, absent excluded.
	for _, tc := range []struct {
		q    string
		want int
	}{
		{"invoice", 5}, {"invo", 5}, {"PAY", 5}, {"invoice 3", 1}, {"alice", 5}, {"nothing", 0}, {"", 0},
	} {
		hits, _, err := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: tc.q, Limit: 10})
		if err != nil || len(hits) != tc.want {
			t.Errorf("search %q = %d hits (%v), want %d", tc.q, len(hits), err, tc.want)
		}
	}
	// Scoped to a (nonexistent) account.
	if hits, _, _ := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: "invoice", AccountID: acct.ID + 99, Limit: 10}); len(hits) != 0 {
		t.Fatal("account filter ignored")
	}
	// Search pages: limit and offset walk the matches newest first; the
	// next offset is present only while another page exists.
	var paged []string
	var searchOffset int32
	pages := 0
	for {
		hits, next, err := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: "invoice", Limit: 2, Offset: searchOffset})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range hits {
			paged = append(paged, m.Subject)
		}
		pages++
		if next == nil {
			break
		}
		if *next != searchOffset+2 {
			t.Fatalf("next offset = %d, want %d", *next, searchOffset+2)
		}
		searchOffset = *next
		if pages > 5 {
			t.Fatal("search pagination never ended")
		}
	}
	if len(paged) != 5 || paged[0] != "Invoice 5" || paged[4] != "Invoice 1" || pages != 3 {
		t.Fatalf("paged search = %v over %d pages, want 5 newest-first results in 3 pages", paged, pages)
	}
	if hits, next, _ := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: "invoice", Limit: 2, Offset: 10}); len(hits) != 0 || next != nil {
		t.Fatalf("past the end = %d hits, next %v", len(hits), next)
	}
	// The default limit (50) fits all five; no next page.
	if hits, next, _ := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: "invoice"}); len(hits) != 5 || next != nil {
		t.Fatalf("default limit = %d hits, next %v", len(hits), next)
	}

	// Folder counts follow the rows.
	folders, err := st.MailFolders().List(ctx, u.ID, acct.ID)
	if err != nil || len(folders) != 1 || folders[0].TotalCount != 5 || folders[0].UnreadCount != 4 {
		t.Fatalf("folders = %+v (%v)", folders, err)
	}
	// Another user sees nothing.
	other, err := st.Users().Create(ctx, "other@example.com", "h", "")
	if err != nil {
		t.Fatal(err)
	}
	if fs, _ := st.MailFolders().List(ctx, other.ID, acct.ID); len(fs) != 0 {
		t.Fatal("folder ownership check leaked")
	}
	if msgs, _, _ := st.MailMessages().List(ctx, other.ID, store.MessageListFilter{FolderID: folder.ID}); len(msgs) != 0 {
		t.Fatal("message ownership check leaked")
	}
	if _, err := st.MailMessages().Get(ctx, other.ID, unread[0].ID); err == nil {
		t.Fatal("Get ownership check leaked")
	}

	// Mark read, flag updates, absent.
	if _, err := st.MailMessages().SetSeen(ctx, u.ID, unread[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.MailMessages().SetFlags(ctx, folder.ID, 1, map[uint32]store.MessageFlags{2: {Flagged: true, Seen: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.MailMessages().MarkAbsent(ctx, folder.ID, 1, []uint32{1}); err != nil {
		t.Fatal(err)
	}
	folders, _ = st.MailFolders().List(ctx, u.ID, acct.ID)
	// Present: 2,3,4,5. Read: 5 (at insert), 4 (SetSeen), 2 (SetFlags).
	if folders[0].TotalCount != 4 || folders[0].UnreadCount != 1 {
		t.Fatalf("after flag changes = %+v", folders[0])
	}
	if hits, _, _ := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{Query: "invoice 1", Limit: 10}); len(hits) != 0 {
		t.Fatal("absent message still found by search")
	}
	if _, err := st.MailMessages().Get(ctx, u.ID, unread[len(unread)-1].ID); err == nil {
		t.Fatal("absent message returned by Get")
	}
	full, err := st.MailMessages().Get(ctx, u.ID, unread[0].ID)
	if err != nil || full.BodyText == "" || !full.Seen {
		t.Fatalf("Get = %+v (%v)", full, err)
	}
	// Re-upserting the same (folder, validity, uid) makes it present again.
	if err := st.MailMessages().Upsert(ctx, msg(folder, 1, "Back again", "restored", false)); err != nil {
		t.Fatal(err)
	}
	if stored, _ := st.MailMessages().StoredUIDs(ctx, folder.ID, 1); len(stored) != 5 {
		t.Fatalf("upsert duplicated a row: %v", stored)
	}
}

func TestSearchQueryIsSanitized(t *testing.T) {
	cases := map[string]string{
		"hello":               "hello*",
		"Hello World":         "hello* world*",
		"alice@example.com":   "alice* example* com*",
		`"quoted" (parens) *`: "quoted* parens*",
		"NEAR(a b)":           "near* a* b*",
		"日本語":                 "日本語*",
		"":                    "",
		"a b c d e f g h i j": "a* b* c* d* e* f* g* h*", // capped at 8 terms
		"and/or":              "and* or*",
	}
	for in, want := range cases {
		if got := BuildSearchQuery(in, 8); got != want {
			t.Errorf("BuildSearchQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAccountPasswordHandling(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	acct, folder := seedMail(t, st, u)
	if err := st.MailMessages().Upsert(ctx, msg(folder, 1, "One", "body", false)); err != nil {
		t.Fatal(err)
	}
	if acct.PasswordEnc != "enc" {
		t.Fatalf("password not stored: %q", acct.PasswordEnc)
	}
	// An empty password on update keeps the stored one.
	p := store.MailAccountPatch{Label: "B", Host: acct.Host, Port: acct.Port, TLSMode: acct.TLSMode, Username: "u2", Enabled: true}
	if err := st.MailAccounts().Update(ctx, u.ID, acct.ID, p); err != nil {
		t.Fatal(err)
	}
	if a := st.mustAccount(t, acct.ID); a.PasswordEnc != "enc" || a.Label != "B" || a.Username != "u2" {
		t.Fatalf("update = %+v", a)
	}
	p.PasswordEnc = "new"
	if err := st.MailAccounts().Update(ctx, u.ID, acct.ID, p); err != nil {
		t.Fatal(err)
	}
	if a := st.mustAccount(t, acct.ID); a.PasswordEnc != "new" {
		t.Fatal("password not replaced")
	}
	// Sync bookkeeping.
	if err := st.MailAccounts().SetSyncing(ctx, acct.ID, true); err != nil {
		t.Fatal(err)
	}
	if !st.mustAccount(t, acct.ID).Syncing {
		t.Fatal("syncing flag not set")
	}
	now := time.Now()
	if err := st.MailAccounts().RecordSync(ctx, acct.ID, now, "boom", false); err != nil {
		t.Fatal(err)
	}
	a := st.mustAccount(t, acct.ID)
	if a.Syncing || a.LastError != "boom" || a.LastSyncAt == nil || a.InitialSyncDone {
		t.Fatalf("after record: %+v", a)
	}
	if err := st.MailAccounts().RecordSync(ctx, acct.ID, now, "", true); err != nil {
		t.Fatal(err)
	}
	if a := st.mustAccount(t, acct.ID); !a.InitialSyncDone || a.LastError != "" {
		t.Fatalf("after record 2: %+v", a)
	}
	// Enabled list and cascade delete.
	enabled, err := st.MailAccounts().ListEnabled(ctx)
	if err != nil || len(enabled) != 1 {
		t.Fatalf("enabled = %v (%v)", enabled, err)
	}
	if err := st.MailAccounts().Delete(ctx, u.ID, acct.ID); err != nil {
		t.Fatal(err)
	}
	// Folders and messages go with the account.
	if _, err := st.MailFolders().GetForSync(ctx, folder.ID); err == nil {
		t.Fatal("folder survived account deletion")
	}
	if stored, _ := st.MailMessages().StoredUIDs(ctx, folder.ID, 1); len(stored) != 0 {
		t.Fatal("messages survived account deletion")
	}
}

func TestCalendarStores(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	id, err := st.CalendarAccounts().Create(ctx, &store.CalendarAccount{UserID: u.ID, Label: "IC", URL: "https://caldav.example.com/",
		Username: "me@example.com", PasswordEnc: "enc", Enabled: true, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	cals, err := st.Calendars().SyncList(ctx, id, []store.CalendarSpec{{Path: "/cal/1/", Name: "Home", Color: "#ff0000"}})
	if err != nil || len(cals) != 1 {
		t.Fatalf("calendars = %v (%v)", cals, err)
	}
	// A second sync keeps the same calendar (and its sync token), drops vanished ones.
	if err := st.Calendars().SetSyncToken(ctx, cals[0].ID, "tok1", time.Now()); err != nil {
		t.Fatal(err)
	}
	extra, err := st.Calendars().SyncList(ctx, id, []store.CalendarSpec{{Path: "/cal/1/", Name: "Home"}, {Path: "/cal/2/", Name: "Gone"}})
	if err != nil || len(extra) != 2 {
		t.Fatalf("calendars 2 = %v (%v)", extra, err)
	}
	cals, _ = st.Calendars().SyncList(ctx, id, []store.CalendarSpec{{Path: "/cal/1/", Name: "Home"}})
	if len(cals) != 1 || cals[0].SyncToken != "tok1" {
		t.Fatalf("calendar identity/token lost: %+v", cals)
	}

	cal := cals[0]
	day := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	e := &store.CalendarEvent{AccountID: id, CalendarID: cal.ID, UID: "ev-1", Path: "/cal/1/ev-1.ics", Summary: "Standup", StartAt: day,
		EndAt: ptrTime(day.Add(30 * time.Minute)), StartTZ: "Europe/Paris", ICal: "BEGIN:VEVENT", UpdatedAt: time.Now()}
	if err := st.CalendarEvents().Upsert(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Summary = "Standup moved"
	e.StartAt = day.Add(time.Hour)
	if err := st.CalendarEvents().Upsert(ctx, e); err != nil {
		t.Fatal(err)
	}
	events, err := st.CalendarEvents().List(ctx, u.ID, cal.ID, day, day.Add(24*time.Hour), 10)
	if err != nil || len(events) != 1 || events[0].Summary != "Standup moved" || events[0].StartTZ != "Europe/Paris" {
		t.Fatalf("events = %+v (%v)", events, err)
	}
	// Outside the window.
	if out, _ := st.CalendarEvents().List(ctx, u.ID, cal.ID, day.Add(3*time.Hour), day.Add(24*time.Hour), 10); len(out) != 0 {
		t.Fatal("event outside window returned")
	}
	if got, err := st.CalendarEvents().Get(ctx, u.ID, e.ID); err != nil || got.UID != "ev-1" || got.ICal != "BEGIN:VEVENT" {
		t.Fatalf("get = %+v (%v)", got, err)
	}
	if err := st.CalendarEvents().DeleteByPaths(ctx, cal.ID, []string{"/cal/1/ev-1.ics"}); err != nil {
		t.Fatal(err)
	}
	if out, _ := st.CalendarEvents().List(ctx, u.ID, cal.ID, day, day.Add(24*time.Hour), 10); len(out) != 0 {
		t.Fatal("event not deleted")
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestAccountCounts(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()

	// Mail: three messages in INBOX, one of them since removed on the server,
	// plus a second folder. Only what is still present is counted.
	acct, folder := seedMail(t, st, u)
	for i := 1; i <= 3; i++ {
		if err := st.MailMessages().Upsert(ctx, msg(folder, uint32(i), "Subject", "body", false)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MailMessages().MarkAbsent(ctx, folder.ID, 1, []uint32{3}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MailFolders().SyncList(ctx, acct.ID, []store.FolderSpec{
		{Name: "INBOX", Delimiter: "/", Kind: 1}, {Name: "Archive", Delimiter: "/", Kind: 5},
	}); err != nil {
		t.Fatal(err)
	}
	for _, get := range []func() (*store.MailAccount, error){
		func() (*store.MailAccount, error) { return st.MailAccounts().Get(ctx, u.ID, acct.ID) },
		func() (*store.MailAccount, error) {
			list, err := st.MailAccounts().List(ctx, u.ID)
			if err != nil || len(list) != 1 {
				return nil, fmt.Errorf("list = %d accounts (%v)", len(list), err)
			}
			return list[0], nil
		},
	} {
		got, err := get()
		if err != nil {
			t.Fatal(err)
		}
		if got.FolderCount != 2 || got.MessageCount != 2 {
			t.Fatalf("mail account counts = %d folders, %d messages; want 2 and 2", got.FolderCount, got.MessageCount)
		}
	}

	// Calendars: one calendar with two events.
	calID, err := st.CalendarAccounts().Create(ctx, &store.CalendarAccount{UserID: u.ID, Label: "IC",
		URL: "https://caldav.example.com/", Username: "me@example.com", PasswordEnc: "enc", Enabled: true, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	cals, err := st.Calendars().SyncList(ctx, calID, []store.CalendarSpec{{Path: "/cal/1/", Name: "Home"}})
	if err != nil || len(cals) != 1 {
		t.Fatalf("calendars = %v (%v)", cals, err)
	}
	for i := 1; i <= 2; i++ {
		e := &store.CalendarEvent{AccountID: calID, CalendarID: cals[0].ID, UID: fmt.Sprintf("ev-%d", i),
			Path: fmt.Sprintf("/cal/1/ev-%d.ics", i), Summary: "Standup", StartAt: time.Now(), ICal: "BEGIN:VEVENT", UpdatedAt: time.Now()}
		if err := st.CalendarEvents().Upsert(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	calAcct, err := st.CalendarAccounts().Get(ctx, u.ID, calID)
	if err != nil {
		t.Fatal(err)
	}
	if calAcct.CalendarCount != 1 || calAcct.EventCount != 2 {
		t.Fatalf("calendar account counts = %d calendars, %d events; want 1 and 2", calAcct.CalendarCount, calAcct.EventCount)
	}
}

func TestRelocateKeepsIDAndRemovesDuplicate(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	acct, folder := seedMail(t, st, u)
	for i := 1; i <= 2; i++ {
		if err := st.MailMessages().Upsert(ctx, msg(folder, uint32(i), "Subject", "body", false)); err != nil {
			t.Fatal(err)
		}
	}
	folders, err := st.MailFolders().SyncList(ctx, acct.ID, []store.FolderSpec{
		{Name: "INBOX", Delimiter: "/", Kind: 1}, {Name: "Archive", Delimiter: "/", Kind: 5},
	})
	if err != nil || len(folders) != 2 {
		t.Fatalf("folders = %v (%v)", folders, err)
	}
	originals, _, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID})
	if err != nil || len(originals) != 2 {
		t.Fatalf("inbox = %d messages (%v)", len(originals), err)
	}
	moved := originals[1]

	// A sync that ran while the move was in progress already stored the
	// message in the destination. The original row replaces that copy.
	if err := st.MailMessages().Upsert(ctx, msg(folders[1], 9, "Subject", "body", false)); err != nil {
		t.Fatal(err)
	}
	if err := st.MailMessages().Relocate(ctx, moved.ID, folders[1].ID, 5, 9); err != nil {
		t.Fatal(err)
	}

	got, err := st.MailMessages().GetForSync(ctx, moved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FolderID != folders[1].ID || got.UID != 9 || got.UIDValidity != 5 || !got.Present {
		t.Fatalf("relocated row = folder %d uid %d validity %d present %v; want folder %d uid 9 validity 5",
			got.FolderID, got.UID, got.UIDValidity, got.Present, folders[1].ID)
	}
	archive, _, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folders[1].ID})
	if err != nil || len(archive) != 1 || archive[0].ID != moved.ID {
		t.Fatalf("destination lists %d rows (%v), want only the moved message", len(archive), err)
	}
	if inbox, _, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID}); err != nil || len(inbox) != 1 {
		t.Fatalf("source lists %d rows (%v), want the one message left", len(inbox), err)
	}

	if err := st.MailMessages().Relocate(ctx, 999999, folders[1].ID, 5, 9); err == nil {
		t.Fatal("relocating a message that does not exist succeeded")
	}
}

func TestSearchBySenderAndRecipient(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	acct, folder := seedMail(t, st, u)

	type addr = store.MailAddress
	seed := []struct {
		uid     uint32
		from    addr
		to, cc  []addr
		subject string
		body    string
	}{
		{uid: 1, from: addr{Name: "Alice Example", Email: "alice@example.com"}, to: []addr{{Name: "Rita", Email: "rita@example.com"}}, subject: "Invoice one", body: "please pay"},
		{uid: 2, from: addr{Name: "Bob Builder", Email: "bob@builder.test"}, to: []addr{{Name: "Carol", Email: "carol@example.com"}}, cc: []addr{{Name: "Rita", Email: "rita@example.com"}}, subject: "Invoice two", body: "please pay"},
		{uid: 3, from: addr{Name: "Rita", Email: "rita@example.com"}, to: []addr{{Name: "Alice Example", Email: "alice@example.com"}}, subject: "Re: invoice", body: "already paid"},
		{uid: 4, from: addr{Name: "Eve", Email: "eve@100%real.test"}, to: []addr{{Name: "Bob", Email: "bob@builder.test"}}, subject: "Lunch", body: "off topic"},
	}
	for _, s := range seed {
		m := msg(folder, s.uid, s.subject, s.body, true)
		from := s.from
		m.From, m.To, m.Cc = &from, s.to, s.cc
		m.Participants = ""
		if err := st.MailMessages().Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	subjects := func(msgs []*store.MailMessage) []string {
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, m.Subject)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    store.MessageSearchFilter
		want []string
	}{
		{"from matches sender only, newest first", store.MessageSearchFilter{From: "alice"}, []string{"Invoice one"}},
		{"from is case-insensitive on address", store.MessageSearchFilter{From: "ALICE@Example.com"}, []string{"Invoice one"}},
		{"from matches display name and domain", store.MessageSearchFilter{From: "builder.test"}, []string{"Invoice two"}},
		{"to matches recipient, not sender", store.MessageSearchFilter{To: "alice"}, []string{"Re: invoice"}},
		{"to includes Cc recipients", store.MessageSearchFilter{To: "rita"}, []string{"Invoice two", "Invoice one"}},
		{"from and to combine", store.MessageSearchFilter{From: "alice", To: "rita"}, []string{"Invoice one"}},
		{"from with full-text query", store.MessageSearchFilter{Query: "invoice", From: "alice"}, []string{"Invoice one"}},
		{"to with full-text query", store.MessageSearchFilter{Query: "paid", To: "alice"}, []string{"Re: invoice"}},
		{"LIKE wildcards are literal (%)", store.MessageSearchFilter{From: "100%real"}, []string{"Lunch"}},
		{"LIKE wildcards are literal (_)", store.MessageSearchFilter{To: "e_ample"}, nil},
		{"no filters finds nothing", store.MessageSearchFilter{}, nil},
		{"limit applies", store.MessageSearchFilter{To: "rita", Limit: 1}, []string{"Invoice two"}},
		{"account filter applies", store.MessageSearchFilter{From: "alice", AccountID: acct.ID + 99}, nil},
	} {
		if tc.f.Limit == 0 {
			tc.f.Limit = 10
		}
		hits, _, err := st.MailMessages().Search(ctx, u.ID, tc.f)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		got := subjects(hits)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// Pagination composes with the sender/recipient filters.
	hits, next, err := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{To: "rita", Limit: 1})
	if err != nil || len(hits) != 1 || hits[0].Subject != "Invoice two" || next == nil || *next != 1 {
		t.Fatalf("paged to search page 1 = %v, next %v, err %v", subjects(hits), next, err)
	}
	hits, next, err = st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{To: "rita", Limit: 1, Offset: 1})
	if err != nil || len(hits) != 1 || hits[0].Subject != "Invoice one" || next != nil {
		t.Fatalf("paged to search page 2 = %v, next %v, err %v", subjects(hits), next, err)
	}

	// Another user's search sees none of these messages.
	other, err := st.Users().Create(ctx, "someone@example.com", "h", "")
	if err != nil {
		t.Fatal(err)
	}
	if hits, _, err := st.MailMessages().Search(ctx, other.ID, store.MessageSearchFilter{From: "alice", Limit: 10}); err != nil || len(hits) != 0 {
		t.Fatalf("other user's search = %v (%v)", subjects(hits), err)
	}
}

func TestSearchByFolder(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	acctID, err := st.MailAccounts().Create(ctx, &store.MailAccount{UserID: u.ID, Label: "A", Host: "h", Port: 993,
		TLSMode: 1, Username: "u", PasswordEnc: "enc", Enabled: true, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	folders, err := st.MailFolders().SyncList(ctx, acctID, []store.FolderSpec{
		{Name: "INBOX", Delimiter: "/", Kind: 1},
		{Name: "Archive", Delimiter: "/", Kind: 6},
		{Name: "Sent", Delimiter: "/", Kind: 2},
	})
	if err != nil || len(folders) != 3 {
		t.Fatalf("folders = %v (%v)", folders, err)
	}
	inbox, archive, sent := folders[0], folders[1], folders[2]
	for _, m := range []*store.MailMessage{
		msg(inbox, 1, "Invoice inbox 1", "please pay invoice one", false),
		msg(inbox, 2, "Invoice inbox 2", "please pay invoice two", false),
		msg(archive, 3, "Invoice archived", "please pay invoice archived", false),
		msg(sent, 4, "Invoice sent", "please pay invoice sent", false),
	} {
		if err := st.MailMessages().Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	subjects := func(msgs []*store.MailMessage) []string {
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, m.Subject)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    store.MessageSearchFilter
		want []string
	}{
		{"only one folder", store.MessageSearchFilter{Query: "invoice", FolderIDs: []int64{inbox.ID}},
			[]string{"Invoice inbox 2", "Invoice inbox 1"}},
		{"several folders", store.MessageSearchFilter{Query: "invoice", FolderIDs: []int64{inbox.ID, archive.ID}},
			[]string{"Invoice archived", "Invoice inbox 2", "Invoice inbox 1"}},
		{"exclude a folder", store.MessageSearchFilter{Query: "invoice", ExcludeFolderIDs: []int64{inbox.ID}},
			[]string{"Invoice sent", "Invoice archived"}},
		{"selection and exclusion combine", store.MessageSearchFilter{Query: "invoice",
			FolderIDs: []int64{inbox.ID, archive.ID, sent.ID}, ExcludeFolderIDs: []int64{sent.ID}},
			[]string{"Invoice archived", "Invoice inbox 2", "Invoice inbox 1"}},
		{"exclusion wins over selection", store.MessageSearchFilter{Query: "invoice",
			FolderIDs: []int64{inbox.ID}, ExcludeFolderIDs: []int64{inbox.ID}}, nil},
		{"folder filter composes with from", store.MessageSearchFilter{Query: "invoice", From: "alice",
			FolderIDs: []int64{archive.ID}}, []string{"Invoice archived"}},
		{"folder filter without full-text query", store.MessageSearchFilter{From: "alice",
			ExcludeFolderIDs: []int64{sent.ID}}, []string{"Invoice archived", "Invoice inbox 2", "Invoice inbox 1"}},
	} {
		if tc.f.Limit == 0 {
			tc.f.Limit = 10
		}
		hits, _, err := st.MailMessages().Search(ctx, u.ID, tc.f)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := subjects(hits); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// Folder filters page like any other search.
	hits, next, err := st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{
		Query: "invoice", FolderIDs: []int64{inbox.ID, archive.ID}, ExcludeFolderIDs: []int64{sent.ID}, Limit: 2})
	if err != nil || fmt.Sprint(subjects(hits)) != "[Invoice archived Invoice inbox 2]" || next == nil || *next != 2 {
		t.Fatalf("paged folder search page 1 = %v, next %v, err %v", subjects(hits), next, err)
	}
	hits, next, err = st.MailMessages().Search(ctx, u.ID, store.MessageSearchFilter{
		Query: "invoice", FolderIDs: []int64{inbox.ID, archive.ID}, ExcludeFolderIDs: []int64{sent.ID}, Limit: 2, Offset: 2})
	if err != nil || fmt.Sprint(subjects(hits)) != "[Invoice inbox 1]" || next != nil {
		t.Fatalf("paged folder search page 2 = %v, next %v, err %v", subjects(hits), next, err)
	}
}

func TestListOrdersByArrivalNotUID(t *testing.T) {
	st, u := openTestStore(t)
	ctx := context.Background()
	_, folder := seedMail(t, st, u)
	// UIDs are deliberately the reverse of arrival order, as in mailboxes
	// whose UID space does not follow arrival (iCloud's "Business").
	arrived := map[uint32]time.Time{
		1: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), // newest arrival, lowest UID
		2: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
		3: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), // oldest arrival, highest UID
	}
	for uid, at := range map[uint32]string{1: "Newest", 2: "Middle", 3: "Oldest"} {
		m := msg(folder, uid, at, "body", false)
		m.InternalAt = arrived[uid]
		if err := st.MailMessages().Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	subjects := func(msgs []*store.MailMessage) []string {
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, m.Subject)
		}
		return out
	}

	// Newest first by arrival date, not by UID.
	msgs, next, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID, Limit: 2})
	if err != nil || fmt.Sprint(subjects(msgs)) != "[Newest Middle]" || next == nil || *next != 2 {
		t.Fatalf("list page 1 = %v, next %v, err %v; want [Newest Middle]", subjects(msgs), next, err)
	}
	msgs, next, err = st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID, Limit: 2, Offset: 2})
	if err != nil || fmt.Sprint(subjects(msgs)) != "[Oldest]" || next != nil {
		t.Fatalf("list page 2 = %v, next %v, err %v; want [Oldest]", subjects(msgs), next, err)
	}

	// Unread-only keeps the same order.
	seenMsgs, _, err := st.MailMessages().List(ctx, u.ID, store.MessageListFilter{FolderID: folder.ID, UnreadOnly: true})
	if err != nil || len(seenMsgs) != 3 {
		t.Fatalf("unread list = %v (%v)", subjects(seenMsgs), err)
	}
	if fmt.Sprint(subjects(seenMsgs)) != "[Newest Middle Oldest]" {
		t.Fatalf("unread list order = %v, want [Newest Middle Oldest]", subjects(seenMsgs))
	}
}
