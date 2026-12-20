// Package smtptest provides a small in-memory SMTP server for tests. It
// speaks just enough of RFC 5321 to receive mail from Courier's sender
// (core/mailsend): EHLO, AUTH PLAIN and XOAUTH2, STARTTLS (with a
// self-signed certificate), MAIL FROM, RCPT TO, DATA and QUIT.
//
// The server accepts plaintext connections from localhost only (it is a
// test server), or TLS when StartTLS or StartTLSListener style
// constructors are used.
package smtptest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Message is one email the server accepted.
type Message struct {
	From string
	// To is the envelope recipient list: every RCPT TO the client gave,
	// including Bcc recipients.
	To   []string
	Data []byte
}

// Server is an in-memory SMTP server. Start it with Start, StartImplicitTLS
// or StartStartTLS; register credentials with EnablePlain / EnableXOAuth2.
type Server struct {
	ln          net.Listener
	host        string
	port        int32
	tlsConfig   *tls.Config // non-nil: STARTTLS is offered
	implicitTLS bool

	mu           sync.Mutex
	messages     []Message
	plainUser    string
	plainPass    string
	oauthUser    string
	oauthToken   string
	rejectRcpt   map[string]bool
	connections  int
	authAttempts []string
}

// Start boots a plaintext SMTP server on a loopback port.
func Start(t testing.TB) *Server {
	t.Helper()
	return start(t, nil, false)
}

// StartStartTLS boots a plaintext SMTP server that offers STARTTLS with a
// self-signed certificate.
func StartStartTLS(t testing.TB) *Server {
	t.Helper()
	cert := selfSignedCert(t)
	return start(t, &tls.Config{Certificates: []tls.Certificate{cert}}, false)
}

// StartImplicitTLS boots an SMTP server that speaks TLS from the first byte,
// with a self-signed certificate.
func StartImplicitTLS(t testing.TB) *Server {
	t.Helper()
	cert := selfSignedCert(t)
	return start(t, &tls.Config{Certificates: []tls.Certificate{cert}}, true)
}

func start(t testing.TB, tlsConfig *tls.Config, implicit bool) *Server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(portStr)
	s := &Server{
		ln: l, host: host, port: int32(port), tlsConfig: tlsConfig, implicitTLS: implicit,
		rejectRcpt: map[string]bool{},
	}
	t.Cleanup(func() { _ = l.Close() })
	go s.acceptLoop()
	return s
}

func selfSignedCert(t testing.TB) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// Host and Port are where the server listens.
func (s *Server) Host() string { return s.host }
func (s *Server) Port() int32  { return s.port }

// EnablePlain arms SASL PLAIN for user/password.
func (s *Server) EnablePlain(user, password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plainUser, s.plainPass = user, password
}

// EnableXOAuth2 arms SASL XOAUTH2 for username/token.
func (s *Server) EnableXOAuth2(username, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauthUser, s.oauthToken = username, token
}

// RejectRecipient makes RCPT TO for addr fail with 550.
func (s *Server) RejectRecipient(addr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectRcpt[strings.ToLower(addr)] = true
}

// Messages returns the messages accepted so far, in order.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, len(s.messages))
	copy(out, s.messages)
	return out
}

// AuthAttempts returns the mechanism names of authentication attempts.
func (s *Server) AuthAttempts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.authAttempts))
	copy(out, s.authAttempts)
	return out
}

func (s *Server) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.serve(conn)
	}
}

func (s *Server) serve(conn net.Conn) {
	defer conn.Close()
	usingTLS := false
	if s.implicitTLS {
		tc := tls.Server(conn, s.tlsConfig)
		if err := tc.Handshake(); err != nil {
			return
		}
		conn = tc
		usingTLS = true
	}
	br := bufio.NewReader(conn)
	write := func(line string) bool {
		if _, err := conn.Write([]byte(line + "\r\n")); err != nil {
			return false
		}
		return true
	}
	// Byte-at-a-time writes so replies never get pipelined with a TLS
	// handshake or confuse a client reading the next response.
	writeLine := func(line string) bool { return write(line) }

	if !writeLine("220 localhost smtptest ESMTP") {
		return
	}

	var (
		from   string
		rcpts  []string
		authed bool
	)
	reset := func() {
		from, rcpts, authed = "", nil, false
	}

	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			caps := []string{"localhost"}
			if s.tlsConfig != nil && !usingTLS {
				caps = append(caps, "STARTTLS")
			}
			s.mu.Lock()
			mechs := make([]string, 0, 2)
			if s.plainUser != "" {
				mechs = append(mechs, "PLAIN")
			}
			if s.oauthUser != "" {
				mechs = append(mechs, "XOAUTH2")
			}
			s.mu.Unlock()
			if len(mechs) > 0 {
				caps = append(caps, "AUTH "+strings.Join(mechs, " "))
			}
			caps = append(caps, "8BITMIME", "SMTPUTF8")
			for i, c := range caps {
				sep := "-"
				if i == len(caps)-1 {
					sep = " "
				}
				if !writeLine("250" + sep + c) {
					return
				}
			}
		case strings.HasPrefix(upper, "HELO"):
			writeLine("250 localhost")
		case upper == "NOOP":
			writeLine("250 OK")
		case upper == "RSET":
			reset()
			writeLine("250 OK")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		case upper == "STARTTLS":
			if s.tlsConfig == nil || usingTLS {
				writeLine("502 5.5.1 STARTTLS not available")
				continue
			}
			writeLine("220 2.0.0 Ready to start TLS")
			tc := tls.Server(conn, s.tlsConfig)
			if err := tc.Handshake(); err != nil {
				return
			}
			conn = tc
			br = bufio.NewReader(conn)
			usingTLS = true
			reset()
		case strings.HasPrefix(upper, "AUTH "):
			authed = s.handleAuth(br, writeLine, line)
		case strings.HasPrefix(upper, "MAIL FROM:"):
			if !authed {
				// Authentication is required whenever credentials are
				// configured; tests always configure some.
				s.mu.Lock()
				need := s.plainUser != "" || s.oauthUser != ""
				s.mu.Unlock()
				if need {
					writeLine("530 5.7.0 Authentication required")
					continue
				}
			}
			from = extractAddress(line[len("MAIL FROM:"):])
			rcpts = nil
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			addr := extractAddress(line[len("RCPT TO:"):])
			s.mu.Lock()
			rejected := s.rejectRcpt[strings.ToLower(addr)]
			s.mu.Unlock()
			if rejected {
				writeLine("550 5.1.1 mailbox unavailable")
				continue
			}
			rcpts = append(rcpts, addr)
			writeLine("250 OK")
		case upper == "DATA":
			if from == "" || len(rcpts) == 0 {
				writeLine("503 5.5.1 need MAIL and RCPT first")
				continue
			}
			if !writeLine("354 End data with <CR><LF>.<CR><LF>") {
				return
			}
			var data []byte
			for {
				dl, err := br.ReadString('\n')
				if err != nil {
					return
				}
				trimmed := strings.TrimRight(dl, "\r\n")
				if trimmed == "." {
					break
				}
				if strings.HasPrefix(trimmed, "..") {
					trimmed = trimmed[1:]
				}
				data = append(data, trimmed...)
				data = append(data, '\r', '\n')
			}
			s.mu.Lock()
			s.messages = append(s.messages, Message{From: from, To: append([]string(nil), rcpts...), Data: data})
			s.mu.Unlock()
			reset()
			writeLine("250 2.0.0 OK queued")
		default:
			writeLine("502 5.5.1 command not implemented")
		}
	}
}

