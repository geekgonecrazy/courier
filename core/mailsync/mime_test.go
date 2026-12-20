package mailsync

import (
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

func TestParseMessageSimple(t *testing.T) {
	raw := "From: Alice Example <alice@example.com>\r\n" +
		"To: rita@example.com, Bob\r\n" +
		"Subject: =?utf-8?q?Caf=C3=A9_meeting?=\r\n" +
		"Date: Tue, 16 Dec 2025 09:15:00 +0100\r\n" +
		"Message-ID: <abc@example.com>\r\n" +
		"Content-Type: text/plain; charset=iso-8859-1\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" +
		"See you at the caf=E9.\r\nBye\r\n"
	m := parseMessage([]byte(raw), []string{"\\Seen", "\\Flagged"}, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC))
	if m.Subject != "Café meeting" {
		t.Errorf("subject = %q", m.Subject)
	}
	if m.From == nil || m.From.Name != "Alice Example" || m.From.Email != "alice@example.com" {
		t.Errorf("from = %+v", m.From)
	}
	if len(m.To) != 2 || m.To[1].Email != "Bob" || m.To[1].Name != "" {
		t.Errorf("to = %+v", m.To)
	}
	if !m.Seen || !m.Flagged || m.Draft || m.Answered {
		t.Errorf("flags = %+v", m)
	}
	if m.BodyText != "See you at the café.\r\nBye\r\n" {
		t.Errorf("body (charset + quoted-printable not decoded) = %q", m.BodyText)
	}
	if m.Preview != "See you at the café. Bye" {
		t.Errorf("preview = %q", m.Preview)
	}
	if m.SentAt == nil || m.SentAt.UTC() != time.Date(2025, 12, 16, 8, 15, 0, 0, time.UTC) {
		t.Errorf("sent_at = %v", m.SentAt)
	}
	if m.InternalAt != time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC) {
		t.Errorf("internal_at = %v", m.InternalAt)
	}
	if m.Size != int64(len(raw)) || string(m.Raw) != raw || len(m.SHA256) != 64 {
		t.Errorf("raw bookkeeping: size=%d", m.Size)
	}
	if m.Participants != "Alice Example <alice@example.com>, rita@example.com, Bob" {
		t.Errorf("participants = %q", m.Participants)
	}
}

