package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/geekgonecrazy/courier/core/secret"
)

// Tokens is the TokenSource of the Google accounts: given an encrypted
// refresh token it returns a valid access token, refreshing it with
// golang.org/x/oauth2 when the cached one has expired.
//
// Access tokens are cached in memory only, one entry per encrypted refresh
// token, so the mail and the calendar account of one sign-in (which share
// that ciphertext) share one entry and one refresh. Nothing is written to
// the database. An entry that met invalid_grant keeps failing with ErrRevoked
// without asking Google again, until the account is signed in again (a new
// refresh token has a new ciphertext, hence a new entry).
type Tokens struct {
	conf    oauth2.Config
	secrets *secret.Box
	client  *http.Client

	mu    sync.Mutex
	cache map[string]*tokenEntry
}

type tokenEntry struct {
	mu      sync.Mutex
	token   *oauth2.Token // the cached access token, if any
	revoked bool
}

// NewTokens builds the token source. client is used for calls to the token
// endpoint; nil means a client with a 30-second timeout.
func NewTokens(cred Credentials, ep Endpoints, secrets *secret.Box, client *http.Client) *Tokens {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &Tokens{
		conf: oauth2.Config{
			ClientID:     cred.ClientID,
			ClientSecret: cred.ClientSecret,
			Endpoint:     oauth2.Endpoint{AuthURL: ep.AuthURL, TokenURL: ep.TokenURL},
		},
		secrets: secrets,
		client:  client,
		cache:   map[string]*tokenEntry{},
	}
}

// AccessToken returns a valid access token for the account's encrypted
// refresh token.
func (t *Tokens) AccessToken(ctx context.Context, tokenEnc string) (string, error) {
	refresh, err := t.secrets.Decrypt(tokenEnc)
	if err != nil {
		return "", fmt.Errorf("decrypt Google refresh token: %w", err)
	}
	t.mu.Lock()
	e := t.cache[tokenEnc]
	if e == nil {
		e = &tokenEntry{}
		t.cache[tokenEnc] = e
	}
	t.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.revoked {
		return "", ErrRevoked
	}
	if e.token.Valid() {
		return e.token.AccessToken, nil
	}
	// The source starts out without an access token, so its first Token()
	// is a refresh with the refresh token.
	tok, err := t.conf.TokenSource(t.clientContext(ctx), &oauth2.Token{RefreshToken: string(refresh)}).Token()
	if err != nil {
		if IsRevoked(err) {
			e.revoked = true
			return "", ErrRevoked
		}
		return "", fmt.Errorf("refresh Google access token: %w", safeTokenError(err))
	}
	e.token = tok
	return tok.AccessToken, nil
}

// clientContext makes the token request use the configured HTTP client.
func (t *Tokens) clientContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, t.client)
}

// Forget drops what is cached for an encrypted refresh token: the account
// was signed in again (new token) or removed.
func (t *Tokens) Forget(tokenEnc string) {
	t.mu.Lock()
	delete(t.cache, tokenEnc)
	t.mu.Unlock()
}

// IsRevoked reports whether a token endpoint error means the refresh token is
// no longer valid (Google answers invalid_grant for a revoked or deleted
// refresh token).
func IsRevoked(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_grant"
}

// safeTokenError keeps an error from the token endpoint from repeating its
// response body, which is Google's to see and might hold more than an error
// code. What remains is the OAuth error code, or the HTTP status.
func safeTokenError(err error) error {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		return err // a transport error: it names the endpoint, nothing secret
	}
	if re.ErrorCode != "" {
		return fmt.Errorf("token endpoint answered %q", re.ErrorCode)
	}
	status := "an error"
	if re.Response != nil {
		status = re.Response.Status
	}
	return fmt.Errorf("token endpoint answered with %s", status)
}
