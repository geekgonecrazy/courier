package mailsend

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/core/smtptest"
)

func TestResolveSettings(t *testing.T) {
	for _, tc := range []struct {
		name               string
		imapHost, smtpHost string
		smtpPort, smtpTLS  int32
		wantHost           string
		wantPort, wantTLS  int32
	}{
		{"gmail", "imap.gmail.com", "", 0, 0, "smtp.gmail.com", 465, TLSImplicit},
		{"icloud", "imap.mail.me.com", "", 0, 0, "smtp.mail.me.com", 587, TLSStartTLS},
		{"imap.* convention", "imap.fastmail.com", "", 0, 0, "smtp.fastmail.com", 587, TLSStartTLS},
		{"host without imap prefix", "mail.example.com", "", 0, 0, "mail.example.com", 587, TLSStartTLS},
		{"explicit settings win", "imap.gmail.com", "smtp.example.com", 2525, TLSNone, "smtp.example.com", 2525, TLSNone},
		{"explicit host keeps provider port defaults", "imap.gmail.com", "smtp.example.com", 0, 0, "smtp.example.com", 465, TLSImplicit},
		{"port 465 implies implicit TLS", "imap.fastmail.com", "", 465, 0, "smtp.fastmail.com", 465, TLSImplicit},
		{"none without a port uses 25", "imap.fastmail.com", "", 0, TLSNone, "smtp.fastmail.com", 25, TLSNone},
		{"explicit tls on a generic host", "mail.example.com", "", 0, TLSImplicit, "mail.example.com", 465, TLSImplicit},
	} {
		got := ResolveSettings(tc.imapHost, tc.smtpHost, tc.smtpPort, tc.smtpTLS)
		if got.Host != tc.wantHost || got.Port != tc.wantPort || got.TLS != tc.wantTLS {
			t.Errorf("%s: ResolveSettings = %+v, want host %s port %d tls %d", tc.name, got, tc.wantHost, tc.wantPort, tc.wantTLS)
		}
	}
}

func addr(t *testing.T, s string) mail.Address {
	t.Helper()
	a, err := mail.ParseAddress(s)
	if err != nil {
		t.Fatal(err)
	}
	return *a
}

func decodeQP(t *testing.T, s string) string {
	t.Helper()
	b, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(s)))
	if err != nil {
		t.Fatalf("decode quoted-printable: %v", err)
	}
	return string(b)
}

func decodeBase64Body(t *testing.T, s string) string {
	t.Helper()
	clean := strings.NewReplacer("\r", "", "\n", "").Replace(s)
	b, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	return string(b)
}

func assertCRLF(t *testing.T, raw []byte) {
	t.Helper()
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\n' && (i == 0 || raw[i-1] != '\r') {
			t.Fatalf("bare LF in message at byte %d", i)
		}
	}
}

