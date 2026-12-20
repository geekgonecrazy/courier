// Package imaptest provides an in-memory IMAP server for tests: go-imap v1's
// server over its memory backend, with a mutable UIDVALIDITY. The sync
// engine's client is go-imap v2, so tests using this server also prove the
// two libraries speak the same protocol.
package imaptest

import (
	"bytes"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v1imap "github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/server"
	"github.com/emersion/go-sasl"
)

// Credentials of the single user the server knows.
const (
	Username = "username"
	Password = "password"
)

// xoauth2Mech is the SASL mechanism the server offers once EnableXOAUTH2
// armed it; the client side lives in the sync engine (xoauth2.go).
const xoauth2Mech = "XOAUTH2"

type Server struct {
	mem  *memory.Backend
	be   *validityBackend
	srv  *server.Server
	user backend.User
	addr string

	mu         sync.Mutex
	xoUser     string // XOAUTH2 pair EnableXOAUTH2 armed; "" = off
	xoToken    string
	xoAttempts []XOAuth2Attempt
	logins     int // accepted password logins (LOGIN and AUTH=PLAIN)
}

// XOAuth2Attempt is one SASL XOAUTH2 exchange the server has seen.
type XOAuth2Attempt struct {
	OK       bool   // the token was accepted
	Response string // the client's initial response, in the clear
}

// Start boots a server on a loopback port with an empty INBOX plus "Sent"
// and "Archive" mailboxes. It accepts plaintext logins (tests only ever run
// it on loopback) and stops at the end of the test.
func Start(t testing.TB) *Server {
	t.Helper()
	mem := memory.New()
	validity := uint32(1)
	s := &Server{}
	be := &validityBackend{Backend: mem, validity: &validity, onLogin: s.recordLogin}
	srv := server.New(be)
	srv.AllowInsecureAuth = true
	srv.ErrorLog = discardLogger{}
	srv.EnableAuth(xoauth2Mech, func(conn server.Conn) sasl.Server {
		return &xoauth2Server{srv: s, conn: conn}
	})

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close(); _ = l.Close() })

	// The raw user gives tests direct access to the mailboxes.
	user, err := mem.Login(nil, Username, Password)
	if err != nil {
		t.Fatal(err)
	}
	s.mem, s.be, s.srv, s.user, s.addr = mem, be, srv, user, l.Addr().String()
	// memory.New() seeds INBOX with a message: start empty instead.
	inbox := s.Mailbox("INBOX")
	inbox.Messages = nil
	for _, name := range []string{"Sent", "Archive"} {
		if err := user.CreateMailbox(name); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// Host and Port are where the server listens.
func (s *Server) Host() string {
	host, _, _ := net.SplitHostPort(s.addr)
	return host
}

func (s *Server) Port() int32 {
	_, p, _ := net.SplitHostPort(s.addr)
	n, _ := strconv.Atoi(p)
	return int32(n)
}

// Mailbox returns the user's mailbox, creating it when missing.
func (s *Server) Mailbox(name string) *memory.Mailbox {
	mb, err := s.user.GetMailbox(name)
	if err != nil {
		if err := s.user.CreateMailbox(name); err != nil {
			panic("imaptest: create mailbox " + name + ": " + err.Error())
		}
		mb, err = s.user.GetMailbox(name)
		if err != nil {
			panic("imaptest: get mailbox " + name + ": " + err.Error())
		}
	}
	return mb.(*memory.Mailbox)
}

// Add appends a raw message to a mailbox and returns its UID.
func (s *Server) Add(mbox *memory.Mailbox, raw string, flags ...string) uint32 {
	if err := mbox.CreateMessage(flags, time.Now(), bytes.NewReader([]byte(raw))); err != nil {
		panic("imaptest: append: " + err.Error())
	}
	return mbox.Messages[len(mbox.Messages)-1].Uid
}

// SetFlags changes flags on messages by UID, as another mail client would.
func (s *Server) SetFlags(mbox *memory.Mailbox, uids []uint32, op v1imap.FlagsOp, flags ...string) {
	set := new(v1imap.SeqSet)
	for _, u := range uids {
		set.AddNum(u)
	}
	if err := mbox.UpdateMessagesFlags(true, set, op, flags); err != nil {
		panic("imaptest: store flags: " + err.Error())
	}
}

// Expunge removes every \Deleted message, as a client's EXPUNGE would.
func (s *Server) Expunge(mbox *memory.Mailbox) {
	if err := mbox.Expunge(); err != nil {
		panic("imaptest: expunge: " + err.Error())
	}
}

// Copy duplicates messages by UID into another mailbox (the first half of
// a server-side move).
func (s *Server) Copy(src *memory.Mailbox, uids []uint32, dest string) {
	set := new(v1imap.SeqSet)
	for _, u := range uids {
		set.AddNum(u)
	}
	if err := src.CopyMessages(true, set, dest); err != nil {
		panic("imaptest: copy: " + err.Error())
	}
}

// FlagsOf returns a message's current flags on the server.
func (s *Server) FlagsOf(mbox *memory.Mailbox, uid uint32) []string {
	for _, m := range mbox.Messages {
		if m.Uid == uid {
			return m.Flags
		}
	}
	return nil
}

// HasFlag reports whether a message carries a flag on the server.
func (s *Server) HasFlag(mbox *memory.Mailbox, uid uint32, flag string) bool {
	for _, f := range s.FlagsOf(mbox, uid) {
		if f == flag {
			return true
		}
	}
	return false
}

// SetValidity changes the UIDVALIDITY the server reports for every mailbox,
// as happens when a mailbox is recreated.
func (s *Server) SetValidity(v uint32) { *s.be.validity = v }

// EnableXOAUTH2 arms SASL XOAUTH2: AUTHENTICATE XOAUTH2 exchanges whose
// initial response names username and carries token are accepted. An
// exchange that does not match gets Google's refusal challenge (a base64
// JSON status), then NO. Without arming, every exchange is refused the
// same way.
func (s *Server) EnableXOAUTH2(username, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.xoUser, s.xoToken = username, token
}

// XOAUTH2Attempts returns the XOAUTH2 exchanges the server has seen, in
// order.
func (s *Server) XOAUTH2Attempts() []XOAuth2Attempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]XOAuth2Attempt, len(s.xoAttempts))
	copy(out, s.xoAttempts)
	return out
}

