// Package mailsend sends mail over SMTP for Courier's web UI.
//
// Accounts that sign in with a password authenticate to SMTP with the same
// username and password (SASL PLAIN over TLS). Google accounts authenticate
// with SASL XOAUTH2, using an access token minted from the account's
// encrypted refresh token (core/google), which is what Gmail's SMTP server
// accepts.
package mailsend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// TLS modes, mirroring courierv1.TlsMode.
const (
	// TLSImplicit is implicit TLS: TLS from the first byte (submissions,
	// usually port 465).
	TLSImplicit int32 = 1
	// TLSStartTLS starts in plaintext and upgrades with STARTTLS before
	// logging in (submission, usually port 587).
	TLSStartTLS int32 = 2
	// TLSNone is unencrypted. Only sensible for a test server on localhost.
	TLSNone int32 = 3
)

// Settings is the SMTP endpoint to use for a mail account.
type Settings struct {
	Host string
	Port int32
	TLS  int32
}

// ResolveSettings fills the SMTP settings stored on a mail account with
// defaults derived from its IMAP host: an empty SMTP host becomes
// smtp.<domain> for imap.<domain> (smtp.gmail.com for imap.gmail.com,
// smtp.mail.me.com for imap.mail.me.com); an unspecified TLS mode follows
// the provider (implicit TLS for Gmail, STARTTLS otherwise; a 465 port is
// implicit TLS); and a zero port follows the TLS mode (465, 587 or 25).
func ResolveSettings(imapHost, smtpHost string, smtpPort, smtpTLS int32) Settings {
	imapHost = strings.TrimSpace(imapHost)
	host := strings.TrimSpace(smtpHost)
	if host == "" {
		host = defaultSMTPHost(imapHost)
	}
	mode := smtpTLS
	if mode == 0 {
		switch {
		case strings.EqualFold(imapHost, "imap.gmail.com"), strings.EqualFold(host, "smtp.gmail.com"):
			mode = TLSImplicit
		case smtpPort == 465:
			mode = TLSImplicit
		default:
			mode = TLSStartTLS
		}
	}
	port := smtpPort
	if port == 0 {
		switch mode {
		case TLSImplicit:
			port = 465
		case TLSNone:
			port = 25
		default:
			port = 587
		}
	}
	return Settings{Host: host, Port: port, TLS: mode}
}

// defaultSMTPHost guesses the SMTP server from the IMAP host by the
// convention providers follow: imap.gmail.com → smtp.gmail.com,
// imap.<domain> → smtp.<domain>; a host without the "imap." prefix is taken
// as the mail host itself.
func defaultSMTPHost(imapHost string) string {
	h := strings.TrimSpace(imapHost)
	lower := strings.ToLower(h)
	switch lower {
	case "imap.gmail.com":
		return "smtp.gmail.com"
	case "imap.mail.me.com":
		return "smtp.mail.me.com"
	}
	if strings.HasPrefix(lower, "imap.") {
		return "smtp." + h[len("imap."):]
	}
	return h
}

// Config is how to reach an account's SMTP server and who to log in as.
type Config struct {
	Host string
	Port int32
	TLS  int32 // TLSImplicit, TLSStartTLS or TLSNone
	// Username is the login (the account's username, an email address).
	Username string
	// Password logs in to password accounts (SASL PLAIN). OAuth2, when set,
	// is used instead for Google accounts: it returns an access token for
	// the account's encrypted refresh token.
	Password string
	OAuth2   func(ctx context.Context) (string, error)
	// ConnectTimeout bounds dialing and the TLS handshake; zero means 30s.
	ConnectTimeout time.Duration
	// InsecureSkipVerify skips certificate verification. For tests only.
	InsecureSkipVerify bool
}

// Attachment is one file attached to an outgoing message.
type Attachment struct {
	Filename    string
	ContentType string // empty: application/octet-stream
	Content     []byte
}