func TestBuildMessagePlain(t *testing.T) {
	msg := Message{
		From:    addr(t, "Alice Example <alice@example.com>"),
		To:      []mail.Address{addr(t, "bob@example.com")},
		Cc:      []mail.Address{addr(t, "Carol <carol@example.com>")},
		Bcc:     []mail.Address{addr(t, "hidden@example.com")},
		Subject: "Grüße aus Berlin",
		Text:    "Hello\nline two",
	}
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	raw, id, err := BuildMessage(msg, now)
	if err != nil {
		t.Fatalf("BuildMessage: %v", err)
	}
	assertCRLF(t, raw)

	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse message: %v", err)
	}
	from, err := mail.ParseAddress(m.Header.Get("From"))
	if err != nil || from.Name != "Alice Example" || from.Address != "alice@example.com" {
		t.Fatalf("From = %q (%v)", m.Header.Get("From"), err)
	}
	to, err := mail.ParseAddress(m.Header.Get("To"))
	if err != nil || to.Address != "bob@example.com" {
		t.Fatalf("To = %q (%v)", m.Header.Get("To"), err)
	}
	cc, err := mail.ParseAddress(m.Header.Get("Cc"))
	if err != nil || cc.Address != "carol@example.com" {
		t.Fatalf("Cc = %q (%v)", m.Header.Get("Cc"), err)
	}
	if v := m.Header.Get("Bcc"); v != "" {
		t.Fatalf("Bcc appears in the headers: %q", v)
	}
	if strings.Contains(string(raw), "hidden@example.com") {
		t.Fatal("Bcc recipient appears in the message")
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if err != nil || subject != msg.Subject {
		t.Fatalf("Subject decoded = %q (%v), want %q", subject, err, msg.Subject)
	}
	if m.Header.Get("Message-ID") != "<"+id+">" || !strings.HasSuffix(id, "@example.com") {
		t.Fatalf("Message-ID header = %q, id = %q", m.Header.Get("Message-ID"), id)
	}
	date, err := mail.ParseDate(m.Header.Get("Date"))
	if err != nil || !date.Equal(now) {
		t.Fatalf("Date = %q (%v)", m.Header.Get("Date"), err)
	}
	if ct := m.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cte := m.Header.Get("Content-Transfer-Encoding"); cte != "quoted-printable" {
		t.Fatalf("Content-Transfer-Encoding = %q, want quoted-printable", cte)
	}
	// From is a named address; the bare recipient is written without angle
	// brackets, as mail clients do.
	if got := m.Header.Get("To"); got != "bob@example.com" {
		t.Fatalf("To header = %q, want bare address", got)
	}
	body, err := io.ReadAll(m.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeQP(t, string(body)); got != "Hello\r\nline two\r\n" {
		t.Fatalf("body = %q, want CRLF-normalized text", got)
	}
}

func TestBuildMessageAttachments(t *testing.T) {
	payload := []byte{0, 1, 2, 3, 0xFF}
	msg := Message{
		From:    addr(t, "alice@example.com"),
		To:      []mail.Address{addr(t, "bob@example.com")},
		Subject: "Invoice",
		Text:    "See attached",
		Attachments: []Attachment{
			{Filename: "Rechnung.pdf", ContentType: "application/pdf", Content: payload},
			{Filename: "notes.txt", Content: []byte("hello")},
		},
	}
	raw, _, err := BuildMessage(msg, time.Now())
	if err != nil {
		t.Fatalf("BuildMessage: %v", err)
	}
	assertCRLF(t, raw)

	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse message: %v", err)
	}
	mediaType, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" || params["boundary"] == "" {
		t.Fatalf("Content-Type = %q (%v)", m.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(m.Body, params["boundary"])

	// NextRawPart: the part as sent, with its Content-Transfer-Encoding
	// header (NextPart hides that header and decodes quoted-printable).
	part, err := mr.NextRawPart()
	if err != nil {
		t.Fatalf("text part: %v", err)
	}
	textBody, _ := io.ReadAll(part)
	if !strings.HasPrefix(part.Header.Get("Content-Type"), "text/plain") ||
		part.Header.Get("Content-Transfer-Encoding") != "quoted-printable" ||
		decodeQP(t, string(textBody)) != "See attached\r\n" {
		t.Fatalf("text part = %q, %q", part.Header, textBody)
	}

	part, err = mr.NextPart()
	if err != nil {
		t.Fatalf("first attachment: %v", err)
	}
	data, _ := io.ReadAll(part)
	disp, dparams, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil || disp != "attachment" || dparams["filename"] != "Rechnung.pdf" {
		t.Fatalf("first attachment disposition = %q (%v)", part.Header.Get("Content-Disposition"), err)
	}
	ctype, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || ctype != "application/pdf" {
		t.Fatalf("first attachment type = %q (%v)", part.Header.Get("Content-Type"), err)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\r", "", "\n", "").Replace(string(data)))
	if err != nil || !bytes.Equal(decoded, payload) {
		t.Fatalf("first attachment data = %v (%v), want %v", decoded, err, payload)
	}

	part, err = mr.NextPart()
	if err != nil {
		t.Fatalf("second attachment: %v", err)
	}
	data, _ = io.ReadAll(part)
	ctype, _, err = mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || ctype != "application/octet-stream" {
		t.Fatalf("second attachment type = %q (%v), want octet-stream default", part.Header.Get("Content-Type"), err)
	}
	if decodeBase64Body(t, string(data)) != "hello" {
		t.Fatalf("second attachment = %q", data)
	}
}

func TestBuildMessageRejectsUnsafeInput(t *testing.T) {
	valid := Message{
		From: addr(t, "alice@example.com"),
		To:   []mail.Address{addr(t, "bob@example.com")},
	}
	for name, mutate := range map[string]func(*Message){
		"no recipients":       func(m *Message) { m.To = nil },
		"invalid recipient":   func(m *Message) { m.To = []mail.Address{{Address: "not-an-address@@x"}} },
		"empty from":          func(m *Message) { m.From = mail.Address{} },
		"subject line break":  func(m *Message) { m.Subject = "hi\r\nBcc: evil@example.com" },
		"header injection":    func(m *Message) { m.To = []mail.Address{{Address: "a@b.com\r\nX: y"}} },
		"filename line break": func(m *Message) { m.Attachments = []Attachment{{Filename: "a\r\nb", Content: []byte("x")}} },
	} {
		m := valid
		mutate(&m)
		if _, _, err := BuildMessage(m, time.Now()); err == nil {
			t.Errorf("%s: BuildMessage accepted the message", name)
		}
	}
}

func plainConfig(srv *smtptest.Server) Config {
	return Config{
		Host: srv.Host(), Port: srv.Port(), TLS: TLSNone,
		Username: "alice@example.com", Password: "s3cret",
		ConnectTimeout: 5 * time.Second,
	}
}

func testMessage(t *testing.T) Message {
	t.Helper()
	return Message{
		From: addr(t, "Alice Example <alice@example.com>"),
		To:   []mail.Address{addr(t, "bob@example.com")},
		Cc:   []mail.Address{addr(t, "carol@example.com")},
		Bcc:  []mail.Address{addr(t, "dave@example.com")},
		Text: "Please pay the invoice.\nThanks!",
		Attachments: []Attachment{
			{Filename: "invoice.txt", ContentType: "text/plain", Content: []byte("total: 7")},
		},
	}
}

func TestSendPlainAccount(t *testing.T) {
	srv := smtptest.Start(t)
	srv.EnablePlain("alice@example.com", "s3cret")
	ctx := context.Background()
	msg := testMessage(t)
	msg.Subject = "Invoice 7"

	sent, err := Send(ctx, plainConfig(srv), msg)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(sent.Raw) == 0 || sent.MessageID == "" {
		t.Fatalf("Send returned %+v", sent)
	}
	got := srv.Messages()
	if len(got) != 1 {
		t.Fatalf("server accepted %d messages, want 1", len(got))
	}
	m := got[0]
	if m.From != "alice@example.com" {
		t.Fatalf("envelope From = %q", m.From)
	}
	// To, Cc and Bcc all receive the mail (envelope recipients).
	if strings.Join(m.To, ",") != "bob@example.com,carol@example.com,dave@example.com" {
		t.Fatalf("envelope To = %v", m.To)
	}
	if !bytes.Equal(m.Data, sent.Raw) {
		t.Fatal("the server did not receive the bytes Send reported")
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(m.Data))
	if err != nil {
		t.Fatalf("parse delivered message: %v", err)
	}
	if parsed.Header.Get("Subject") != "Invoice 7" {
		t.Fatalf("Subject = %q", parsed.Header.Get("Subject"))
	}
	if parsed.Header.Get("Bcc") != "" || strings.Contains(string(m.Data), "dave@example.com") {
		t.Fatal("Bcc recipient leaked into the message headers or body")
	}
	if attempts := srv.AuthAttempts(); len(attempts) != 1 || attempts[0] != "PLAIN" {
		t.Fatalf("auth attempts = %v, want [PLAIN]", attempts)
	}

	// Wrong credentials are a login failure and the server accepts nothing.
	bad := plainConfig(srv)
	bad.Password = "wrong"
	if _, err := Send(ctx, bad, msg); err == nil || !strings.Contains(err.Error(), "SMTP login") {
		t.Fatalf("Send with the wrong password = %v, want an SMTP login error", err)
	}
	if n := len(srv.Messages()); n != 1 {
		t.Fatalf("server accepted %d messages after a failed login, want 1", n)
	}

	// A refused recipient fails the send.
	srv.RejectRecipient("nobody@example.com")
	refused := msg
	refused.To = []mail.Address{addr(t, "nobody@example.com")}
	if _, err := Send(ctx, plainConfig(srv), refused); err == nil || !strings.Contains(err.Error(), "SMTP recipient nobody@example.com") {
		t.Fatalf("Send to a refused recipient = %v", err)
	}
	if n := len(srv.Messages()); n != 1 {
		t.Fatalf("server accepted %d messages after a refused recipient, want 1", n)
	}

	// Local mistakes fail before any connection is opened.
	for name, mutate := range map[string]func(*Config, *Message){
		"no host":     func(c *Config, _ *Message) { c.Host = "" },
		"no username": func(c *Config, _ *Message) { c.Username = "" },
		"no recipients": func(_ *Config, m *Message) {
			m.To, m.Cc, m.Bcc = nil, nil, nil
		},
		"bad subject": func(_ *Config, m *Message) { m.Subject = "a\nb" },
	} {
		c, m := plainConfig(srv), msg
		mutate(&c, &m)
		if _, err := Send(ctx, c, m); err == nil {
			t.Errorf("%s: Send succeeded", name)
		}
	}
}

func TestSendGoogleXOAuth2(t *testing.T) {
	srv := smtptest.Start(t)
	srv.EnableXOAuth2("alice@gmail.com", "ya29.token-1")
	ctx := context.Background()
	msg := testMessage(t)
	msg.From = addr(t, "alice@gmail.com")
	msg.Subject = "Via Gmail"

	calls := 0
	cfg := Config{
		Host: srv.Host(), Port: srv.Port(), TLS: TLSNone,
		Username: "alice@gmail.com", ConnectTimeout: 5 * time.Second,
		OAuth2: func(context.Context) (string, error) {
			calls++
			return "ya29.token-1", nil
		},
	}
	if _, err := Send(ctx, cfg, msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if calls != 1 {
		t.Fatalf("token source called %d times, want 1", calls)
	}
	if got := srv.Messages(); len(got) != 1 || got[0].From != "alice@gmail.com" {
		t.Fatalf("server messages = %+v", got)
	}
	if attempts := srv.AuthAttempts(); len(attempts) != 1 || attempts[0] != "XOAUTH2" {
		t.Fatalf("auth attempts = %v, want [XOAUTH2]", attempts)
	}

	// A refused token ends with an error, not a hang, and sends nothing.
	bad := cfg
	bad.OAuth2 = func(context.Context) (string, error) { return "expired-token", nil }
	if _, err := Send(ctx, bad, msg); err == nil || !strings.Contains(err.Error(), "SMTP login") {
		t.Fatalf("Send with a refused token = %v, want an SMTP login error", err)
	}
	// A token source failure is reported as itself.
	failing := cfg
	failing.OAuth2 = func(context.Context) (string, error) { return "", errors.New("Google access was revoked") }
	if _, err := Send(ctx, failing, msg); err == nil || !strings.Contains(err.Error(), "Google access was revoked") {
		t.Fatalf("Send with a failing token source = %v", err)
	}
	if n := len(srv.Messages()); n != 1 {
		t.Fatalf("server accepted %d messages after failed token attempts, want 1", n)
	}
}

func TestSendOverTLS(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		srv  func(testing.TB) *smtptest.Server
		tls  int32
	}{
		{"implicit TLS", smtptest.StartImplicitTLS, TLSImplicit},
		{"STARTTLS", smtptest.StartStartTLS, TLSStartTLS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.srv(t)
			srv.EnablePlain("alice@example.com", "s3cret")
			cfg := plainConfig(srv)
			cfg.TLS = tc.tls
			cfg.InsecureSkipVerify = true
			msg := testMessage(t)
			if _, err := Send(ctx, cfg, msg); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if got := srv.Messages(); len(got) != 1 {
				t.Fatalf("server accepted %d messages, want 1", len(got))
			}
		})
	}
}