// Logins counts the accepted password logins (LOGIN commands and SASL
// PLAIN). XOAUTH2 never counts: a Google account must never send a
// password.
func (s *Server) Logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins
}

func (s *Server) recordLogin() {
	s.mu.Lock()
	s.logins++
	s.mu.Unlock()
}

// --- SASL XOAUTH2 server mechanism ---

// xoauth2Server is the server side of SASL XOAUTH2: one initial response,
// either accepted at once or answered with Google's refusal challenge
// ({"status":"401",...}, base64-encoded by the IMAP layer), which the
// client answers with "=" (an empty response) to finish the exchange.
type xoauth2Server struct {
	srv      *Server
	conn     server.Conn
	resp     string // the client's initial response, once received
	resolved bool   // the exchange has been decided (and recorded)
}

func (m *xoauth2Server) Next(response []byte) ([]byte, bool, error) {
	if response == nil {
		// No initial response: ask for it (the engine's client always
		// has one, this only keeps the mechanism usable by hand).
		return []byte{}, false, nil
	}
	if !m.resolved {
		m.resolved = true
		m.resp = string(response)
		user, token, err := parseXOAuth2(m.resp)
		if err == nil && m.srv.acceptsXOAUTH2(user, token) {
			m.srv.recordXOAUTH2(m.resp, true)
			// Like the built-in PLAIN mechanism, the mechanism puts the
			// connection in the authenticated state on success.
			ctx := m.conn.Context()
			ctx.State = v1imap.AuthenticatedState
			ctx.User = m.srv.xoauth2User()
			return nil, true, nil
		}
		// Refused: Google's challenge goes out; whatever the client
		// answers (the empty "=" response, or nothing), the exchange is
		// over and cannot succeed. The attempt was already recorded.
		m.srv.recordXOAUTH2(m.resp, false)
		return []byte(`{"status":"401","schemes":"Bearer","scope":"https://mail.google.com/"}`), false, nil
	}
	return nil, false, errors.New("authentication failed")
}

func (s *Server) acceptsXOAUTH2(user, token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.xoUser != "" && user == s.xoUser && token == s.xoToken
}

// xoauth2User hands out the authenticated user for a token login: the same
// single-user mailbox set the password login serves, without counting as a
// password login.
func (s *Server) xoauth2User() backend.User {
	return &validityUser{User: s.user, validity: s.be.validity}
}

func (s *Server) recordXOAUTH2(response string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.xoAttempts = append(s.xoAttempts, XOAuth2Attempt{OK: ok, Response: response})
}

// parseXOAuth2 splits the initial response "user=<u>\x01auth=Bearer <t>\x01\x01".
func parseXOAuth2(resp string) (user, token string, err error) {
	const soh = "\x01"
	bad := errors.New("malformed XOAUTH2 response")
	if !strings.HasPrefix(resp, "user=") {
		return "", "", bad
	}
	rest := strings.TrimPrefix(resp, "user=")
	end := strings.Index(rest, soh)
	if end < 0 {
		return "", "", bad
	}
	user, rest = rest[:end], rest[end+len(soh):]
	if !strings.HasPrefix(rest, "auth=Bearer ") || !strings.HasSuffix(rest, soh+soh) {
		return "", "", bad
	}
	token = strings.TrimSuffix(strings.TrimPrefix(rest, "auth=Bearer "), soh+soh)
	return user, token, nil
}

type discardLogger struct{}

func (discardLogger) Printf(format string, v ...any) {}
func (discardLogger) Println(v ...any)               {}

// --- backend wrapper with a mutable UIDVALIDITY ---
//
// go-imap's memory backend always reports UIDVALIDITY 1.

type validityBackend struct {
	backend.Backend
	validity *uint32
	// onLogin runs when a password login was accepted (LOGIN, AUTH=PLAIN).
	onLogin func()
}

func (b *validityBackend) Login(conn *v1imap.ConnInfo, username, password string) (backend.User, error) {
	u, err := b.Backend.Login(conn, username, password)
	if err != nil {
		return nil, err
	}
	if b.onLogin != nil {
		b.onLogin()
	}
	return &validityUser{User: u, validity: b.validity}, nil
}

type validityUser struct {
	backend.User
	validity *uint32
}

func (u *validityUser) GetMailbox(name string) (backend.Mailbox, error) {
	mb, err := u.User.GetMailbox(name)
	if err != nil {
		return nil, err
	}
	return &validityMailbox{Mailbox: mb, validity: u.validity}, nil
}

type validityMailbox struct {
	backend.Mailbox
	validity *uint32
}

func (m *validityMailbox) Status(items []v1imap.StatusItem) (*v1imap.MailboxStatus, error) {
	st, err := m.Mailbox.Status(items)
	if err != nil {
		return nil, err
	}
	st.UidValidity = *m.validity
	return st, nil
}
