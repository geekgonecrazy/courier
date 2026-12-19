// Package imaptest provides an in-memory IMAP server for tests: go-imap v1's
// server over its memory backend, with a mutable UIDVALIDITY. The sync
// engine's client is go-imap v2, so tests using this server also prove the
// two libraries speak the same protocol.
package imaptest

import (
	"bytes"
	"net"
	"strconv"
	"testing"
	"time"

	v1imap "github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/server"
)

// Credentials of the single user the server knows.
const (
	Username = "username"
	Password = "password"
)

type Server struct {
	mem  *memory.Backend
	be   *validityBackend
	srv  *server.Server
	user backend.User
	addr string
}

// Start boots a server on a loopback port with an empty INBOX plus "Sent"
// and "Archive" mailboxes. It accepts plaintext logins (tests only ever run
// it on loopback) and stops at the end of the test.
func Start(t testing.TB) *Server {
	t.Helper()
	mem := memory.New()
	validity := uint32(1)
	be := &validityBackend{Backend: mem, validity: &validity}
	srv := server.New(be)
	srv.AllowInsecureAuth = true
	srv.ErrorLog = discardLogger{}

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
	s := &Server{mem: mem, be: be, srv: srv, user: user, addr: l.Addr().String()}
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

type discardLogger struct{}

func (discardLogger) Printf(format string, v ...any) {}
func (discardLogger) Println(v ...any)               {}

// --- backend wrapper with a mutable UIDVALIDITY ---
//
// go-imap's memory backend always reports UIDVALIDITY 1.

type validityBackend struct {
	backend.Backend
	validity *uint32
}

func (b *validityBackend) Login(conn *v1imap.ConnInfo, username, password string) (backend.User, error) {
	u, err := b.Backend.Login(conn, username, password)
	if err != nil {
		return nil, err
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
