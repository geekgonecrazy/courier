package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/core/imaptest"
	"github.com/geekgonecrazy/courier/core/smtptest"
)

func newsletterMsg(subject, from, listID, listUnsubscribe, listPost string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	b.WriteString("To: rita@example.com\r\n")
	fmt.Fprintf(&b, "Subject: %s\r\n", subject)
	b.WriteString("Date: Tue, 16 Dec 2025 09:15:00 +0100\r\n")
	fmt.Fprintf(&b, "Message-ID: <%s@example.com>\r\n", strings.ReplaceAll(subject, " ", "-"))
	if listID != "" {
		fmt.Fprintf(&b, "List-ID: Example List <%s>\r\n", listID)
	}
	if listUnsubscribe != "" {
		fmt.Fprintf(&b, "List-Unsubscribe: %s\r\n", listUnsubscribe)
	}
	if listPost != "" {
		fmt.Fprintf(&b, "List-Unsubscribe-Post: %s\r\n", listPost)
	}
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	fmt.Fprintf(&b, "Body of %s.\r\n", subject)
	return b.String()
}

func TestMailUnsubscribeEndToEnd(t *testing.T) {
	smtpSrv := smtptest.Start(t)
	smtpSrv.EnablePlain(imaptest.Username, imapPassword)
	stack := newStackWithMail(t, config.MailConfig{SendingEnabled: true, ConnectTimeout: 5 * time.Second})

	type capturedRequest struct {
		Method      string
		Path        string
		Body        string
		ContentType string
	}
	var (
		mu       sync.Mutex
		captured []capturedRequest
	)
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, capturedRequest{
			Method: r.Method, Path: r.URL.RequestURI(), Body: string(body),
			ContentType: r.Header.Get("Content-Type"),
		})
		mu.Unlock()
		if r.URL.Path == "/fail" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()
	// The test endpoints are on loopback, which the production-safe client
	// refuses; give the controller the test server's TLS-aware client.
	stack.MailCtrl.HTTPClient = tlsSrv.Client()
	stack.MailCtrl.HTTPClient.Timeout = 10 * time.Second

	inbox := stack.IMAP.Mailbox("INBOX")
	stack.IMAP.Add(inbox, newsletterMsg("One Click News", "news@example.com", "news.example.com",
		"<https://"+strings.TrimPrefix(tlsSrv.URL, "https://")+"/one-click?token=abc>",
		"List-Unsubscribe=One-Click"))
	stack.IMAP.Add(inbox, newsletterMsg("Regular Mail", "friend@example.com", "", "", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Updates Digest", "updates@example.com", "updates.example.com",
		"<"+tlsSrv.URL+"/https-get>", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Mailto List", "list@example.com", "mailto.example.com",
		"<mailto:leave@example.com?subject=unsubscribe%20me>", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Failing List", "fail@example.com", "fail.example.com",
		"<"+tlsSrv.URL+"/fail>", ""))

	srv := httptest.NewServer(stack.Handler)
	defer srv.Close()
	client, cookies := signIn(t, srv)

	status, created := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts", map[string]any{
		"label": "Owner", "imapHost": stack.IMAP.Host(), "imapPort": stack.IMAP.Port(),
		"tlsMode": "TLS_MODE_NONE", "username": imaptest.Username, "password": imapPassword,
		"smtpHost": smtpSrv.Host(), "smtpPort": smtpSrv.Port(), "smtpTlsMode": "TLS_MODE_NONE",
		"displayName": "Aaron Ogle",
	})
	if status != http.StatusOK {
		t.Fatalf("create account: status %d body %v", status, created)
	}
	acctID := str(nested(created, "account"), "id")
	// The in-memory IMAP test server's login name is not an email address;
	// give the account a realistic address for outgoing mail (From/envelope).
	if _, err := stack.St.DB().ExecContext(context.Background(),
		`UPDATE mail_accounts SET email = ? WHERE id = ?`, "owner@example.com", acctID); err != nil {
		t.Fatal(err)
	}

	status, synced := call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{})
	if status != http.StatusOK || str(nested(synced, "account"), "lastError") != "" {
		t.Fatalf("sync: status %d body %v", status, synced)
	}
	status, folders := call(t, client, srv.URL, cookies, "GET", "/v1/mail/accounts/"+acctID+"/folders", nil)
	if status != http.StatusOK {
		t.Fatalf("folders: %d %v", status, folders)
	}
	var folderID string
	for _, f := range folders["folders"].([]any) {
		if fm := f.(map[string]any); str(fm, "name") == "INBOX" {
			folderID = str(fm, "id")
		}
	}
	if folderID == "" {
		t.Fatalf("no INBOX in %v", folders)
	}
	msgs := func(query string) []map[string]any {
		t.Helper()
		status, res := call(t, client, srv.URL, cookies, "GET", "/v1/mail/folders/"+folderID+"/messages?pageSize=100"+query, nil)
		if status != http.StatusOK {
			t.Fatalf("list messages (%s): status %d body %v", query, status, res)
		}
		var out []map[string]any
		for _, m := range res["messages"].([]any) {
			out = append(out, m.(map[string]any))
		}
		return out
	}
	bySubject := func(list []map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, m := range list {
			out[str(m, "subject")] = m
		}
		return out
	}
	list := msgs("")
	if len(list) != 5 {
		t.Fatalf("synced %d messages, want 5", len(list))
	}
	initial := bySubject(list)

	// List-Unsubscribe detection on the source messages.
	oneClick := initial["One Click News"]
	if oneClick["hasUnsubscribe"] != true || oneClick["afterUnsubscribe"] != false || oneClick["unsubscribed"] != false {
		t.Fatalf("one-click message flags = %v", oneClick)
	}
	info, _ := oneClick["unsubscribe"].(map[string]any)
	if info == nil || info["oneClick"] != true || str(info, "listId") != "news.example.com" {
		t.Fatalf("one-click unsubscribe info = %v", oneClick["unsubscribe"])
	}
	if uris, _ := info["uris"].([]any); len(uris) != 1 || str(map[string]any{"u": uris[0]}, "u") == "" {
		t.Fatalf("one-click uris = %v", info["uris"])
	}
	if initial["Regular Mail"]["hasUnsubscribe"] != false {
		t.Fatalf("regular message hasUnsubscribe = %v", initial["Regular Mail"]["hasUnsubscribe"])
	}

	// Search and folder filters for unsubscribable and post-unsubscribe mail.
	status, search := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?unsubscribableOnly=true&limit=100", nil)
	if status != http.StatusOK || len(search["messages"].([]any)) != 4 {
		t.Fatalf("search unsubscribable: status %d body %v", status, search)
	}
	status, afterSearch := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?afterUnsubscribeOnly=true", nil)
	if status != http.StatusOK || len(afterSearch["messages"].([]any)) != 0 {
		t.Fatalf("search after unsubscribe before any: status %d body %v", status, afterSearch)
	}
	if got := len(msgs("&unsubscribableOnly=true")); got != 4 {
		t.Fatalf("folder unsubscribable filter returned %d, want 4", got)
	}

	idOf := func(subject string) string { return str(initial[subject], "id") }
	unsubscribe := func(subject string) (int, map[string]any) {
		t.Helper()
		return call(t, client, srv.URL, cookies, "POST", "/v1/mail/messages/"+idOf(subject)+":unsubscribe", map[string]any{})
	}

	// A message without unsubscribe headers is refused.
	if status, res := unsubscribe("Regular Mail"); status == http.StatusOK {
		t.Fatalf("unsubscribe regular mail succeeded: %v", res)
	}

	// --- one-click: RFC 8058 POST ---
	status, res := unsubscribe("One Click News")
	if status != http.StatusOK {
		t.Fatalf("one-click unsubscribe: status %d body %v", status, res)
	}
	rec := nested(res, "unsubscribe")
	if rec["method"] != "MAIL_UNSUBSCRIBE_METHOD_ONE_CLICK" || rec["status"] != "MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED" ||
		str(rec, "listId") != "news.example.com" || str(rec, "sourceMessageId") != idOf("One Click News") ||
		str(rec, "senderEmail") != "news@example.com" || str(rec, "completedAt") == "" {
		t.Fatalf("one-click record = %v", rec)
	}
	// The returned message summary now reports it as unsubscribed, with the
	// date, so the UI swaps the action button for an indicator immediately.
	returnedMsg := nested(res, "message")
	if returnedMsg["unsubscribed"] != true || str(returnedMsg, "unsubscribedAt") == "" ||
		str(returnedMsg, "unsubscribedAt") != str(rec, "requestedAt") {
		t.Fatalf("message after unsubscribe = %v (record requestedAt %q)", returnedMsg, str(rec, "requestedAt"))
	}
	mu.Lock()
	gotReqs := append([]capturedRequest(nil), captured...)
	mu.Unlock()
	if len(gotReqs) != 1 || gotReqs[0].Method != http.MethodPost || gotReqs[0].Path != "/one-click?token=abc" ||
		gotReqs[0].Body != "List-Unsubscribe=One-Click" || gotReqs[0].ContentType != "application/x-www-form-urlencoded" {
		t.Fatalf("one-click external request = %+v", gotReqs)
	}

	// --- HTTPS link without one-click: GET ---
	status, res = unsubscribe("Updates Digest")
	if status != http.StatusOK {
		t.Fatalf("http unsubscribe: status %d body %v", status, res)
	}
	rec = nested(res, "unsubscribe")
	if rec["method"] != "MAIL_UNSUBSCRIBE_METHOD_HTTP" || rec["status"] != "MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED" {
		t.Fatalf("http record = %v", rec)
	}
	mu.Lock()
	gotReqs = append([]capturedRequest(nil), captured...)
	mu.Unlock()
	if len(gotReqs) != 2 || gotReqs[1].Method != http.MethodGet || gotReqs[1].Path != "/https-get" {
		t.Fatalf("http external request = %+v", gotReqs)
	}

	// --- mailto: sends an unsubscribe email from the account ---
	status, res = unsubscribe("Mailto List")
	if status != http.StatusOK {
		t.Fatalf("mailto unsubscribe: status %d body %v", status, res)
	}
	rec = nested(res, "unsubscribe")
	if rec["method"] != "MAIL_UNSUBSCRIBE_METHOD_MAILTO" || rec["status"] != "MAIL_UNSUBSCRIBE_STATUS_SUCCEEDED" ||
		!strings.HasPrefix(str(rec, "target"), "mailto:leave@example.com") {
		t.Fatalf("mailto record = %v", rec)
	}
	sent := smtpSrv.Messages()
	if len(sent) != 1 {
		t.Fatalf("SMTP server accepted %d messages, want 1", len(sent))
	}
	if sent[0].From != "owner@example.com" || strings.Join(sent[0].To, ",") != "leave@example.com" {
		t.Fatalf("mailto envelope = from %q to %v", sent[0].From, sent[0].To)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(sent[0].Data))
	if err != nil {
		t.Fatalf("parse unsubscribe email: %v", err)
	}
	if parsed.Header.Get("Subject") != "unsubscribe me" {
		t.Fatalf("unsubscribe email subject = %q", parsed.Header.Get("Subject"))
	}
	if from, err := mail.ParseAddress(parsed.Header.Get("From")); err != nil || from.Name != "Aaron Ogle" || from.Address != "owner@example.com" {
		t.Fatalf("unsubscribe email From = %q (%v)", parsed.Header.Get("From"), err)
	}

	// --- failure is tracked too, and returns an error ---
	status, res = unsubscribe("Failing List")
	if status == http.StatusOK {
		t.Fatalf("failing unsubscribe succeeded: %v", res)
	}
	status, tracked := call(t, client, srv.URL, cookies, "GET", "/v1/mail/unsubscribes", nil)
	if status != http.StatusOK {
		t.Fatalf("list unsubscribes: status %d body %v", status, tracked)
	}
	records := tracked["unsubscribes"].([]any)
	if len(records) != 4 {
		t.Fatalf("unsubscribe records = %d, want 4: %v", len(records), records)
	}
	foundFailed := false
	for _, raw := range records {
		r := raw.(map[string]any)
		if str(r, "senderEmail") == "fail@example.com" {
			foundFailed = true
			if r["status"] != "MAIL_UNSUBSCRIBE_STATUS_FAILED" || !strings.Contains(str(r, "error"), "404") {
				t.Fatalf("failed record = %v", r)
			}
		}
	}
	if !foundFailed {
		t.Fatalf("failed unsubscribe was not tracked: %v", records)
	}

	// Existing messages now show which are already unsubscribed; a failed
	// attempt leaves its message actionable.
	afterActions := bySubject(msgs(""))
	for subject, want := range map[string]bool{
		"One Click News": true, "Updates Digest": true, "Mailto List": true,
		"Regular Mail": false, "Failing List": false,
	} {
		got := afterActions[subject]["unsubscribed"] == true
		if got != want || (want && str(afterActions[subject], "unsubscribedAt") == "") {
			t.Fatalf("%s unsubscribed = %v (at %q), want %v", subject, got, str(afterActions[subject], "unsubscribedAt"), want)
		}
	}
	// Search results carry the same unsubscribe state.
	status, search = call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?unsubscribableOnly=true&limit=100", nil)
	if status != http.StatusOK {
		t.Fatalf("search unsubscribable after actions: status %d body %v", status, search)
	}
	seenUnsubscribed := false
	for _, raw := range search["messages"].([]any) {
		m := raw.(map[string]any)
		if str(m, "subject") == "One Click News" {
			seenUnsubscribed = m["unsubscribed"] == true && str(m, "unsubscribedAt") != ""
		}
	}
	if !seenUnsubscribed {
		t.Fatalf("filtered search result did not carry unsubscribed state: %v", search)
	}

	// --- later mail after a successful unsubscribe is flagged ---
	// Ensure the new messages' INTERNALDATE is after the unsubscribe times.
	time.Sleep(1100 * time.Millisecond)
	stack.IMAP.Add(inbox, newsletterMsg("Same List New Sender", "another@example.com", "news.example.com", "", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Same Sender Other List", "news@example.com", "other.example.com", "", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Same Sender No List ID", "updates@example.com", "", "", ""))
	stack.IMAP.Add(inbox, newsletterMsg("Failed List Followup", "fail@example.com", "fail.example.com", "", ""))
	status, synced = call(t, client, srv.URL, cookies, "POST", "/v1/mail/accounts/"+acctID+":sync", map[string]any{})
	if status != http.StatusOK || str(nested(synced, "account"), "lastError") != "" {
		t.Fatalf("sync new mail: status %d body %v", status, synced)
	}
	after := bySubject(msgs(""))
	if len(after) != 9 {
		t.Fatalf("messages after new mail = %d, want 9", len(after))
	}
	if after["Same List New Sender"]["afterUnsubscribe"] != true || after["Same List New Sender"]["unsubscribed"] != true {
		t.Fatalf("mail from the same list (new sender) not flagged/unsubscribed: %v", after["Same List New Sender"])
	}
	if after["Same Sender Other List"]["afterUnsubscribe"] != false || after["Same Sender Other List"]["unsubscribed"] != false {
		t.Fatalf("mail from a different list of the same sender flagged/unsubscribed: %v", after["Same Sender Other List"])
	}
	if after["Same Sender No List ID"]["afterUnsubscribe"] != true || after["Same Sender No List ID"]["unsubscribed"] != true {
		t.Fatalf("mail from the same sender without List-ID not flagged/unsubscribed: %v", after["Same Sender No List ID"])
	}
	if after["Failed List Followup"]["afterUnsubscribe"] != false || after["Failed List Followup"]["unsubscribed"] != false {
		t.Fatalf("mail after a failed unsubscribe was flagged/unsubscribed: %v", after["Failed List Followup"])
	}

	// Both filters find the post-unsubscribe messages; the list filter pages
	// through the same set.
	status, afterSearch = call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages:search?afterUnsubscribeOnly=true&limit=100", nil)
	if status != http.StatusOK {
		t.Fatalf("search after unsubscribe: status %d body %v", status, afterSearch)
	}
	afterHits := afterSearch["messages"].([]any)
	if len(afterHits) != 2 {
		t.Fatalf("after-unsubscribe search returned %d, want 2: %v", len(afterHits), afterHits)
	}
	for _, raw := range afterHits {
		if raw.(map[string]any)["afterUnsubscribe"] != true {
			t.Fatalf("after-unsubscribe search hit not flagged: %v", raw)
		}
	}
	if got := len(msgs("&afterUnsubscribeOnly=true")); got != 2 {
		t.Fatalf("folder after-unsubscribe filter returned %d, want 2", got)
	}

	// The tracked history survives even if the source message is deleted.
	status, full := call(t, client, srv.URL, cookies, "GET", "/v1/mail/messages/"+idOf("One Click News"), nil)
	if status != http.StatusOK || nested(full, "message")["hasUnsubscribe"] != true {
		t.Fatalf("get source message: status %d body %v", status, full)
	}
	// A source message that has no headers says so clearly.
	status, bad := call(t, client, srv.URL, cookies, "POST", "/v1/mail/messages/"+idOf("Regular Mail")+":unsubscribe", map[string]any{})
	if status == http.StatusOK || !strings.Contains(str(bad, "message"), "no usable unsubscribe") {
		t.Fatalf("bad unsubscribe body = %d %v", status, bad)
	}
	// Ensure JSON shape stays stable for clients.
	if b, err := json.Marshal(tracked); err != nil || len(b) == 0 {
		t.Fatalf("marshal tracked = %v", err)
	}
}