// Message is one email to send. From is the account's address; Bcc
// recipients get the message but are not named in its headers.
type Message struct {
	From        mail.Address
	To, Cc, Bcc []mail.Address
	Subject     string
	// Text is the plain-text body.
	Text        string
	Attachments []Attachment
}

// Sent describes what Send delivered: the message exactly as transmitted
// (headers and MIME body), for saving a copy in the account's Sent folder.
type Sent struct {
	Raw       []byte
	MessageID string
}

// Send delivers msg through the configured SMTP server.
func Send(ctx context.Context, cfg Config, msg Message) (Sent, error) {
	raw, messageID, err := BuildMessage(msg, time.Now())
	if err != nil {
		return Sent{}, err
	}
	if err := ctx.Err(); err != nil {
		return Sent{}, err
	}
	if err := deliver(ctx, cfg, msg, raw); err != nil {
		return Sent{}, err
	}
	return Sent{Raw: raw, MessageID: messageID}, nil
}

// deliver opens the SMTP session, logs in, and hands over raw to every
// envelope recipient (To, Cc and Bcc).
func deliver(ctx context.Context, cfg Config, msg Message, raw []byte) error {
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return errors.New("SMTP server is not configured")
	}
	if strings.TrimSpace(cfg.Username) == "" {
		return errors.New("SMTP username is not configured")
	}
	port := cfg.Port
	if port <= 0 {
		if cfg.TLS == TLSImplicit {
			port = 465
		} else {
			port = 587
		}
	}
	timeout := cfg.ConnectTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tlsConfig := &tls.Config{ServerName: host, InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // opt-in for tests
	addr := net.JoinHostPort(host, strconv.Itoa(int(port)))
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if cfg.TLS == TLSImplicit {
		td := &tls.Dialer{NetDialer: dialer, Config: tlsConfig}
		conn, err = td.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connect to SMTP server %s: %w", addr, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("SMTP greeting from %s: %w", host, err)
	}
	defer c.Close()
	if cfg.TLS == TLSStartTLS {
		if err := c.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("SMTP STARTTLS: %w", err)
		}
	}

	auth, err := authFor(ctx, cfg)
	if err != nil {
		return err
	}
	if err := c.Auth(auth); err != nil {
		return fmt.Errorf("SMTP login as %s: %w", cfg.Username, err)
	}
	if err := c.Mail(msg.From.Address); err != nil {
		return fmt.Errorf("SMTP sender %s: %w", msg.From.Address, err)
	}
	recipients := make([]string, 0, len(msg.To)+len(msg.Cc)+len(msg.Bcc))
	for _, list := range [][]mail.Address{msg.To, msg.Cc, msg.Bcc} {
		for _, a := range list {
			recipients = append(recipients, a.Address)
		}
	}
	for _, rcpt := range recipients {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("SMTP recipient %s: %w", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	// The server has accepted the message; a failing QUIT does not undo that.
	_ = c.Quit()
	return nil
}

// authFor picks the SASL mechanism: XOAUTH2 for Google accounts, PLAIN with
// the account's password otherwise.
func authFor(ctx context.Context, cfg Config) (smtp.Auth, error) {
	if cfg.OAuth2 != nil {
		token, err := cfg.OAuth2(ctx)
		if err != nil {
			return nil, fmt.Errorf("get Google access token: %w", err)
		}
		if token == "" || containsNewline(token) {
			return nil, errors.New("Google access token is empty or malformed")
		}
		return &xoauth2Auth{username: cfg.Username, token: token}, nil
	}
	return smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host), nil
}

// xoauth2Auth is SASL XOAUTH2 for net/smtp: the whole credential travels in
// the initial response,
//
//	user=<address>^auth=Bearer <access token>^^
//
// where ^ is SOH (0x01), as Gmail's SMTP server expects.
type xoauth2Auth struct {
	username string
	token    string
}

func (a *xoauth2Auth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, errors.New("xoauth2: refusing to send an access token over an unencrypted connection")
	}
	return "XOAUTH2", []byte(xoauth2Initial(a.username, a.token)), nil
}

