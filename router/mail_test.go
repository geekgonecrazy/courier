package router

// End-to-end tests of the mail and calendar API over HTTP: the full router
// with real engines, talking to the (core/imaptest)
// and the (core/caldavtest). No real account is
// involved; every credential here is synthetic test data.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/controllers"
	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/caldavtest"
	"github.com/geekgonecrazy/courier/core/calsync"
	"github.com/geekgonecrazy/courier/core/imaptest"
	"github.com/geekgonecrazy/courier/core/mailsync"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/core/smtptest"
	"github.com/geekgonecrazy/courier/store/sqlite"

	v1imap "github.com/emersion/go-imap"
)

const (
	testEmail    = "owner@example.com"
	testPassword = "correct-horse-battery"
	// Synthetic IMAP password of the in-memory server.
	imapPassword = imaptest.Password
)

func msg(n int, body string) string {
	return "From: Alice Example <alice@example.com>\r\nTo: rita@example.com\r\nSubject: Message number " +
		strconv.Itoa(n) + "\r\nDate: Tue, 16 Dec 2025 09:15:00 +0100\r\nMessage-ID: <msg-" + strconv.Itoa(n) +
		"@example.com>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body
}

const htmlMsg = "From: bob@example.com\r\nTo: rita@example.com\r\nSubject: HTML invoice\r\n" +
	"Content-Type: multipart/alternative; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\n" +
	"Please pay invoice 7\r\n--b\r\nContent-Type: text/html\r\n\r\n<p>Please pay <b>invoice</b> 7</p>\r\n--b--\r\n"

// Stack is the whole app wired as in cmd/server, minus background scheduling.
type Stack struct {
	Handler  http.Handler
	St       *sqlite.Store
	IMAP     *imaptest.Server
	DAV      *caldavtest.Server
	DAVURL   string
	keys     *auth.KeySet
	MailCtrl *controllers.MailController
}

func newStack(t *testing.T) *Stack {
	t.Helper()
	return newStackWithMail(t, config.MailConfig{SendingEnabled: false})
}

