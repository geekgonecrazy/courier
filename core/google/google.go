// Package google implements "Sign in with Google" for Courier.
//
// One Google sign-in connects one Google account as two accounts that
// everything else keeps working with: a Gmail mail account (IMAP at
// imap.gmail.com, logged in with SASL XOAUTH2) and a Google Calendar
// calendar account (Google's CalDAV endpoint, called with a bearer token).
// Both rows share an encrypted refresh token; Tokens turns that into the
// access tokens the sync engines use, and SignIn runs the browser flow that
// obtains it (authorization code with PKCE, RFC 6749 and RFC 7636).
//
// Google's endpoints live here (Endpoints, Google) so tests can replace
// them with an httptest server.
package google

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// Scopes are requested by every sign-in, exactly these:
//
//	openid, email         which Google account signed in (the ID token)
//	https://mail.google.com/
//	                       full access over IMAP: Courier marks messages
//	                       read and moves them, which needs more than readonly
//	https://www.googleapis.com/auth/calendar
//	                       Google's CalDAV endpoint accepts only the full
//	                       calendar scope: tokens carrying the readonly
//	                       scope answer every REPORT with 403
var Scopes = []string{
	"openid",
	"email",
	"https://mail.google.com/",
	"https://www.googleapis.com/auth/calendar",
}

const (
	// GmailIMAPHost and GmailIMAPPort are Gmail's IMAP settings (implicit TLS).
	GmailIMAPHost = "imap.gmail.com"
	GmailIMAPPort = 993
	// CalDAVURL is Google's CalDAV endpoint. It accepts OAuth 2.0 bearer
	// tokens only, never basic auth.
	CalDAVURL = "https://apidata.googleusercontent.com/caldav/v2/" // DefaultRedirectURI is where Google sends the browser back when the
	// config names none.
	DefaultRedirectURI = "http://127.0.0.1:8080/v1/google/callback"
)

// Endpoints are Google's OAuth 2.0 endpoints. Google is the production set;
// tests substitute an httptest server.
type Endpoints struct {
	// AuthURL is where the browser is sent to approve the sign-in.
	AuthURL string
	// TokenURL exchanges an authorization code or a refresh token for
	// access tokens.
	TokenURL string
	// UserInfoURL reports the signed-in account when the ID token has no
	// email address.
	UserInfoURL string
}

// GoogleEndpoints returns Google's production endpoints.
func GoogleEndpoints() Endpoints {
	return Endpoints{
		AuthURL:     "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:    "https://oauth2.googleapis.com/token",
		UserInfoURL: "https://openidconnect.googleapis.com/v1/userinfo",
	}
}

// Credentials is the OAuth client Courier signs in with (an OAuth client of
// type "Desktop app" in the Google Cloud console) and where Google sends the
// browser afterwards.
type Credentials struct {
	ClientID     string
	ClientSecret string
	// RedirectURI must be a loopback address of the machine running Courier:
	// Google only allows a "Desktop app" client to redirect there.
	RedirectURI string
}

// Enabled reports whether a client is configured.
func (c Credentials) Enabled() bool { return c.ClientID != "" }

// LoopbackURL is the base URL (scheme, host and port) of the redirect URI:
// the address a browser on the machine running Courier must open to start a
// sign-in.
func (c Credentials) LoopbackURL() (string, error) {
	u, err := url.Parse(c.RedirectURI)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", errors.New(`must be an http(s) URL without a query or fragment, such as "http://127.0.0.1:8080/v1/google/callback"`)
	}
	return u.Scheme + "://" + u.Host, nil
}

// CalDAVEventsPath is the path, below Google's CalDAV endpoint, of an
// account's calendar collection: the starting point Google documents for
// clients that need a calendar collection rather than a principal. It is
// tried when the endpoint does not answer principal discovery.
func CalDAVEventsPath(email string) string {
	return "/" + strings.ToLower(strings.TrimSpace(email)) + "/events"
}

// StateTTL is how long a sign-in may take from being started to Google
// sending the browser back.
const StateTTL = 10 * time.Minute

// TokenSource supplies access tokens for accounts that sign in with Google.
// tokenEnc is the account's encrypted refresh token (the account's secret
// column). AccessToken fails with ErrRevoked once Google has revoked access.
type TokenSource interface {
	AccessToken(ctx context.Context, tokenEnc string) (string, error)
}

// ErrRevoked is returned instead of an access token once Google answers
// invalid_grant, which means the refresh token is no longer valid: access was
// revoked (by the user, or by a Workspace admin), and only a new sign-in
// restores it. The engines put it on the account as last_error unchanged.
var ErrRevoked = errors.New("Google access was revoked; sign in again")