// handleAuth processes one AUTH command. It reports whether the client
// authenticated successfully.
func (s *Server) handleAuth(br *bufio.Reader, writeLine func(string) bool, line string) bool {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		writeLine("501 5.5.4 malformed AUTH")
		return false
	}
	mech := strings.ToUpper(fields[1])
	s.mu.Lock()
	s.authAttempts = append(s.authAttempts, mech)
	s.mu.Unlock()
	initial := ""
	if len(fields) > 2 {
		initial = fields[2]
	}
	switch mech {
	case "PLAIN":
		if initial == "" {
			if !writeLine("334 ") {
				return false
			}
			l, err := br.ReadString('\n')
			if err != nil {
				return false
			}
			initial = strings.TrimSpace(l)
		}
		raw, err := base64.StdEncoding.DecodeString(initial)
		if err != nil {
			writeLine("501 5.5.2 cannot decode response")
			return false
		}
		parts := strings.Split(string(raw), "\x00")
		if len(parts) < 3 {
			writeLine("501 5.5.2 malformed PLAIN response")
			return false
		}
		s.mu.Lock()
		ok := s.plainUser != "" && parts[len(parts)-2] == s.plainUser && parts[len(parts)-1] == s.plainPass
		s.mu.Unlock()
		if ok {
			writeLine("235 2.7.0 Authentication successful")
		} else {
			writeLine("535 5.7.8 Authentication credentials invalid")
		}
		return ok
	case "XOAUTH2":
		if initial == "" {
			if !writeLine("334 ") {
				return false
			}
			l, err := br.ReadString('\n')
			if err != nil {
				return false
			}
			initial = strings.TrimSpace(l)
		}
		raw, err := base64.StdEncoding.DecodeString(initial)
		if err != nil {
			writeLine("501 5.5.2 cannot decode response")
			return false
		}
		user, token, ok := parseXOAuth2(string(raw))
		s.mu.Lock()
		good := ok && s.oauthUser != "" && user == s.oauthUser && token == s.oauthToken
		s.mu.Unlock()
		if good {
			writeLine("235 2.7.0 Accepted")
			return true
		}
		// Refusal: Google's base64 JSON status challenge, then NO after
		// the client's empty response.
		challenge := base64.StdEncoding.EncodeToString([]byte(`{"status":"401","schemes":"Bearer"}`))
		writeLine("334 " + challenge)
		_, _ = br.ReadString('\n')
		writeLine("535 5.7.8 Username and Password not accepted")
		return false
	default:
		writeLine("504 5.5.4 unrecognized authentication mechanism")
		return false
	}
}

func parseXOAuth2(resp string) (user, token string, ok bool) {
	const soh = "\x01"
	if !strings.HasPrefix(resp, "user=") {
		return "", "", false
	}
	rest := strings.TrimPrefix(resp, "user=")
	end := strings.Index(rest, soh)
	if end < 0 {
		return "", "", false
	}
	user, rest = rest[:end], rest[end+len(soh):]
	if !strings.HasPrefix(rest, "auth=Bearer ") || !strings.HasSuffix(rest, soh+soh) {
		return "", "", false
	}
	token = strings.TrimSuffix(strings.TrimPrefix(rest, "auth=Bearer "), soh+soh)
	return user, token, true
}

func extractAddress(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j > 0 {
			return strings.TrimSpace(s[i+1 : i+j])
		}
	}
	// No angle brackets: the address is the first token.
	if f := strings.Fields(s); len(f) > 0 {
		return strings.Trim(f[0], "<>,")
	}
	return s
}