// newStackWithMail is newStack with the mail config chosen by the test.
func newStackWithMail(t *testing.T, mailCfg config.MailConfig) *Stack {
	t.Helper()
	imap := imaptest.Start(t)
	dav, davURL := caldavtest.Start(t)
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	keys, err := auth.GenerateKeySet()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	logger := discardLogger()
	cfg := config.Config{
		Server: config.ServerConfig{Address: config.AddressList{":0"}, PublicURL: "https://mail.test"},
		Auth: config.AuthConfig{
			AccessTokenTTL: 15 * time.Minute, RefreshTokenTTL: 720 * time.Hour, CookieSecure: true,
		},
		MCP:  config.MCPConfig{Enabled: true, AccessTokenTTL: 15 * time.Minute, CodeTTL: 5 * time.Second},
		Mail: mailCfg,
	}
	// The single user (registration is closed).
	if _, err := st.Users().Create(ctxBackground(), testEmail, mustHash(t, testPassword), "Owner"); err != nil {
		t.Fatal(err)
	}
	authCtrl := controllers.NewAuthController(st, keys, Issuer(cfg.Server.PublicURL), cfg.Auth,
		controllers.CookieOptions{Secure: true})
	mailCtrl := controllers.NewMailController(st,
		mailsync.NewEngine(st, box, mailsync.Config{InitialFetch: 3, BackfillPage: 2}, logger), nil, cfg.Mail)
	calendarCtrl := controllers.NewCalendarController(st, calsync.NewEngine(st, box, logger), nil)
	handler, err := New(ctxBackground(), Deps{
		Cfg: cfg, Logger: logger, Keys: keys, Auth: authCtrl, Mail: mailCtrl, Calendar: calendarCtrl,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Stack{Handler: handler, St: st, IMAP: imap, DAV: dav, DAVURL: davURL, keys: keys, MailCtrl: mailCtrl}
}

// call performs an authenticated JSON request and decodes the JSON reply.
func call(t *testing.T, client *http.Client, base, cookies, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, rdr)
	req.Header.Set("Cookie", cookies)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// signIn logs the single test user in through a cookie-jar client, so
// browser-style requests (the OAuth consent endpoint included) carry the
// session cookies automatically.
func signIn(t *testing.T, srv *httptest.Server) (*http.Client, string) {
	t.Helper()
	client := srv.Client()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Jar = jar
	cookies := login(t, client, srv.URL, testEmail, testPassword)
	return client, cookies
}

func str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func nested(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func TestMailAPIEndToEnd(t *testing.T) {
	stack := newStack(t)
	inbox := stack.IMAP.Mailbox("INBOX")
	for i := 1; i <= 5; i++ {
		stack.IMAP.Add(inbox, msg(i, "Body of message "+strconv.Itoa(i)+". Please pay invoice "+strconv.Itoa(i)))
	}
	htmlUID := stack.IMAP.Add(inbox, htmlMsg)

	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)

	// --- add an account: the password travels once and never comes back ---
	status, created := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"label": "Test", "imapHost": stack.IMAP.Host(), "imapPort": stack.IMAP.Port(),
		"tlsMode": "TLS_MODE_NONE", "username": imaptest.Username, "password": imapPassword,
	})
	if status != http.StatusOK {
		t.Fatalf("create account: status %d body %v", status, created)
	}
	acct := nested(created, "account")
	acctID := str(acct, "id")
	if acctID == "" || str(acct, "username") != imaptest.Username {
		t.Fatalf("account = %v", created)
	}
	if raw, _ := json.Marshal(created); strings.Contains(string(raw), imapPassword) || strings.Contains(strings.ToLower(string(raw)), "password") {
		t.Fatalf("password leaked in account response: %s", raw)
	}
	// The stored password is ciphertext, not the password.
	var stored string
	if err := stack.St.DB().QueryRow(`SELECT password_enc FROM mail_accounts WHERE id = ?`, acctID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "v1:") || strings.Contains(stored, imapPassword) {
		t.Fatalf("password not encrypted at rest: %q", stored)
	}
	// Validation: a missing password or host is rejected.
	if status, _ := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{"imapHost": "h"}); status != http.StatusBadRequest {
		t.Fatalf("invalid account: status %d, want 400", status)
	}

	// --- sync now, then browse ---
	status, synced := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{})
	acct = nested(synced, "account")
	if status != http.StatusOK || str(acct, "lastError") != "" || acct["syncing"] != false {
		t.Fatalf("sync: status %d body %v", status, synced)
	}
	status, folders := call(t, client, srv.URL, cookies, "GET", "/v1/mail/accounts/"+acctID+"/folders", nil)
	if status != http.StatusOK {
		t.Fatalf("folders: %d %v", status, folders)
	}
	list := folders["folders"].([]any)
	if len(list) != 3 {
		t.Fatalf("folders = %v", folders)
	}
	var inboxFolder map[string]any
	for _, f := range list {
		if m := f.(map[string]any); str(m, "name") == "INBOX" {
			inboxFolder = m
		}
	}
	if inboxFolder == nil || str(inboxFolder, "kind") != "MAIL_FOLDER_KIND_INBOX" {
		t.Fatalf("INBOX folder = %v", folders)
	}
	folderID := str(inboxFolder, "id")
	// The first pass takes the newest 3 plus one backfill page of 2; older
	// mail keeps arriving on later passes. Sync until everything is here.
	for i := 0; i < 5; i++ {
		_, f := call(t, client, srv.URL, cookies, "GET", "/v1/mail/accounts/"+acctID+"/folders", nil)
		if n := f["folders"].([]any); len(n) == 3 && n[0].(map[string]any)["totalCount"] == float64(6) {
			break
		}
		_, _ = call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{})
	}

	status, page1 := call(t, client, srv.URL, cookies, "GET",
		"/v1/mail/folders/"+folderID+"/messages?pageSize=3", nil)
	msgs1 := page1["messages"].([]any)
	next := str(page1, "nextPageToken")
	if status != http.StatusOK || len(msgs1) != 3 || next == "" {
		t.Fatalf("page 1: status %d body %v", status, page1)
	}
	if m := msgs1[0].(map[string]any); str(m, "bodyText") != "" || str(m, "subject") != "HTML invoice" {
		t.Fatalf("list should carry summaries without bodies: %v", msgs1[0])
	}
	// Follow the cursor until exhausted (older mail backfills as we go).
	var all []map[string]any
	seen := map[string]bool{}
	for page := 0; page < 10; page++ {
		for _, m := range msgs1 {
			mm := m.(map[string]any)
			if !seen[str(mm, "id")] {
				seen[str(mm, "id")] = true
				all = append(all, mm)
			}
		}
		if next == "" {
			break
		}
		status, page1 = call(t, client, srv.URL, cookies, "GET",
			"/v1/mail/folders/"+folderID+"/messages?pageSize=3&pageToken="+url.QueryEscape(next), nil)
		if status != http.StatusOK {
			t.Fatalf("page: %d %v", status, page1)
		}
		msgs1 = page1["messages"].([]any)
		next = str(page1, "nextPageToken")
	}
	if len(all) != 6 {
		t.Fatalf("paged through %d distinct messages, want 6", len(all))
	}

	// --- read a message: text by default, HTML on request ---
	htmlID := str(all[0], "id")
	status, full := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages/"+htmlID, nil)
	m := nested(full, "message")
	if status != http.StatusOK || !strings.HasPrefix(str(m, "bodyText"), "Please pay invoice 7") || str(m, "bodyHtml") != "" {
		t.Fatalf("get without html: status %d message %v", status, m)
	}
	status, full = call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages/"+htmlID+"?includeHtml=true", nil)
	m = nested(full, "message")
	if !strings.Contains(str(m, "bodyHtml"), "<b>invoice</b>") {
		t.Fatalf("get with html: %v", m)
	}

	// --- mark read: local state and the server agree ---
	if m["seen"] != false {
		t.Fatalf("new message should be unread: %v", m)
	}
	status, marked := call(t, client, srv.URL, cookies, "POST", "/v1/mail/messages/"+htmlID+":mark-read", map[string]any{})
	if status != http.StatusOK || nested(marked, "message")["seen"] != true {
		t.Fatalf("mark read: status %d body %v", status, marked)
	}
	if !stack.IMAP.HasFlag(inbox, uint32(htmlUID), v1imap.SeenFlag) {
		t.Fatal("\\Seen was not set on the IMAP server")
	}
	// Unread-only listing skips it; counts follow.
	status, unread := call(t, client, srv.URL, cookies, "GET",
		"/v1/mail/folders/"+folderID+"/messages?unreadOnly=true&pageSize=100", nil)
	if n := len(unread["messages"].([]any)); n != 5 {
		t.Fatalf("unread = %d, want 5", n)
	}

	// --- search ---
	status, hits := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?query=invoice+3", nil)
	if status != http.StatusOK || len(hits["messages"].([]any)) != 1 ||
		str(hits["messages"].([]any)[0].(map[string]any), "subject") != "Message number 3" {
		t.Fatalf("search: status %d body %v", status, hits)
	}
	if status, _ := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?query=%20", nil); status != http.StatusBadRequest {
		t.Fatalf("empty search: status %d, want 400", status)
	}
	// Sender and recipient filters work through the REST surface too,
	// without a full-text query.
	status, fromHits := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?from=bob@example.com", nil)
	if status != http.StatusOK || len(fromHits["messages"].([]any)) != 1 ||
		str(fromHits["messages"].([]any)[0].(map[string]any), "subject") != "HTML invoice" {
		t.Fatalf("search from: status %d body %v", status, fromHits)
	}
	status, toHits := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?to=rita%40example.com&limit=2", nil)
	if status != http.StatusOK || len(toHits["messages"].([]any)) != 2 {
		t.Fatalf("search to: status %d body %v", status, toHits)
	}
	// Paged search: limit and offset walk the matches newest first;
	// nextOffset is set while another page exists.
	var pagedSearch []string
	searchOffset := 0
	for page := 0; page < 5; page++ {
		status, res := call(t, client, srv.URL, cookies, "GET",
			fmt.Sprintf("/v1/mail/messages:search?query=invoice&limit=2&offset=%d", searchOffset), nil)
		if status != http.StatusOK {
			t.Fatalf("paged search: status %d body %v", status, res)
		}
		msgs := res["messages"].([]any)
		if len(msgs) != 2 {
			t.Fatalf("paged search offset %d: %d messages, want 2", searchOffset, len(msgs))
		}
		for _, m := range msgs {
			pagedSearch = append(pagedSearch, str(m.(map[string]any), "subject"))
		}
		next, _ := res["nextOffset"].(float64)
		if page < 2 {
			if int(next) != searchOffset+2 {
				t.Fatalf("paged search nextOffset = %v, want %d", res["nextOffset"], searchOffset+2)
			}
			searchOffset = int(next)
			continue
		}
		if next != 0 {
			t.Fatalf("last search page carries nextOffset %v", res["nextOffset"])
		}
		break
	}
	if len(pagedSearch) != 6 {
		t.Fatalf("paged search returned %d messages, want 6", len(pagedSearch))
	}
	// Offsetting past the end is an empty page, not an error.
	status, beyond := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?query=invoice&offset=100", nil)
	beyondMsgs, _ := beyond["messages"].([]any)
	if status != http.StatusOK || len(beyondMsgs) != 0 {
		t.Fatalf("search past end: status %d body %v", status, beyond)
	}

	// --- batch move: several messages to another folder in one call ---
	var archiveID string
	for _, f := range list {
		if m := f.(map[string]any); str(m, "name") == "Archive" {
			archiveID = str(m, "id")
		}
	}
	if archiveID == "" {
		t.Fatalf("no Archive folder in %v", list)
	}
	moveIDs := []string{str(all[1], "id"), str(all[2], "id")}
	status, moved := call(t, client, srv.URL, cookies, "POST", "/v1/mail/messages:move",
		map[string]any{"ids": moveIDs, "destinationFolderId": archiveID})
	if status != http.StatusOK {
		t.Fatalf("batch move: status %d body %v", status, moved)
	}
	movedMsgs := moved["messages"].([]any)
	failures, _ := moved["failures"].([]any)
	if len(movedMsgs) != 2 || len(failures) != 0 {
		t.Fatalf("batch move: %v", moved)
	}
	for i, raw := range movedMsgs {
		mm := raw.(map[string]any)
		if str(mm, "id") != moveIDs[i] || str(mm, "folderId") != archiveID {
			t.Fatalf("moved[%d] = %v, want id %s in folder %s", i, mm, moveIDs[i], archiveID)
		}
	}
	if n := len(stack.IMAP.Mailbox("Archive").Messages); n != 2 {
		t.Fatalf("archive on the server holds %d messages, want 2", n)
	}
	if n := len(stack.IMAP.Mailbox("INBOX").Messages); n != 4 {
		t.Fatalf("inbox on the server holds %d messages, want 4", n)
	}
	// A repeat reports each message as already there: since a batch can
	// partly succeed, that is a 200 with failures, not an error.
	status, again := call(t, client, srv.URL, cookies, "POST", "/v1/mail/messages:move",
		map[string]any{"ids": moveIDs, "destinationFolderId": archiveID})
	againMsgs, _ := again["messages"].([]any)
	againFailures, _ := again["failures"].([]any)
	if status != http.StatusOK || len(againMsgs) != 0 || len(againFailures) != 2 {
		t.Fatalf("repeat batch move: status %d body %v", status, again)
	}
	if f := againFailures[0].(map[string]any); str(f, "error") != "message is already in that folder" {
		t.Fatalf("failure = %v", f)
	}

	// --- test connection ---
	status, tested := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":test", map[string]any{})
	if status != http.StatusOK || tested["ok"] != true || tested["folderCount"] != float64(3) {
		t.Fatalf("test connection: status %d body %v", status, tested)
	}

	// --- sending is refused ---
	status, sent := call(t, client, srv.URL, cookies, "POST", "/v1/mail/send",
		map[string]any{"to": []string{"someone@example.com"}, "subject": "hi", "body": "hello"})
	if status != http.StatusBadRequest || !strings.Contains(str(sent, "message"), "Sending is not enabled on this server") {
		t.Fatalf("send: status %d body %v", status, sent)
	}

	// --- accounts never expose passwords; delete cascades ---
	status, accounts := call(t, client, srv.URL, cookies, "GET", "/v1/mail/accounts", nil)
	if raw, _ := json.Marshal(accounts); status != http.StatusOK || strings.Contains(strings.ToLower(string(raw)), "password") {
		t.Fatalf("list accounts: status %d body %s", status, raw)
	}
	if status, _ := call(t, client, srv.URL, cookies, "DELETE", "/v1/mail/accounts/"+acctID, nil); status != http.StatusOK {
		t.Fatalf("delete account: status %d", status)
	}
	if status, _ := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages/"+htmlID, nil); status != http.StatusNotFound {
		t.Fatalf("message after account delete: status %d, want 404", status)
	}
}

