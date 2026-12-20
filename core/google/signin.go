package google

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/store"
)

// Errors a sign-in can end with. They carry no detail from Google; the HTTP
// handlers turn them into the fixed set of reasons the web UI can show.
var (
	// ErrNotConfigured: no OAuth client is configured.
	ErrNotConfigured = errors.New("Google sign-in is not configured on this server")
	// ErrStateInvalid: the state is unknown, expired or was already used.
	ErrStateInvalid = errors.New("this sign-in has expired or was already used")
	// ErrWrongUser: the browser is signed in to Courier as a different user
	// than the one who started the sign-in.
	ErrWrongUser = errors.New("a different Courier user started this sign-in")
	// ErrExchangeFailed: Google did not exchange the authorization code.
	ErrExchangeFailed = errors.New("Google could not complete the sign-in")
	// ErrNoRefreshToken: Google granted access but no offline access, so
	// Courier could not keep syncing.
	ErrNoRefreshToken = errors.New("Google did not allow continued access to this account")
	// ErrNoEmail: the account's email address could not be determined.
	ErrNoEmail = errors.New("Google did not say which account signed in")
)

// SignIn runs the browser sign-in (authorization code with PKCE). Start
// sends the browser to Google; Complete receives it back and stores the
// account pair. Pending sign-ins (state, verifier, user, expiry) live in the
// store, so a restart between the two does not lose them.
type SignIn struct {
	Store       store.Store
	Secrets     *secret.Box
	Tokens      *Tokens
	Credentials Credentials
	Endpoints   Endpoints
	// StateTTL is how long a started sign-in stays valid.
	StateTTL time.Duration
	// Client talks to the token and userinfo endpoints. Nil: 30-second timeout.
	Client *http.Client
	// OnConnect runs after the two accounts were stored, with their ids
	// (the scheduler uses it to start syncing right away).
	OnConnect func(mailID, calID int64)
	Logger    *slog.Logger
	Now       func() time.Time
}

// A SignIn is shared by concurrent requests, so missing settings are filled
// in by accessors; the struct itself is never written to after wiring.

func (s *SignIn) stateTTL() time.Duration {
	if s.StateTTL > 0 {
		return s.StateTTL
	}
	return StateTTL
}

func (s *SignIn) httpClient() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return defaultHTTPClient
}

func (s *SignIn) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func (s *SignIn) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// defaultHTTPClient talks to Google's endpoints with a timeout.
var defaultHTTPClient = &http.Client{Timeout: 30 * time.Second}

func (s *SignIn) oauthConfig() oauth2.Config {
	return oauth2.Config{
		ClientID:     s.Credentials.ClientID,
		ClientSecret: s.Credentials.ClientSecret,
		RedirectURL:  s.Credentials.RedirectURI,
		Scopes:       Scopes,
		Endpoint:     oauth2.Endpoint{AuthURL: s.Endpoints.AuthURL, TokenURL: s.Endpoints.TokenURL},
	}
}

// Enabled reports whether an OAuth client is configured, without which no
// sign-in can start.
func (s *SignIn) Enabled() bool { return s.Credentials.Enabled() }

// LoopbackURL is the base URL of the redirect URI: the address a browser on
// the machine running Courier must open to start a sign-in.
func (s *SignIn) LoopbackURL() (string, error) { return s.Credentials.LoopbackURL() }

// Start begins a sign-in for a Courier user and returns the Google
// authorization URL to send the browser to. The state is single-use and
// bound to that user; the PKCE verifier that finishes the sign-in is stored
// with it.
func (s *SignIn) Start(ctx context.Context, userID int64) (string, error) {
	if !s.Credentials.Enabled() {
		return "", ErrNotConfigured
	}
	state, err := randomToken()
	if err != nil {
		return "", err
	}
	verifier, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	err = s.Store.Google().CreateSignIn(ctx, &store.GoogleSignIn{
		StateHash:   HashState(state),
		UserID:      userID,
		Verifier:    verifier,
		RedirectURI: s.Credentials.RedirectURI,
		CreatedAt:   now,
		ExpiresAt:   now.Add(s.stateTTL()),
	})
	if err != nil {
		return "", fmt.Errorf("store pending Google sign-in: %w", err)
	}
	// access_type=offline asks for a refresh token; prompt=consent makes
	// Google issue one even if this account approved Courier before.
	cfg := s.oauthConfig()
	return cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce,
		oauth2.S256ChallengeOption(verifier)), nil
}

