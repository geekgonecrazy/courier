package mailsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"

	"github.com/geekgonecrazy/courier/core/unsub"
	"github.com/geekgonecrazy/courier/store"
)

// Body size limits. A message body is stored whole; these caps keep a
// malformed or hostile message (a "text" part of 500 MB) from exhausting
// memory. Attachments are described, never stored, and only scanned up to
// maxAttachmentScan bytes to measure them.
const (
	maxTextBody       = 2 << 20 // 2 MiB of plain text
	maxHTMLBody       = 5 << 20 // 5 MiB of HTML
	maxAttachmentScan = 64 << 20
	previewLen        = 500 // runes of plain text kept as the list preview
)

// parseMessage turns a raw MIME message into the row the store keeps.
//
// It never fails: a message whose MIME structure can't be understood is
// stored with whatever headers and bodies could be read rather than dropped,
// since the raw bytes are kept too.
func parseMessage(raw []byte, flags []string, internalDate time.Time) *store.MailMessage {
	m := &store.MailMessage{
		InternalAt: internalDate,
		Size:       int64(len(raw)),
		Raw:        raw,
	}
	sum := sha256.Sum256(raw)
	m.SHA256 = hex.EncodeToString(sum[:])
	if m.InternalAt.IsZero() {
		m.InternalAt = time.Now().UTC()
	}
	for _, f := range flags {
		switch strings.ToLower(f) {
		case "\\seen":
			m.Seen = true
		case "\\flagged":
			m.Flagged = true
		case "\\draft":
			m.Draft = true
		case "\\answered":
			m.Answered = true
		}
	}

	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && e == nil {
		return m
	}
	mh := mail.Header{Header: e.Header}
	if subj, err := mh.Subject(); err == nil {
		m.Subject = cleanText(subj)
	} else {
		m.Subject = cleanText(e.Header.Get("Subject"))
	}
	if id, err := mh.MessageID(); err == nil {
		m.MessageID = id
	}
	if from := parseAddressList(mh, "From"); len(from) > 0 {
		m.From = &from[0]
	}
	m.To = parseAddressList(mh, "To")
	m.Cc = parseAddressList(mh, "Cc")
	if date, err := mh.Date(); err == nil && !date.IsZero() {
		d := date.UTC()
		m.SentAt = &d
	}
	m.Participants = participantsLine(m.From, m.To, m.Cc)
	m.Unsubscribe = unsubscribeFromHeader(e.Header)

	readBodies(e, m)
	m.Preview = preview(m.BodyText)
	return m
}

// unsubscribeFromHeader reads the List-Unsubscribe, List-Unsubscribe-Post and
// List-ID headers from a parsed message header.
func unsubscribeFromHeader(h message.Header) store.MailUnsubscribeInfo {
	return unsub.ParseHeaders(h.Values("List-Unsubscribe"), h.Values("List-Unsubscribe-Post"), h.Values("List-ID"))
}

// parseUnsubscribeHeaders parses only the headers of a raw message for the
// list-unsubscribe metadata. Used when backfilling messages stored before the
// feature existed.
func parseUnsubscribeHeaders(raw []byte) store.MailUnsubscribeInfo {
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && e == nil {
		return store.MailUnsubscribeInfo{}
	}
	return unsubscribeFromHeader(e.Header)
}