func TestMailAPISend(t *testing.T) {
	smtpSrv := smtptest.Start(t)
	smtpSrv.EnablePlain("owner@example.com", "imap-password")
	stack := newStackWithMail(t, config.MailConfig{SendingEnabled: true, ConnectTimeout: 5 * time.Second})
	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)

	// An account that sends through the test SMTP server.
	status, created := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"label": "Owner", "imapHost": "imap.example.test", "imapPort": 993, "tlsMode": "TLS_MODE_TLS",
		"username": "owner@example.com", "password": "imap-password",
		"smtpHost": smtpSrv.Host(), "smtpPort": smtpSrv.Port(), "smtpTlsMode": "TLS_MODE_NONE",
	})
	if status != http.StatusOK {
		t.Fatalf("create account: status %d body %v", status, created)
	}
	acct := nested(created, "account")
	acctID := str(acct, "id")
	if str(acct, "smtpHost") != smtpSrv.Host() || acct["smtpPort"] != float64(smtpSrv.Port()) ||
		str(acct, "smtpTlsMode") != "TLS_MODE_NONE" {
		t.Fatalf("account SMTP settings = %v", acct)
	}
	if raw, _ := json.Marshal(created); strings.Contains(strings.ToLower(string(raw)), "imap-password") {
		t.Fatalf("password leaked in account response: %s", raw)
	}

	// Blank SMTP settings come back as the effective defaults derived from
	// the IMAP host.
	status, derived := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"label": "iCloud", "imapHost": "imap.mail.me.com", "imapPort": 993, "tlsMode": "TLS_MODE_TLS",
		"username": "me@icloud.example", "password": "pw",
	})
	if status != http.StatusOK {
		t.Fatalf("create derived account: status %d body %v", status, derived)
	}
	if a := nested(derived, "account"); str(a, "smtpHost") != "smtp.mail.me.com" || a["smtpPort"] != float64(587) ||
		str(a, "smtpTlsMode") != "TLS_MODE_STARTTLS" {
		t.Fatalf("derived SMTP settings = %v", a)
	}

	attData := []byte("attached text\n")
	status, sent := call(t, client, srv.URL, cookies, "POST", "/v1/mail/send", map[string]any{
		"accountId": acctID,
		"to":        []string{"Bob <bob@example.com>"},
		"cc":        []string{"carol@example.com"},
		"bcc":       []string{"dave@example.com"},
		"subject":   "Hello from Courier",
		"body":      "Hi Bob,\nSee attached.",
		"attachments": []map[string]any{{
			"filename": "note.txt", "contentType": "text/plain", "content": base64.StdEncoding.EncodeToString(attData),
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("send: status %d body %v", status, sent)
	}
	msgs := smtpSrv.Messages()
	if len(msgs) != 1 {
		t.Fatalf("SMTP server accepted %d messages, want 1", len(msgs))
	}
	got := msgs[0]
	if got.From != "owner@example.com" {
		t.Fatalf("envelope From = %q", got.From)
	}
	if strings.Join(got.To, ",") != "bob@example.com,carol@example.com,dave@example.com" {
		t.Fatalf("envelope recipients = %v", got.To)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(got.Data))
	if err != nil {
		t.Fatalf("parse delivered message: %v", err)
	}
	if parsed.Header.Get("Subject") != "Hello from Courier" {
		t.Fatalf("Subject = %q", parsed.Header.Get("Subject"))
	}
	if parsed.Header.Get("Bcc") != "" || strings.Contains(string(got.Data), "dave@example.com") {
		t.Fatal("Bcc recipient appears in the message")
	}
	if to, err := mail.ParseAddress(parsed.Header.Get("To")); err != nil || to.Address != "bob@example.com" || to.Name != "Bob" {
		t.Fatalf("To header = %q (%v)", parsed.Header.Get("To"), err)
	}
	mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("Content-Type = %q (%v)", parsed.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(parsed.Body, params["boundary"])
	decode := func(b []byte) []byte {
		clean := strings.NewReplacer("\r", "", "\n", "").Replace(string(b))
		out, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			t.Fatalf("decode base64 part: %v", err)
		}
		return out
	}
	textPart, err := mr.NextRawPart()
	if err != nil {
		t.Fatalf("text part: %v", err)
	}
	textBody, _ := io.ReadAll(textPart)
	decodedText, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(textBody)))
	if err != nil || string(decodedText) != "Hi Bob,\r\nSee attached.\r\n" {
		t.Fatalf("text part = %q (%v)", decodedText, err)
	}
	attPart, err := mr.NextPart()
	if err != nil {
		t.Fatalf("attachment part: %v", err)
	}
	attBody, _ := io.ReadAll(attPart)
	_, dispParams, err := mime.ParseMediaType(attPart.Header.Get("Content-Disposition"))
	if err != nil || dispParams["filename"] != "note.txt" {
		t.Fatalf("attachment disposition = %q (%v)", attPart.Header.Get("Content-Disposition"), err)
	}
	if !bytes.Equal(decode(attBody), attData) {
		t.Fatalf("attachment content = %q, want %q", decode(attBody), attData)
	}

	// Bad requests fail before reaching the SMTP server.
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
	}{
		"missing account":   {map[string]any{"to": []string{"bob@example.com"}, "subject": "x", "body": "y"}, http.StatusBadRequest},
		"no recipients":     {map[string]any{"accountId": acctID, "subject": "x", "body": "y"}, http.StatusBadRequest},
		"bad recipient":     {map[string]any{"accountId": acctID, "to": []string{"not an address"}, "subject": "x", "body": "y"}, http.StatusBadRequest},
		"unknown account":   {map[string]any{"accountId": "99999", "to": []string{"bob@example.com"}, "subject": "x", "body": "y"}, http.StatusNotFound},
		"subject linebreak": {map[string]any{"accountId": acctID, "to": []string{"bob@example.com"}, "subject": "x\r\ny", "body": "y"}, http.StatusBadRequest},
	} {
		status, res := call(t, client, srv.URL, cookies, "POST", "/v1/mail/send", tc.body)
		if status != tc.status {
			t.Errorf("%s: status %d body %v, want %d", name, status, res, tc.status)
		}
	}
	if n := len(smtpSrv.Messages()); n != 1 {
		t.Fatalf("SMTP server accepted %d messages after rejected requests, want 1", n)
	}

	// --- sending identity: display name and other send-as addresses ---
	putAccount := func(displayName string, sendAs []string) (int, map[string]any) {
		return call(t, client, srv.URL, cookies, "PUT", "/v1/mail/accounts/"+acctID, map[string]any{
			"label": "Owner", "imapHost": "imap.example.test", "imapPort": 993, "tlsMode": "TLS_MODE_TLS",
			"username": "owner@example.com",
			"smtpHost": smtpSrv.Host(), "smtpPort": smtpSrv.Port(), "smtpTlsMode": "TLS_MODE_NONE",
			"displayName": displayName, "sendAsAddresses": sendAs,
		})
	}
	status, updated := putAccount("Aaron Ogle", []string{"alias@example.com", "ALIAS@example.com"})
	if status != http.StatusOK {
		t.Fatalf("update account identity: status %d body %v", status, updated)
	}
	u := nested(updated, "account")
	if str(u, "displayName") != "Aaron Ogle" || fmt.Sprint(u["sendAsAddresses"]) != "[alias@example.com]" {
		t.Fatalf("updated account identity = %v, want Aaron Ogle and one deduplicated alias", u)
	}

	sendFrom := func(fromAddress, subject, body string) (int, map[string]any) {
		payload := map[string]any{
			"accountId": acctID, "to": []string{"bob@example.com"}, "subject": subject, "body": body,
		}
		if fromAddress != "" {
			payload["fromAddress"] = fromAddress
		}
		return call(t, client, srv.URL, cookies, "POST", "/v1/mail/send", payload)
	}

	// Sending as an alias: the envelope sender and the From header are the
	// alias, with the account's display name.
	status, sent = sendFrom("alias@example.com", "From alias", "Hi from the alias")
	if status != http.StatusOK {
		t.Fatalf("send as alias: status %d body %v", status, sent)
	}
	msgs = smtpSrv.Messages()
	if len(msgs) != 2 {
		t.Fatalf("SMTP server accepted %d messages, want 2", len(msgs))
	}
	if got := msgs[1]; got.From != "alias@example.com" {
		t.Fatalf("alias envelope From = %q, want alias@example.com", got.From)
	}
	parsed, err = mail.ReadMessage(bytes.NewReader(msgs[1].Data))
	if err != nil {
		t.Fatalf("parse alias message: %v", err)
	}
	fromHeader, err := mail.ParseAddress(parsed.Header.Get("From"))
	if err != nil || fromHeader.Name != "Aaron Ogle" || fromHeader.Address != "alias@example.com" {
		t.Fatalf("alias From header = %q (%v), want Aaron Ogle <alias@example.com>", parsed.Header.Get("From"), err)
	}

	// Sending without fromAddress uses the account's own address, still
	// with the display name.
	status, sent = sendFrom("", "Default identity", "Hi from the account")
	if status != http.StatusOK {
		t.Fatalf("send default identity: status %d body %v", status, sent)
	}
	msgs = smtpSrv.Messages()
	if len(msgs) != 3 || msgs[2].From != "owner@example.com" {
		t.Fatalf("default identity messages = %d, envelope From = %q; want 3 and owner@example.com", len(msgs), msgs[2].From)
	}
	parsed, err = mail.ReadMessage(bytes.NewReader(msgs[2].Data))
	if err != nil {
		t.Fatalf("parse default identity message: %v", err)
	}
	fromHeader, err = mail.ParseAddress(parsed.Header.Get("From"))
	if err != nil || fromHeader.Name != "Aaron Ogle" || fromHeader.Address != "owner@example.com" {
		t.Fatalf("default From header = %q (%v), want Aaron Ogle <owner@example.com>", parsed.Header.Get("From"), err)
	}

	// An address that is neither the account's nor one of its send-as
	// addresses is refused without reaching the SMTP server.
	if status, res := sendFrom("other@example.com", "Nope", "Not allowed"); status != http.StatusBadRequest {
		t.Fatalf("send as unlisted address: status %d body %v, want 400", status, res)
	}
	if n := len(smtpSrv.Messages()); n != 3 {
		t.Fatalf("SMTP server accepted %d messages after unlisted-address attempt, want 3", n)
	}

	// Invalid identity settings are rejected on update.
	if status, res := putAccount("Aaron", []string{"not an address"}); status != http.StatusBadRequest {
		t.Fatalf("update with invalid send-as address: status %d body %v, want 400", status, res)
	}
	if status, res := putAccount("Aaron\r\nBcc: x@example.com", nil); status != http.StatusBadRequest {
		t.Fatalf("update with line break in display name: status %d body %v, want 400", status, res)
	}
}