// Complete finishes a sign-in that Google sent back with state and code. The
// state is consumed on sight, so a sign-in can complete only once.
// signedInUserID is the Courier user the browser is signed in as, or 0 when
// it has no Courier session (the callback does not need one): when there is
// one it must be the user who started the sign-in. On success the mail and
// calendar account rows exist and the first syncs are started.
func (s *SignIn) Complete(ctx context.Context, state, code string, signedInUserID int64) error {
	if !s.Credentials.Enabled() {
		return ErrNotConfigured
	}
	if state == "" || code == "" {
		return ErrStateInvalid
	}
	pending, err := s.Store.Google().ConsumeSignIn(ctx, HashState(state), s.now())
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.logger().Warn("google sign-in: could not look up the pending sign-in", "err", err)
		}
		return ErrStateInvalid
	}
	if signedInUserID != 0 && signedInUserID != pending.UserID {
		return ErrWrongUser
	}

	tok, err := s.exchange(ctx, code, pending)
	if err != nil {
		return err
	}
	if tok.RefreshToken == "" {
		return ErrNoRefreshToken
	}
	email, err := s.accountEmail(ctx, tok)
	if err != nil {
		return err
	}
	mailID, calID, err := s.connect(ctx, pending.UserID, email, tok.RefreshToken)
	if err != nil {
		return fmt.Errorf("store Google account: %w", err)
	}
	s.logger().Info("google account connected", "user_id", pending.UserID, "mail_account_id", mailID, "calendar_account_id", calID)
	if s.OnConnect != nil {
		s.OnConnect(mailID, calID)
	}
	return nil
}

// Discard drops a pending sign-in without completing it: the person declined
// at Google, so the callback carries an error instead of a code. Afterwards
// the state cannot be used.
func (s *SignIn) Discard(ctx context.Context, state string) {
	if state == "" {
		return
	}
	if _, err := s.Store.Google().ConsumeSignIn(ctx, HashState(state), s.now()); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.logger().Warn("google sign-in: could not discard a declined sign-in", "err", err)
	}
}

// exchange trades the authorization code for tokens with the PKCE verifier
// and the redirect URI of the authorization request. The refresh token only
// exists in memory until connect encrypts it.
func (s *SignIn) exchange(ctx context.Context, code string, pending *store.GoogleSignIn) (*oauth2.Token, error) {
	cfg := s.oauthConfig()
	cfg.RedirectURL = pending.RedirectURI
	tok, err := cfg.Exchange(s.withClient(ctx), code, oauth2.VerifierOption(pending.Verifier))
	if err != nil {
		s.logger().Warn("google sign-in: code exchange failed", "err", safeTokenError(err))
		return nil, ErrExchangeFailed
	}
	return tok, nil
}

// connect stores the two accounts of the sign-in, creating them or updating
// the ones this user already has for this Google account.
func (s *SignIn) connect(ctx context.Context, userID int64, email, refreshToken string) (int64, int64, error) {
	tokenEnc, err := s.Secrets.Encrypt([]byte(refreshToken))
	if err != nil {
		return 0, 0, fmt.Errorf("encrypt refresh token: %w", err)
	}
	link := store.GoogleLink(userID, email)
	if s.Tokens != nil {
		// A token cached for the previous sign-in of this pair is obsolete.
		if mail, cal, err := s.Store.Google().Pair(ctx, userID, link); err == nil {
			if mail != nil {
				s.Tokens.Forget(mail.PasswordEnc)
			} else if cal != nil {
				s.Tokens.Forget(cal.PasswordEnc)
			}
		}
	}
	return s.Store.Google().ConnectAccount(ctx, &store.GoogleAccount{
		UserID: userID, Email: email, TokenEnc: tokenEnc,
		MailHost: GmailIMAPHost, MailPort: GmailIMAPPort, MailTLSMode: implicitTLS,
		CalURL: CalDAVURL, Enabled: true, CreatedAt: s.now(),
	})
}