func xoauth2Initial(username, token string) string {
	return "user=" + username + "\x01auth=Bearer " + token + "\x01\x01"
}

// Next answers the challenge a server sends when it refused the token (a
// base64 JSON status) with an empty response, so the exchange ends with an
// error instead of waiting for more.
func (a *xoauth2Auth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

func isLocalhost(name string) bool {
	if name == "localhost" {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && ip.IsLoopback()
}

func containsNewline(s string) bool { return strings.ContainsAny(s, "\r\n") }

func validAddress(a mail.Address, what string) error {
	if strings.TrimSpace(a.Address) == "" {
		return fmt.Errorf("%s address is empty", what)
	}
	if containsNewline(a.Address) || containsNewline(a.Name) {
		return fmt.Errorf("%s address contains a line break", what)
	}
	if _, err := mail.ParseAddress(a.Address); err != nil {
		return fmt.Errorf("%s address %q is not valid", what, a.Address)
	}
	return nil
}

// BuildMessage renders msg as RFC 5322 bytes: a plain-text body (base64) or,
// with attachments, multipart/mixed with the text part first. Headers and
// body use CRLF line endings throughout. It returns the bytes and the
// message's Message-ID (without angle brackets).
func BuildMessage(msg Message, now time.Time) (raw []byte, messageID string, err error) {
	if msg.From.Address == "" {
		return nil, "", errors.New("from address is required")
	}
	if err := validAddress(msg.From, "from"); err != nil {
		return nil, "", err
	}
	if len(msg.To)+len(msg.Cc)+len(msg.Bcc) == 0 {
		return nil, "", errors.New("at least one recipient is required")
	}
	for _, list := range [][]mail.Address{msg.To, msg.Cc, msg.Bcc} {
		for _, a := range list {
			if err := validAddress(a, "recipient"); err != nil {
				return nil, "", err
			}
		}
	}
	if containsNewline(msg.Subject) {
		return nil, "", errors.New("subject must not contain line breaks")
	}
	for _, att := range msg.Attachments {
		if containsNewline(att.Filename) || containsNewline(att.ContentType) {
			return nil, "", errors.New("attachment filename or content type contains a line break")
		}
	}
	messageID = newMessageID(msg.From.Address, now)

	var b bytes.Buffer
	writeHeader(&b, "From", formatAddress(msg.From))
	writeHeader(&b, "To", joinAddresses(msg.To))
	if len(msg.Cc) > 0 {
		writeHeader(&b, "Cc", joinAddresses(msg.Cc))
	}
	// Bcc recipients get the message through RCPT TO only; they are not
	// named in its headers.
	writeHeader(&b, "Subject", encodeHeader(msg.Subject))
	writeHeader(&b, "Date", now.UTC().Format(time.RFC1123Z))
	writeHeader(&b, "Message-ID", "<"+messageID+">")
	writeHeader(&b, "MIME-Version", "1.0")

	// Text is quoted-printable, not base64: an encoded transfer of a short
	// plain-text body is unusual in real mail and spam filters score it
	// (base64 "disguised" text), while quoted-printable keeps ASCII text
	// readable and is what mail clients send for UTF-8 text.
	text := textBody(msg.Text)
	if len(msg.Attachments) == 0 {
		writeHeader(&b, "Content-Type", "text/plain; charset=utf-8")
		writeHeader(&b, "Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := writeQuotedPrintable(&b, text); err != nil {
			return nil, "", fmt.Errorf("build message: %w", err)
		}
		return b.Bytes(), messageID, nil
	}

	mw := multipart.NewWriter(&b)
	writeHeader(&b, "Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": mw.Boundary()}))
	b.WriteString("\r\n")

	textHeader := textproto.MIMEHeader{}
	textHeader.Set("Content-Type", "text/plain; charset=utf-8")
	textHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	part, err := mw.CreatePart(textHeader)
	if err != nil {
		return nil, "", fmt.Errorf("build message: %w", err)
	}
	if err := writeQuotedPrintable(part, text); err != nil {
		return nil, "", fmt.Errorf("build message: %w", err)
	}
	for _, att := range msg.Attachments {
		name := att.Filename
		if strings.TrimSpace(name) == "" {
			name = "attachment"
		}
		ctype := strings.TrimSpace(att.ContentType)
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		if _, _, err := mime.ParseMediaType(ctype); err != nil {
			ctype = "application/octet-stream"
		}
		ct := mime.FormatMediaType(ctype, map[string]string{"name": name})
		if ct == "" {
			ct = "application/octet-stream"
		}
		cd := mime.FormatMediaType("attachment", map[string]string{"filename": name})
		if cd == "" {
			cd = `attachment; filename="attachment"`
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", ct)
		h.Set("Content-Disposition", cd)
		h.Set("Content-Transfer-Encoding", "base64")
		part, err := mw.CreatePart(h)
		if err != nil {
			return nil, "", fmt.Errorf("build message attachment: %w", err)
		}
		if _, err := part.Write([]byte(base64Lines(att.Content))); err != nil {
			return nil, "", fmt.Errorf("build message attachment: %w", err)
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", fmt.Errorf("build message: %w", err)
	}
	return b.Bytes(), messageID, nil
}

func writeHeader(b *bytes.Buffer, name, value string) {
	b.WriteString(name)
	b.WriteString(": ")
	// Long header values are folded at whitespace to stay under the 998
	// octet line limit.
	if len(name)+len(value)+2 > 900 && strings.Contains(value, " ") {
		writeFolded(b, value)
	} else {
		b.WriteString(value)
	}
	b.WriteString("\r\n")
}

// writeFolded writes value, continuing long lines after a space with CRLF
// and a leading space.
func writeFolded(b *bytes.Buffer, value string) {
	line := 0
	for i, word := range strings.SplitAfter(value, " ") {
		if i > 0 && line+len(word) > 76 {
			b.WriteString("\r\n")
			line = 0
			if !strings.HasPrefix(word, " ") {
				b.WriteString(" ")
				line = 1
			}
		}
		b.WriteString(word)
		line += len(word)
	}
}

// formatAddress renders an address the way mail clients do: bare address
// when there is no display name ("a@example.com", not "<a@example.com>"),
// otherwise "Name <a@example.com>".
func formatAddress(a mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.String()
}

func joinAddresses(list []mail.Address) string {
	out := make([]string, 0, len(list))
	for i := range list {
		out = append(out, formatAddress(list[i]))
	}
	return strings.Join(out, ", ")
}

// textBody normalizes line endings to CRLF and ends the text with CRLF.
func textBody(s string) string {
	s = normalizeCRLF(s)
	if !strings.HasSuffix(s, "\r\n") {
		s += "\r\n"
	}
	return s
}

func writeQuotedPrintable(w io.Writer, s string) error {
	qp := quotedprintable.NewWriter(w)
	if _, err := qp.Write([]byte(s)); err != nil {
		return err
	}
	return qp.Close()
}

// encodeHeader makes a header value safe: plain printable ASCII goes through
// as is, anything else is RFC 2047 encoded.
func encodeHeader(s string) string {
	for _, r := range s {
		if r < 32 || r > 126 {
			return mime.QEncoding.Encode("utf-8", s)
		}
	}
	return s
}

func normalizeCRLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// base64Lines encodes data as base64 wrapped at 76 characters per line with
// CRLF line endings (RFC 2045).
func base64Lines(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	for len(enc) > 76 {
		b.WriteString(enc[:76])
		b.WriteString("\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc)
	return b.String()
}

// newMessageID mints a globally unique Message-ID with the sender's domain.
func newMessageID(from string, now time.Time) string {
	domain := "localhost"
	if at := strings.LastIndex(from, "@"); at >= 0 && at+1 < len(from) {
		domain = from[at+1:]
	}
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(now.UnixNano(), 36) + "@" + domain
	}
	return strconv.FormatInt(now.UnixNano(), 36) + "." + hex.EncodeToString(b) + "@" + domain
}