func TestCalendarAPIEndToEnd(t *testing.T) {
	stack := newStack(t)
	stack.DAV.AddCalendar("/me/calendars/work/", "Work", "#03a9f4")
	stack.DAV.AddCalendar("/me/calendars/tasks/", "Tasks", "", "VTODO")
	stack.DAV.AddObject("/me/calendars/work/", "/me/calendars/work/standup.ics",
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:standup\r\nDTSTAMP:20261218T080000Z\r\n"+
			"DTSTART:20261221T090000Z\r\nDTEND:20261221T093000Z\r\nSUMMARY:Team standup\r\nLOCATION:Room 4\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")

	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)

	status, created := call(t, client, srv.URL, cookies, "POST", "/v1/calendar/accounts", map[string]any{
		"label": "iCloud", "url": stack.DAVURL, "username": caldavtest.Username, "password": caldavtest.Password,
	})
	if status != http.StatusOK {
		t.Fatalf("create calendar account: status %d body %v", status, created)
	}
	acctID := str(nested(created, "account"), "id")
	if raw, _ := json.Marshal(created); strings.Contains(strings.ToLower(string(raw)), "password") {
		t.Fatalf("password leaked: %s", raw)
	}

	status, synced := call(t, client, srv.URL, cookies, "POST", "/v1/calendar/accounts/"+acctID+":sync", map[string]any{})
	if status != http.StatusOK || str(nested(synced, "account"), "lastError") != "" {
		t.Fatalf("calendar sync: status %d body %v", status, synced)
	}
	status, cals := call(t, client, srv.URL, cookies, "GET", "/v1/calendar/accounts/"+acctID+"/calendars", nil)
	list := cals["calendars"].([]any)
	if status != http.StatusOK || len(list) != 1 || str(list[0].(map[string]any), "name") != "Work" ||
		str(list[0].(map[string]any), "color") != "#03a9f4" {
		t.Fatalf("calendars: status %d body %v (task list should be skipped)", status, cals)
	}
	calID := str(list[0].(map[string]any), "id")

	status, events := call(t, client, srv.URL, cookies, "GET",
		"/v1/calendar/calendars/"+calID+"/events?from=2026-12-01T00:00:00Z&to=2027-01-01T00:00:00Z", nil)
	if status != http.StatusOK || len(events["events"].([]any)) != 1 {
		t.Fatalf("events: status %d body %v", status, events)
	}
	ev := events["events"].([]any)[0].(map[string]any)
	if str(ev, "summary") != "Team standup" || str(ev, "location") != "Room 4" || ev["allDay"] != false ||
		str(ev, "startAt") != "2026-12-21T09:00:00Z" {
		t.Fatalf("event = %v", ev)
	}
	eventID := str(ev, "id")
	status, one := call(t, client, srv.URL, cookies, "GET", "/v1/calendar/events/"+eventID, nil)
	if status != http.StatusOK || !strings.Contains(str(nested(one, "event"), "ical"), "BEGIN:VEVENT") {
		t.Fatalf("get event: status %d body %v", status, one)
	}
	// No window given: defaults to today onward and may legitimately be empty.
	if status, _ := call(t, client, srv.URL, cookies, "GET", "/v1/calendar/calendars/"+calID+"/events", nil); status != http.StatusOK {
		t.Fatalf("default window: status %d", status)
	}
	if status, _ := call(t, client, srv.URL, cookies, "GET",
		"/v1/calendar/calendars/"+calID+"/events?from=2027-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", nil); status != http.StatusBadRequest {
		t.Fatalf("inverted window: status %d, want 400", status)
	}
}