func TestParseMessageRobustness(t *testing.T) {
	internal := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		raw   string
		check func(m *store.MailMessage) bool
	}{
		{
			name: "not MIME at all",
			raw:  "this is not a header line\r\n\r\njust text\r\n",
			check: func(m *store.MailMessage) bool {
				return m.Subject == "" && m.From == nil && m.BodyText == "" && string(m.Raw) == "this is not a header line\r\n\r\njust text\r\n"
			},
		},
		{
			name: "empty",
			raw:  "",
			check: func(m *store.MailMessage) bool {
				return m.Size == 0 && m.From == nil && m.SHA256 != ""
			},
		},
		{
			name: "unknown charset",
			raw:  "From: a@b.c\r\nSubject: hello\r\nContent-Type: text/plain; charset=x-no-such-charset\r\n\r\nplain ascii body\r\n",
			check: func(m *store.MailMessage) bool {
				return m.Subject == "hello" && strings.Contains(m.BodyText, "plain ascii body")
			},
		},
		{
			name: "unknown transfer encoding",
			raw:  "From: a@b.c\r\nSubject: hello\r\nContent-Transfer-Encoding: x-bogus\r\n\r\nbody\r\n",
			check: func(m *store.MailMessage) bool {
				return m.Subject == "hello" && strings.Contains(m.BodyText, "body")
			},
		},
		{
			name:  "invalid date",
			raw:   "From: a@b.c\r\nSubject: hello\r\nDate: not a date\r\n\r\nbody\r\n",
			check: func(m *store.MailMessage) bool { return m.SentAt == nil },
		},
		{
			name:  "no from",
			raw:   "Subject: anonymous\r\n\r\nbody\r\n",
			check: func(m *store.MailMessage) bool { return m.From == nil && m.Subject == "anonymous" },
		},
		{
			name: "html only",
			raw:  "From: a@b.c\r\nSubject: newsletter\r\nContent-Type: text/html\r\n\r\n<p>Buy now</p>\r\n",
			check: func(m *store.MailMessage) bool {
				return m.BodyText == "" && m.BodyHTML == "<p>Buy now</p>\r\n" && m.Preview == ""
			},
		},
		{
			name: "folded headers and header injection",
			raw:  "From: a@b.c\r\nSubject: Hi\r\n Bcc: evil@example.com\r\nX-Long: one\r\n\ttwo\r\n\r\nbody\x00with\x07controls\r\n",
			// The continuation line is part of the Subject value: it can't
			// become a header of its own.
			check: func(m *store.MailMessage) bool {
				return m.Subject == "Hi Bcc: evil@example.com" && m.Preview == "body with controls"
			},
		},
		{
			name: "inline image and attachment",
			raw: "From: a@b.c\r\nSubject: pic\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
				"--b\r\nContent-Type: text/plain\r\n\r\nhello\r\n" +
				"--b\r\nContent-Type: image/png\r\nContent-Disposition: inline; filename=\"logo.png\"\r\nContent-Id: <logo>\r\nContent-Transfer-Encoding: base64\r\n\r\niVBORw0KGgo=\r\n" +
				"--b\r\nContent-Type: application/zip\r\nContent-Disposition: attachment; filename=\"data.zip\"\r\n\r\nPK\r\n" +
				"--b--\r\n",
			check: func(m *store.MailMessage) bool {
				return m.BodyText == "hello" && len(m.Attachments) == 2 &&
					m.Attachments[0].Filename == "logo.png" && m.Attachments[0].ContentID == "<logo>" &&
					m.Attachments[0].Size == 8 && m.Attachments[1].ContentType == "application/zip"
			},
		},
		{
			name: "long body is previewed not truncated",
			raw:  "From: a@b.c\r\nSubject: long\r\n\r\n" + strings.Repeat("word ", 2000),
			check: func(m *store.MailMessage) bool {
				return len([]rune(m.Preview)) <= previewLen && strings.HasSuffix(strings.TrimSpace(m.BodyText), "word")
			},
		},
	}
	for _, c := range cases {
		m := parseMessage([]byte(c.raw), nil, internal)
		if !c.check(m) {
			t.Errorf("%s: unexpected parse result subject=%q from=%v sent=%v body=%q html=%q atts=%+v preview=%q",
				c.name, m.Subject, m.From, m.SentAt, truncate(m.BodyText, 80), truncate(m.BodyHTML, 80),
				m.Attachments, truncate(m.Preview, 80))
		}
		if m.Size != int64(len(c.raw)) {
			t.Errorf("%s: size %d", c.name, m.Size)
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func TestParseMessageUnsubscribeHeaders(t *testing.T) {
	raw := "From: News <news@example.com>\r\n" +
		"To: rita@example.com\r\n" +
		"Subject: Weekly news\r\n" +
		"List-ID: Example News <News.Example.com>\r\n" +
		"List-Unsubscribe: <mailto:unsub@example.com?subject=unsubscribe>,\r\n" +
		" <https://example.com/unsub?token=abc>\r\n" +
		"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n" +
		"Content-Type: text/plain\r\n\r\n" +
		"Hello\r\n"
	m := parseMessage([]byte(raw), nil, time.Now())
	if !m.Unsubscribe.HasUnsubscribe() || !m.Unsubscribe.OneClick || m.Unsubscribe.ListID != "news.example.com" {
		t.Fatalf("unsubscribe info = %+v", m.Unsubscribe)
	}
	if len(m.Unsubscribe.URIs) != 2 || m.Unsubscribe.URIs[1] != "https://example.com/unsub?token=abc" {
		t.Fatalf("unsubscribe uris = %v", m.Unsubscribe.URIs)
	}
	if m.AfterUnsubscribe {
		t.Fatal("new message flagged as after unsubscribe")
	}

	// Plain mail has none of it.
	plain := parseMessage([]byte("From: a@b.c\r\nSubject: hi\r\n\r\nbody\r\n"), nil, time.Now())
	if plain.Unsubscribe.HasUnsubscribe() || plain.Unsubscribe.ListID != "" || plain.Unsubscribe.OneClick {
		t.Fatalf("plain message unsubscribe = %+v", plain.Unsubscribe)
	}

	// Backfill only needs headers and reaches the same result.
	if got := parseUnsubscribeHeaders([]byte(raw)); got.OneClick != m.Unsubscribe.OneClick || len(got.URIs) != 2 || got.ListID != m.Unsubscribe.ListID {
		t.Fatalf("parseUnsubscribeHeaders = %+v, want %+v", got, m.Unsubscribe)
	}
}