// readBodies fills the plain-text and HTML bodies and the attachment list.
//
// Walk order is depth-first, so the first text/plain part of a
// multipart/alternative is the message's own text. Parts with a filename or
// an attachment disposition are never used as the body.
func readBodies(e *message.Entity, m *store.MailMessage) {
	_ = e.Walk(func(_ []int, part *message.Entity, err error) error {
		if part == nil {
			return nil
		}
		// err (unknown encoding or charset) is not fatal: the part's body
		// still yields whatever can be decoded.
		mediaType, _, _ := part.Header.ContentType()
		mediaType = strings.ToLower(mediaType)
		if strings.HasPrefix(mediaType, "multipart/") {
			// A container; its parts are visited on their own.
			return nil
		}
		disposition, _, _ := part.Header.ContentDisposition()
		disposition = strings.ToLower(disposition)
		// Filename() reads Content-Disposition's filename (and the
		// discouraged Content-Type name), decoding encoded words.
		filename, _ := (&mail.AttachmentHeader{Header: part.Header}).Filename()
		filename = cleanText(filename)
		textPart := mediaType == "text/plain" || mediaType == "text/html"
		// Any part with a file name is an attachment, except the text parts
		// that serve as the message body.
		isAttachment := disposition == "attachment" || (filename != "" && !textPart)

		switch {
		case mediaType == "text/plain" && !isAttachment && m.BodyText == "":
			m.BodyText = string(readLimited(part.Body, maxTextBody))
		case mediaType == "text/html" && !isAttachment && m.BodyHTML == "":
			m.BodyHTML = string(readLimited(part.Body, maxHTMLBody))
		case filename != "" || isAttachment || !textPart:
			// Not a body: describe it. Size is the decoded length, which is
			// only knowable by decoding, capped so a huge attachment costs
			// bounded time and no memory.
			att := store.MailAttachment{
				Filename:    filename,
				ContentType: mediaType,
				ContentID:   part.Header.Get("Content-Id"),
			}
			n, _ := io.Copy(io.Discard, io.LimitReader(part.Body, maxAttachmentScan))
			att.Size = n
			m.Attachments = append(m.Attachments, att)
		}
		return nil
	})
}

// readLimited reads up to limit bytes, returning what it got even if the
// part's encoding or charset is unknown.
func readLimited(r io.Reader, limit int) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, int64(limit)))
	return b
}

func addressToStore(a *mail.Address) *store.MailAddress {
	if a == nil {
		return nil
	}
	return &store.MailAddress{Name: cleanText(a.Name), Email: strings.TrimSpace(a.Address)}
}

// parseAddressList parses an address header, falling back to a
// comma-separated split when strict parsing fails: real mail contains
// addresses like "Bob" or display names with unbalanced quotes, and those
// should still show up rather than vanish.
func parseAddressList(h mail.Header, key string) []store.MailAddress {
	if h.Get(key) == "" {
		return nil
	}
	if addrs, err := h.AddressList(key); err == nil {
		out := make([]store.MailAddress, 0, len(addrs))
		for _, a := range addrs {
			if a != nil {
				out = append(out, *addressToStore(a))
			}
		}
		return out
	}
	var out []store.MailAddress
	for _, part := range strings.Split(h.Get(key), ",") {
		part = cleanText(part)
		if part == "" {
			continue
		}
		if a, err := mail.ParseAddress(part); err == nil {
			out = append(out, *addressToStore(a))
		} else {
			out = append(out, store.MailAddress{Email: part})
		}
	}
	return out
}

// participantsLine lists names and addresses for search: "Name <a@b>, ...".
func participantsLine(from *store.MailAddress, to, cc []store.MailAddress) string {
	var parts []string
	add := func(a *store.MailAddress) {
		if a == nil {
			return
		}
		if a.Name != "" {
			parts = append(parts, fmt.Sprintf("%s <%s>", a.Name, a.Email))
		} else {
			parts = append(parts, a.Email)
		}
	}
	add(from)
	for i := range to {
		add(&to[i])
	}
	for i := range cc {
		add(&cc[i])
	}
	return strings.Join(parts, ", ")
}

// cleanText collapses control characters and runs of whitespace; header
// values can contain newlines (folded headers) and stray control bytes.
func cleanText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || r == 0x7f:
			// Folded headers put a newline before the continuation; keep a
			// single space there.
			if !lastSpace && b.Len() > 0 {
				b.WriteRune(' ')
				lastSpace = true
			}
		case r < 0x20:
			// Drop other control characters (they can forge headers or hide
			// text in terminals).
		default:
			b.WriteRune(r)
			lastSpace = false
		}
	}
	return strings.TrimSpace(b.String())
}

// preview returns the first previewLen runes of a plain-text body on one line.
func preview(body string) string {
	var b strings.Builder
	n := 0
	lastSpace := false
	for _, r := range body {
		if n >= previewLen {
			break
		}
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			if !lastSpace && b.Len() > 0 {
				b.WriteRune(' ')
				n++
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		n++
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}