// mcpAccessToken runs the OAuth flow (DCR → consent → token) for an MCP
// client and returns a bearer token with the given scope.
func mcpAccessToken(t *testing.T, client *http.Client, base, cookies, scope string) string {
	t.Helper()
	res, err := client.Post(base+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Agent","redirect_uris":["http://localhost:5173/callback"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	if err := json.NewDecoder(res.Body).Decode(&reg); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("DCR: status %d body %v", res.StatusCode, reg)
	}
	clientID := reg["client_id"].(string)

	verifier := pkceVerifier(t)
	authorizeQuery := fmt.Sprintf("response_type=code&client_id=%s&redirect_uri=%s&scope=%s&code_challenge=%s&code_challenge_method=S256&resource=https://mail.test/mcp&state=xyz",
		url.QueryEscape(clientID), url.QueryEscape("http://localhost:5173/callback"), url.QueryEscape(scope), pkceS256(t, verifier))
	consent := consentPost(t, client, base, authorizeQuery, true)
	code, _ := redirectParams(t, consent["redirect"])
	access, _ := tokenRequest(t, client, base, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"client_id":     {clientID},
		"redirect_uri":  {"http://localhost:5173/callback"},
	})
	return access
}

// mcpCall sends one JSON-RPC request to /mcp and decodes the reply.
func mcpCall(t *testing.T, client *http.Client, base, token, method, params string) map[string]any {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
	req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("MCP %s: status %d body %s", method, res.StatusCode, b)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("MCP %s: %v body %s", method, err, b)
	}
	return out
}