// implicitTLS is how the Gmail account connects to IMAP (the value of
// courierv1.TlsMode_TLS_MODE_TLS, mirrored in the store).
const implicitTLS = 1

func (s *SignIn) withClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, s.httpClient())
}

// accountEmail returns the address of the Google account that signed in:
// from the ID token that came with the tokens, or else by asking the
// userinfo endpoint.
func (s *SignIn) accountEmail(ctx context.Context, tok *oauth2.Token) (string, error) {
	now := s.now()
	email := ""
	if raw, _ := tok.Extra("id_token").(string); raw != "" {
		var err error
		if email, err = emailFromIDToken(raw, s.Credentials.ClientID, now); err != nil {
			s.logger().Warn("google sign-in: unusable ID token", "err", err)
		}
	}
	if email == "" && s.Endpoints.UserInfoURL != "" {
		var err error
		if email, err = s.emailFromUserInfo(ctx, tok.AccessToken, now); err != nil {
			s.logger().Warn("google sign-in: userinfo request failed", "err", err)
		}
	}
	if email == "" {
		return "", ErrNoEmail
	}
	return email, nil
}

func (s *SignIn) emailFromUserInfo(ctx context.Context, accessToken string, now time.Time) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Endpoints.UserInfoURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	res, err := s.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userinfo endpoint answered with %s", res.Status)
	}
	var info struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info); err != nil {
		return "", err
	}
	if info.EmailVerified == nil || !*info.EmailVerified {
		return "", errors.New("userinfo has no verified email address")
	}
	return strings.ToLower(strings.TrimSpace(info.Email)), nil
}

// idTokenClaims are the claims of a Google ID token that matter here.
type idTokenClaims struct {
	Issuer        string          `json:"iss"`
	Audience      json.RawMessage `json:"aud"`
	Expires       int64           `json:"exp"`
	Email         string          `json:"email"`
	EmailVerified *bool           `json:"email_verified"`
}

// emailFromIDToken reads the email address out of an ID token. The token came
// straight from Google's token endpoint over TLS, in the same response as
// the access token, so its signature is not verified here; what is checked
// is that it was issued to this client, is still valid, and names a
// verified address.
func emailFromIDToken(idToken, clientID string, now time.Time) (string, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return "", errors.New("ID token is malformed")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", errors.New("ID token payload is malformed")
	}
	var claims idTokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errors.New("ID token payload is not JSON")
	}
	if claims.Issuer != "accounts.google.com" && claims.Issuer != "https://accounts.google.com" {
		return "", errors.New("ID token was issued by someone else")
	}
	if !audienceIncludes(claims.Audience, clientID) {
		return "", errors.New("ID token was issued to another OAuth client")
	}
	if now.After(time.Unix(claims.Expires, 0)) {
		return "", errors.New("ID token has expired")
	}
	if claims.EmailVerified == nil || !*claims.EmailVerified {
		return "", errors.New("ID token has no verified email address")
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if email == "" {
		return "", errors.New("ID token has no email address")
	}
	return email, nil
}

// audienceIncludes matches the aud claim, which is one client id or a list.
func audienceIncludes(raw json.RawMessage, clientID string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == clientID
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return false
	}
	for _, a := range many {
		if a == clientID {
			return true
		}
	}
	return false
}

// HashState is how the state of a pending sign-in is stored: only its hash,
// so a copy of the database does not let anyone finish a sign-in.
func HashState(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

// randomToken returns n secret bytes as an unpadded base64url string; it
// serves as the OAuth state and as the PKCE code verifier (RFC 7636 asks
// for 32 octets).
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