// toolResult returns (decoded result JSON, iserror) of a tools/call.
func toolResult(t *testing.T, out map[string]any) (map[string]any, bool) {
	t.Helper()
	result, _ := out["result"].(map[string]any)
	if result == nil {
		t.Fatalf("no result in %v", out)
	}
	isErr, _ := result["isError"].(bool)
	if isErr {
		return nil, true
	}
	content := result["content"].([]any)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &decoded); err != nil {
		t.Fatalf("tool result is not JSON: %v", content)
	}
	return decoded, false
}

func TestMCPToolsServeRealMail(t *testing.T) {
	stack := newStack(t)
	inbox := stack.IMAP.Mailbox("INBOX")
	for i := 1; i <= 4; i++ {
		stack.IMAP.Add(inbox, msg(i, "Please pay invoice "+strconv.Itoa(i)))
	}
	targetUID := stack.IMAP.Add(inbox, msg(9, "unread via agent"))

	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)

	// Accounts are managed from the web UI only; an agent starts from the
	// account an existing setup provides.
	_, created := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"imapHost": stack.IMAP.Host(), "imapPort": stack.IMAP.Port(), "tlsMode": "TLS_MODE_NONE",
		"username": imaptest.Username, "password": imapPassword,
	})
	acctID := str(nested(created, "account"), "id")
	_, _ = call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{})

	access := mcpAccessToken(t, client, srv.URL, cookies, "read write")
	mcpCall(t, client, srv.URL, access, "initialize", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"0"}}`)

	// list_mail_accounts
	out := mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"list_mail_accounts","arguments":{}}`)
	accounts, isErr := toolResult(t, out)
	if isErr {
		t.Fatalf("list_mail_accounts failed: %v", out)
	}
	accts := accounts["accounts"].([]any)
	if len(accts) != 1 {
		t.Fatalf("accounts = %v", accounts)
	}
	if strings.Contains(fmt.Sprint(accts), "password") {
		t.Fatalf("MCP leaked a password field: %v", accts)
	}

	// trigger_mail_sync (write scope) → list_mail_folders → list_mail_messages
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"trigger_mail_sync","arguments":{"id":%q}}`, acctID))
	if _, isErr := toolResult(t, out); isErr {
		t.Fatalf("trigger_mail_sync failed: %v", out)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"list_mail_folders","arguments":{"accountId":%q}}`, acctID))
	folders, isErr := toolResult(t, out)
	if isErr {
		t.Fatalf("list_mail_folders failed: %v", out)
	}
	var folderID, archiveID string
	for _, f := range folders["folders"].([]any) {
		m := f.(map[string]any)
		switch {
		case m["kind"] == "MAIL_FOLDER_KIND_INBOX":
			folderID = m["id"].(string)
		case m["name"] == "Archive":
			archiveID = m["id"].(string)
		}
	}
	if folderID == "" || archiveID == "" {
		t.Fatalf("folders missing (inbox %q, archive %q): %v", folderID, archiveID, folders)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"list_mail_messages","arguments":{"folderId":%q,"pageSize":2}}`, folderID))
	page, isErr := toolResult(t, out)
	if isErr || len(page["messages"].([]any)) != 2 || page["nextPageToken"] == "" {
		t.Fatalf("list_mail_messages: isErr=%v %v", isErr, page)
	}
	first := page["messages"].([]any)[0].(map[string]any)
	if str(first, "bodyText") != "" {
		t.Fatalf("list tool returned a body: %v", first)
	}

	// search_mail_messages → get_mail_message → mark_mail_message_read
	out = mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"search_mail_messages","arguments":{"query":"invoice 2"}}`)
	hits, isErr := toolResult(t, out)
	if isErr || len(hits["messages"].([]any)) != 1 {
		t.Fatalf("search_mail_messages: isErr=%v %v", isErr, hits)
	}
	// Sender and recipient filters, with and without the full-text query.
	for _, args := range []string{
		`{"from":"ALICE@example.com","query":"invoice 2"}`,
		`{"to":"rita@example.com","query":"invoice 2"}`,
		`{"from":"alice@example.com","to":"rita@example.com"}`,
	} {
		out = mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"search_mail_messages","arguments":`+args+`}`)
		filtered, isErr := toolResult(t, out)
		want := 1
		if strings.Contains(args, `"to":"rita@example.com"}`) { // filter only: every synced message is to rita
			want = 5
		}
		if isErr || len(filtered["messages"].([]any)) != want {
			t.Fatalf("search_mail_messages %s: isErr=%v got %d messages, want %d (%v)", args, isErr, len(filtered["messages"].([]any)), want, filtered)
		}
	}
	// A filter matching nothing is an empty result, not an error; no filter
	// at all is an error the model can correct.
	out = mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"search_mail_messages","arguments":{"from":"nobody@example.com"}}`)
	if none, isErr := toolResult(t, out); isErr || none["messages"] != nil {
		t.Fatalf("search_mail_messages unmatched from: isErr=%v %v", isErr, none)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"search_mail_messages","arguments":{}}`)
	if _, isErr := toolResult(t, out); !isErr {
		t.Fatalf("search_mail_messages with no filter succeeded: %v", out)
	}
	// Paged search: limit and offset, with next_offset on pages that have more.
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		`{"name":"search_mail_messages","arguments":{"query":"invoice","limit":2,"offset":0}}`)
	pg, isErr := toolResult(t, out)
	if isErr || len(pg["messages"].([]any)) != 2 || pg["nextOffset"] != float64(2) {
		t.Fatalf("search page 1: isErr=%v %v", isErr, pg)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		`{"name":"search_mail_messages","arguments":{"query":"invoice","limit":2,"offset":2}}`)
	pg, isErr = toolResult(t, out)
	if isErr || len(pg["messages"].([]any)) != 2 {
		t.Fatalf("search page 2: isErr=%v %v", isErr, pg)
	}
	if _, more := pg["nextOffset"]; more {
		t.Fatalf("last search page carries nextOffset: %v", pg)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"get_mail_message","arguments":{"id":%q}}`, hits["messages"].([]any)[0].(map[string]any)["id"]))
	full, isErr := toolResult(t, out)
	if isErr || !strings.HasPrefix(str(nested(full, "message"), "bodyText"), "Please pay invoice 2") {
		t.Fatalf("get_mail_message: isErr=%v %v", isErr, full)
	}
	if str(nested(full, "message"), "bodyHtml") != "" {
		t.Fatalf("get_mail_message returned HTML unasked: %v", full)
	}
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"mark_mail_message_read","arguments":{"id":%q}}`, first["id"]))
	if _, isErr := toolResult(t, out); isErr {
		t.Fatalf("mark_mail_message_read failed: %v", out)
	}
	if !stack.IMAP.HasFlag(inbox, uint32(targetUID), v1imap.SeenFlag) {
		t.Fatal("mark_mail_message_read did not set \\Seen on the server")
	}

	// move_mail_messages: several messages into one folder in a single call.
	second := page["messages"].([]any)[1].(map[string]any)
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		fmt.Sprintf(`{"name":"move_mail_messages","arguments":{"ids":[%q,%q],"destinationFolderId":%q}}`,
			first["id"], second["id"], archiveID))
	movedBatch, isErr := toolResult(t, out)
	if isErr || len(movedBatch["messages"].([]any)) != 2 || movedBatch["failures"] != nil {
		t.Fatalf("move_mail_messages: isErr=%v %v", isErr, movedBatch)
	}
	for _, raw := range movedBatch["messages"].([]any) {
		if m := raw.(map[string]any); str(m, "folderId") != archiveID {
			t.Fatalf("move_mail_messages put a message in folder %s, want %s", str(m, "folderId"), archiveID)
		}
	}
	if n := len(stack.IMAP.Mailbox("Archive").Messages); n != 2 {
		t.Fatalf("archive on the server holds %d messages after move_mail_messages, want 2", n)
	}

	// Search can be limited to folders or exclude them: after the move,
	// Archive holds "invoice 4" and the message without "invoice".
	for _, tc := range []struct {
		args string
		want int
	}{
		{fmt.Sprintf(`{"query":"invoice","folderIds":[%q]}`, archiveID), 1},
		{fmt.Sprintf(`{"query":"invoice","excludeFolderIds":[%q]}`, archiveID), 3},
		{fmt.Sprintf(`{"query":"invoice","folderIds":[%q],"excludeFolderIds":[%q]}`, archiveID, archiveID), 0},
		{fmt.Sprintf(`{"query":"invoice","folderIds":[%q,%q]}`, folderID, archiveID), 4},
	} {
		out = mcpCall(t, client, srv.URL, access, "tools/call",
			`{"name":"search_mail_messages","arguments":`+tc.args+`}`)
		res, isErr := toolResult(t, out)
		got := 0
		if list, ok := res["messages"].([]any); ok {
			got = len(list)
		}
		if isErr || got != tc.want {
			t.Fatalf("search_mail_messages %s: isErr=%v got %d messages, want %d (%v)", tc.args, isErr, got, tc.want, res)
		}
	}
	// A folder that is not the user's is refused, not silently ignored.
	out = mcpCall(t, client, srv.URL, access, "tools/call",
		`{"name":"search_mail_messages","arguments":{"query":"invoice","folderIds":["999999"]}}`)
	if _, isErr := toolResult(t, out); !isErr {
		t.Fatalf("search_mail_messages with an unknown folder succeeded: %v", out)
	}

	// Bad arguments come back as tool errors the model can act on.
	out = mcpCall(t, client, srv.URL, access, "tools/call", `{"name":"get_mail_message","arguments":{"id":"not-a-number"}}`)
	if result, _ := out["result"].(map[string]any); result["isError"] != true {
		t.Fatalf("invalid arguments should be a tool error: %v", out)
	}

	// A read-only token cannot use write tools.
	readOnly := mcpAccessToken(t, client, srv.URL, cookies, "read")
	out = mcpCall(t, client, srv.URL, readOnly, "tools/call", `{"name":"mark_mail_message_read","arguments":{"id":1}}`)
	if result, _ := out["result"].(map[string]any); result["isError"] != true {
		t.Fatalf("write tool accepted a read-only token: %v", out)
	}
	// An unknown tool is a protocol error.
	if out := mcpCall(t, client, srv.URL, readOnly, "tools/call", `{"name":"create_mail_account","arguments":{}}`); out["error"] == nil {
		t.Fatalf("unknown tool should be a JSON-RPC error: %v", out)
	}
}

// TestMailAPIDeleteMovesMessageToTrash checks that deleting a message moves
// it to the account's Trash folder on the mail server, where it stays
// recoverable, and that an account without a Trash folder explains why it
// cannot delete.
func TestMailAPIDeleteMovesMessageToTrash(t *testing.T) {
	stack := newStack(t)
	inbox := stack.IMAP.Mailbox("INBOX")
	stack.IMAP.Add(inbox, msg(1, "Keep this one."))
	stack.IMAP.Add(inbox, msg(2, "Delete this one."))

	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)
	status, created := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"label": "Test", "imapHost": stack.IMAP.Host(), "imapPort": stack.IMAP.Port(),
		"tlsMode": "TLS_MODE_NONE", "username": imaptest.Username, "password": imapPassword,
	})
	if status != http.StatusOK {
		t.Fatalf("create account: status %d body %v", status, created)
	}
	acctID := str(nested(created, "account"), "id")
	sync := func() {
		t.Helper()
		if status, body := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{}); status != http.StatusOK {
			t.Fatalf("sync: status %d body %v", status, body)
		}
	}
	folderID := func(kind string) string {
		t.Helper()
		_, body := call(t, client, srv.URL, cookies, "GET", "/v1/mail/accounts/"+acctID+"/folders", nil)
		folders, _ := body["folders"].([]any)
		for _, f := range folders {
			folder := f.(map[string]any)
			if str(folder, "kind") == kind {
				return str(folder, "id")
			}
		}
		return ""
	}
	listIDs := func(folder string) []string {
		t.Helper()
		_, body := call(t, client, srv.URL, cookies, "GET", "/v1/mail/folders/"+folder+"/messages", nil)
		var out []string
		messages, _ := body["messages"].([]any)
		for _, m := range messages {
			out = append(out, str(m.(map[string]any), "id"))
		}
		return out
	}
	sync()
	inboxID := folderID("MAIL_FOLDER_KIND_INBOX")
	if inboxID == "" {
		t.Fatal("inbox folder not listed")
	}
	stored := listIDs(inboxID)
	if len(stored) != 2 {
		t.Fatalf("stored messages = %v, want 2", stored)
	}
	target := stored[0]

	// There is no Trash folder yet, so deleting explains why it cannot.
	// (The gateway reports a refused precondition as HTTP 400.)
	if status, body := call(t, client, srv.URL, cookies, "DELETE", "/v1/mail/messages/"+target, nil); status != http.StatusBadRequest {
		t.Fatalf("delete without a Trash folder: status %d body %v, want 400", status, body)
	} else if !strings.Contains(str(body, "message"), "Trash") {
		t.Fatalf("delete without a Trash folder gave %q, want it to mention the missing Trash folder", str(body, "message"))
	}
	if n := len(inbox.Messages); n != 2 {
		t.Fatalf("inbox on the server holds %d messages after a refused delete, want 2", n)
	}

	// A Trash folder appears on the server and the next sync picks it up.
	trash := stack.IMAP.Mailbox("Trash")
	sync()
	trashID := folderID("MAIL_FOLDER_KIND_TRASH")
	if trashID == "" {
		t.Fatal("trash folder not listed after it was created on the server")
	}
	if status, body := call(t, client, srv.URL, cookies, "DELETE", "/v1/mail/messages/"+target, nil); status != http.StatusOK {
		t.Fatalf("delete: status %d body %v", status, body)
	}
	if n := len(inbox.Messages); n != 1 {
		t.Fatalf("inbox on the server holds %d messages after delete, want 1", n)
	}
	if n := len(trash.Messages); n != 1 {
		t.Fatalf("trash on the server holds %d messages after delete, want 1", n)
	}
	if got := listIDs(inboxID); len(got) != 1 || got[0] == target {
		t.Fatalf("stored inbox = %v, want only the other message", got)
	}
	if got := listIDs(trashID); len(got) != 1 || got[0] != target {
		t.Fatalf("stored trash = %v, want the deleted message with its ID %s", got, target)
	}

	// Deleting it again is refused: it is already in Trash.
	if status, _ := call(t, client, srv.URL, cookies, "DELETE", "/v1/mail/messages/"+target, nil); status != http.StatusBadRequest {
		t.Fatalf("deleting a message that is already in Trash gave status %d, want 400", status)
	}
}
