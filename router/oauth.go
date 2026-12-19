// OAuth 2.1 authorization server for the MCP surface.
//
// Implements the subset of the MCP authorization spec (modelcontextprotocol
// spec 2025-06-18 §Authorization) needed for a single-user deployment:
//
//   - RFC 9728 Protected Resource Metadata  (/.well-known/oauth-protected-resource)
//   - RFC 8414 Authorization Server Metadata (/.well-known/oauth-authorization-server)
//   - RFC 7517 JWK Set                       (/.well-known/jwks.json)
//   - RFC 7591 Dynamic Client Registration   (POST /oauth/register)
//   - Authorization code + PKCE S256         (GET /oauth/authorize)
//   - Token issuance + refresh rotation      (POST /oauth/token)
//   - RFC 7009 token revocation              (POST /oauth/revoke)
//
// Clients are public (no client secret); PKCE is mandatory. Access tokens are
// short-lived ES256 JWTs (aud-bound to the MCP resource URI); refresh tokens
// reuse the browser session machinery — hashed at rest, rotated per use, with
// family-wide revocation on reuse detection. Nothing is cached in memory.
package router

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/store"
)

const (
	scopeRead  = "read"
	scopeWrite = "write"
)

// OAuthServer holds the authorization server dependencies.
type OAuthServer struct {
	Store  store.Store
	Keys   *auth.KeySet
	Cfg    config.Config
	Logger *slog.Logger
	Now    func() time.Time
}

// Issuer returns the canonical issuer URL (no trailing slash).
func Issuer(publicURL string) string { return strings.TrimRight(publicURL, "/") }

// MCPResourceURI is the RFC 8707 resource indicator for the MCP endpoint.
func MCPResourceURI(publicURL string) string { return Issuer(publicURL) + "/mcp" }

func (o *OAuthServer) issuer() string      { return Issuer(o.Cfg.Server.PublicURL) }
func (o *OAuthServer) resourceURI() string { return MCPResourceURI(o.Cfg.Server.PublicURL) }

// now returns the injectable clock, defaulting to time.Now.
func (o *OAuthServer) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}
func (o *OAuthServer) codeTTL() time.Duration {
	if o.Cfg.MCP.CodeTTL > 0 {
		return o.Cfg.MCP.CodeTTL
	}
	return 60 * time.Second
}
func (o *OAuthServer) accessTTL() time.Duration {
	if o.Cfg.MCP.AccessTokenTTL > 0 {
		return o.Cfg.MCP.AccessTokenTTL
	}
	return 15 * time.Minute
}

// --- discovery documents ---

func (o *OAuthServer) handleProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 o.resourceURI(),
		"authorization_servers":    []string{o.issuer()},
		"scopes_supported":         []string{scopeRead, scopeWrite},
		"bearer_methods_supported": []string{"header"},
	})
}

func (o *OAuthServer) handleAuthorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	base := o.issuer()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                     base,
		"authorization_endpoint":                     base + "/oauth/authorize",
		"token_endpoint":                             base + "/oauth/token",
		"revocation_endpoint":                        base + "/oauth/revoke",
		"registration_endpoint":                      base + "/oauth/register",
		"jwks_uri":                                   base + "/.well-known/jwks.json",
		"response_types_supported":                   []string{"code"},
		"grant_types_supported":                      []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":           []string{"S256"},
		"token_endpoint_auth_methods_supported":      []string{"none"},
		"revocation_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                           []string{scopeRead, scopeWrite},
	})
}

func (o *OAuthServer) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, map[string]any{"keys": []auth.JWK{o.Keys.PublicJWK()}})
}

// --- dynamic client registration (RFC 7591) ---

type dcrRequest struct {
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// validRedirectURI enforces RFC 6819 §5.2.2 / MCP transport security: HTTPS,
// or plain HTTP on a loopback host (native MCP clients redirect there).
func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" {
		return false
	}
	host := strings.Trim(u.Hostname(), "[]")
	switch u.Scheme {
	case "https":
		return host != ""
	case "http":
		return host == "localhost" || host == "127.0.0.1" || host == "::1"
	}
	return false
}

func (o *OAuthServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "POST required")
		return
	}
	var req dcrRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	if len(req.RedirectURIs) == 0 {
		o.oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "at least one redirect_uri is required")
		return
	}
	for _, uri := range req.RedirectURIs {
		if !validRedirectURI(uri) {
			o.oauthError(w, http.StatusBadRequest, "invalid_redirect_uri",
				fmt.Sprintf("redirect_uri %q must be https or http on localhost", uri))
			return
		}
	}

	clientID, err := newClientID()
	if err != nil {
		o.Logger.Error("generate client_id", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "registration failed")
		return
	}
	name := req.ClientName
	if name == "" {
		name = "unnamed MCP client"
	}
	c := &store.OAuthClient{
		ClientID:     clientID,
		Name:         name,
		RedirectURIs: req.RedirectURIs,
		CreatedAt:    o.now(),
	}
	if err := o.Store.OAuthClients().Create(r.Context(), c); err != nil {
		o.Logger.Error("create oauth client", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "registration failed")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  c.ClientID,
		"client_id_issued_at":        c.CreatedAt.Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

func newClientID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "mcp-" + base64.RawURLEncoding.EncodeToString(buf), nil
}

// --- authorization endpoint ---

func (o *OAuthServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "GET required")
		return
	}
	q := r.URL.Query()

	// Validate the request fully before showing consent — the user should
	// never approve anything malformed.
	if _, _, _, _, err := o.validateAuthorize(r.Context(), q); err != nil {
		o.authorizeFailure(w, err)
		return
	}

	// Hand off to the SPA consent screen (part of the main app's UI). It
	// comes back via POST /oauth/consent with the same authorize params.
	// Not logged in? The SPA's auth gate bounces /connect → /login?next=…
	// and returns here after sign-in.
	http.Redirect(w, r, "/connect?next="+url.QueryEscape("/oauth/authorize?"+q.Encode()), http.StatusFound)
}

// authorizeFailure is a validation failure with enough context to know
// whether it's safe to redirect to the client (once client_id + redirect_uri
// are validated) or must be a plain 400 (before that — never bounce
// unvalidated input off the user's browser).
type authorizeFailure struct {
	plain       bool
	code        string
	desc        string
	redirectRaw string
	state       string
}

func (o *OAuthServer) authorizeFailure(w http.ResponseWriter, f *authorizeFailure) {
	if f.plain {
		o.oauthError(w, http.StatusBadRequest, f.code, f.desc)
		return
	}
	redirectURI, err := url.Parse(f.redirectRaw)
	if err != nil {
		o.oauthError(w, http.StatusBadRequest, f.code, f.desc)
		return
	}
	q := redirectURI.Query()
	q.Set("error", f.code)
	if f.desc != "" {
		q.Set("error_description", f.desc)
	}
	if f.state != "" {
		q.Set("state", f.state)
	}
	redirectURI.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", redirectURI.String())
	w.WriteHeader(http.StatusFound)
}

// validateAuthorize checks an authorize request (RFC 6749 §3.1): response
// type, client, exact-match redirect URI, mandatory S256 PKCE, RFC 8707
// resource binding, and scope.
func (o *OAuthServer) validateAuthorize(ctx context.Context, vals url.Values) (client *store.OAuthClient, redirectRaw, scope, state string, failure *authorizeFailure) {
	if vals.Get("response_type") != "code" {
		return nil, "", "", "", &authorizeFailure{plain: true, code: "unsupported_response_type", desc: "response_type must be 'code'"}
	}
	client, err := o.Store.OAuthClients().Get(ctx, vals.Get("client_id"))
	if err != nil {
		return nil, "", "", "", &authorizeFailure{plain: true, code: "invalid_request", desc: "unknown client_id"}
	}
	redirectRaw = vals.Get("redirect_uri")
	registered := false
	for _, uri := range client.RedirectURIs {
		if uri == redirectRaw {
			registered = true
			break
		}
	}
	if !registered {
		// Exact match required (RFC 6749 §3.1.2.3); never redirect on mismatch.
		return nil, "", "", "", &authorizeFailure{plain: true, code: "invalid_request", desc: "redirect_uri not registered for client"}
	}
	state = vals.Get("state")

	// PKCE S256 is mandatory (OAuth 2.1).
	challenge := vals.Get("code_challenge")
	if !auth.ValidCodeVerifier(challenge) || vals.Get("code_challenge_method") != "S256" {
		return nil, "", "", "", &authorizeFailure{code: "invalid_request", desc: "code_challenge (S256) is required", redirectRaw: redirectRaw, state: state}
	}

	// RFC 8707 resource indicator: bind the token to the MCP endpoint.
	// Conformant clients always send it; if absent, assume the MCP resource.
	if res := vals.Get("resource"); res != "" && res != o.resourceURI() {
		return nil, "", "", "", &authorizeFailure{code: "invalid_target", desc: "resource must be " + o.resourceURI(), redirectRaw: redirectRaw, state: state}
	}

	// Scope: default full grant; unknown values rejected.
	scope = vals.Get("scope")
	if scope == "" {
		scope = scopeRead + " " + scopeWrite
	}
	if !validScope(scope) {
		return nil, "", "", "", &authorizeFailure{code: "invalid_scope", desc: "supported scopes: read write", redirectRaw: redirectRaw, state: state}
	}
	return client, redirectRaw, scope, state, nil
}

// handleConsent is the consent form's submit target: the only path that
// issues authorization codes. CSRF-safe via SameSite=Lax session cookies
// (cross-site POSTs don't carry them).
func (o *OAuthServer) handleConsent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "POST required")
		return
	}
	userID, err := auth.UserIDFromContext(r.Context())
	if err != nil {
		o.oauthError(w, http.StatusUnauthorized, "invalid_request", "sign in first")
		return
	}
	var body struct {
		Authorize string `json:"authorize"` // the original authorize query string
		Approve   bool   `json:"approve"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	vals, err := url.ParseQuery(body.Authorize)
	if err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "bad authorize params")
		return
	}
	client, redirectRaw, scope, state, failure := o.validateAuthorize(r.Context(), vals)
	if failure != nil {
		o.authorizeFailure(w, failure)
		return
	}
	redirectURI, err := url.Parse(redirectRaw)
	if err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "bad redirect_uri")
		return
	}

	if !body.Approve {
		// RFC 6749 §4.1.2.1: decline = redirect with error=access_denied.
		o.authorizeFailure(w, &authorizeFailure{code: "access_denied", desc: "the resource owner denied the request", redirectRaw: redirectRaw, state: state})
		return
	}

	code, codeHash, gerr := auth.GenerateAuthorizationCode()
	if gerr != nil {
		o.Logger.Error("generate code", "err", gerr)
		o.authorizeFailure(w, &authorizeFailure{code: "server_error", desc: "could not issue code", redirectRaw: redirectRaw, state: state})
		return
	}
	now := o.now()
	if gerr = o.Store.OAuthCodes().Create(r.Context(), &store.OAuthCode{
		CodeHash:        codeHash,
		UserID:          userID,
		ClientID:        client.ClientID,
		RedirectURI:     redirectRaw,
		Scope:           scope,
		CodeChallenge:   vals.Get("code_challenge"),
		ChallengeMethod: "S256",
		ExpiresAt:       now.Add(o.codeTTL()),
		CreatedAt:       now,
	}); gerr != nil {
		o.Logger.Error("store code", "err", gerr)
		o.authorizeFailure(w, &authorizeFailure{code: "server_error", desc: "could not issue code", redirectRaw: redirectRaw, state: state})
		return
	}

	dst := *redirectURI
	rq := dst.Query()
	rq.Set("code", code)
	if state != "" {
		rq.Set("state", state)
	}
	rq.Set("iss", o.issuer())
	dst.RawQuery = rq.Encode()

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"redirect": dst.String()})
}

// handleClientInfo exposes the display name for a registered client — the
// consent screen shows who's asking. Client IDs are random 128-bit values;
// the name is cosmetic.
func (o *OAuthServer) handleClientInfo(w http.ResponseWriter, r *http.Request) {
	client, err := o.Store.OAuthClients().Get(r.Context(), r.URL.Query().Get("client_id"))
	if err != nil {
		o.oauthError(w, http.StatusNotFound, "invalid_request", "unknown client_id")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"client_id": client.ClientID, "client_name": client.Name})
}

func validScope(scope string) bool {
	for _, s := range strings.Fields(scope) {
		if s != scopeRead && s != scopeWrite {
			return false
		}
	}
	return true
}

// --- token endpoint ---

func (o *OAuthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "POST required")
		return
	}
	if err := r.ParseForm(); err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "bad form body")
		return
	}
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		o.tokenAuthorizationCode(w, r)
	case "refresh_token":
		o.tokenRefresh(w, r)
	default:
		o.oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (o *OAuthServer) tokenAuthorizationCode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	code := r.PostFormValue("code")
	verifier := r.PostFormValue("code_verifier")
	clientID := clientIDFrom(r)
	redirectURI := r.PostFormValue("redirect_uri")

	if code == "" || redirectURI == "" {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "code and redirect_uri are required")
		return
	}

	codeHash := auth.HashAuthorizationCode(code)
	rec, err := o.Store.OAuthCodes().Consume(ctx, codeHash, o.now())
	if err != nil {
		// Unknown, expired, or already-consumed codes are indistinguishable
		// to callers by design.
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "code is invalid or expired")
		return
	}
	if rec.ClientID != clientID || rec.RedirectURI != redirectURI {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "code does not belong to this client/redirect_uri")
		return
	}
	if !auth.ValidCodeVerifier(verifier) || !auth.VerifyPKCES256(verifier, rec.CodeChallenge) {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
		return
	}

	// A new authorization = a new rotation family.
	o.issueGrant(w, r, rec.UserID, rec.ClientID, rec.Scope, "")
}

func (o *OAuthServer) tokenRefresh(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	raw := r.PostFormValue("refresh_token")
	if raw == "" {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}
	clientID := clientIDFrom(r)

	rec, err := o.Store.RefreshTokens().GetByHash(ctx, auth.HashRefreshToken(raw))
	if err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "invalid refresh token")
		return
	}
	// Browser refresh tokens are refreshed via /v1/auth/refresh with cookies;
	// they are not valid at the OAuth token endpoint (separate realms).
	if rec.ClientID == "" {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "invalid refresh token")
		return
	}
	// Reuse of a revoked token = possible theft → kill the whole family,
	// exactly like the browser flow.
	if rec.RevokedAt != nil {
		_ = o.Store.RefreshTokens().RevokeFamily(ctx, rec.FamilyID, o.now())
		o.Logger.Warn("oauth refresh token reuse", "client_id", rec.ClientID, "family", rec.FamilyID)
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token reused; grant terminated")
		return
	}
	if !o.now().Before(rec.ExpiresAt) {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token expired")
		return
	}
	// Token must belong to the presenting client (when the client identifies
	// itself, which conformant clients do).
	if clientID != "" && clientID != rec.ClientID {
		o.oauthError(w, http.StatusBadRequest, "invalid_grant", "token does not belong to this client")
		return
	}
	// Scope narrowing is allowed if requested; never widening.
	scope := rec.Scope
	if req := r.PostFormValue("scope"); req != "" {
		if !validScope(req) || !scopeSubset(req, rec.Scope) {
			o.oauthError(w, http.StatusBadRequest, "invalid_scope", "requested scope exceeds grant")
			return
		}
		scope = req
	}

	// Rotate: revoke the presented row, mint a replacement in the same family.
	if err := o.Store.RefreshTokens().Revoke(ctx, rec.ID, o.now()); err != nil {
		o.Logger.Error("rotate refresh token", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "rotation failed")
		return
	}
	_ = o.Store.RefreshTokens().TouchLastUsed(ctx, rec.ID, o.now())

	o.issueGrant(w, r, rec.UserID, rec.ClientID, scope, rec.FamilyID)
}

// issueGrant mints the access token + rotating refresh token and writes the
// RFC 6749 §5.1 token response. An empty familyID starts a new rotation
// family; otherwise the chain continues.
func (o *OAuthServer) issueGrant(w http.ResponseWriter, r *http.Request, userID int64, clientID, scope, familyID string) {
	ctx := r.Context()
	now := o.now()
	access, err := auth.IssueMCPAccessToken(o.Keys, o.issuer(), userID, o.resourceURI(), scope, clientID, o.accessTTL(), now)
	if err != nil {
		o.Logger.Error("issue mcp access token", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "token issuance failed")
		return
	}
	refresh, refreshHash, err := auth.GenerateRefreshToken()
	if err != nil {
		o.Logger.Error("generate refresh token", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "token issuance failed")
		return
	}
	if familyID == "" {
		if familyID, err = auth.NewFamilyID(); err != nil {
			o.Logger.Error("new family", "err", err)
			o.oauthError(w, http.StatusInternalServerError, "server_error", "token issuance failed")
			return
		}
	}
	if _, err := o.Store.RefreshTokens().Create(ctx, &store.RefreshToken{
		UserID:    userID,
		TokenHash: refreshHash,
		FamilyID:  familyID,
		ClientID:  clientID,
		Scope:     scope,
		ExpiresAt: now.Add(o.Cfg.Auth.RefreshTokenTTL),
		CreatedAt: now,
		UserAgent: r.UserAgent(),
	}); err != nil {
		o.Logger.Error("store refresh token", "err", err)
		o.oauthError(w, http.StatusInternalServerError, "server_error", "token issuance failed")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(o.accessTTL().Seconds()),
		"refresh_token": refresh,
		"scope":         scope,
	})
}

// --- revocation (RFC 7009) ---

func (o *OAuthServer) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "POST required")
		return
	}
	if err := r.ParseForm(); err != nil {
		o.oauthError(w, http.StatusBadRequest, "invalid_request", "bad form body")
		return
	}
	raw := r.PostFormValue("token")
	clientID := clientIDFrom(r)
	// RFC 7009 §2.2: respond 200 even when the token is unknown or already
	// revoked — don't leak validity.
	if raw != "" {
		if rec, err := o.Store.RefreshTokens().GetByHash(r.Context(), auth.HashRefreshToken(raw)); err == nil {
			if clientID == "" || clientID == rec.ClientID {
				_ = o.Store.RefreshTokens().RevokeFamily(r.Context(), rec.FamilyID, o.now())
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

// --- shared helpers ---

// clientIDFrom reads client_id from the form body, falling back to HTTP Basic
// auth (client_id as username, empty secret) which some clients use even for
// public clients.
func clientIDFrom(r *http.Request) string {
	if id := r.PostFormValue("client_id"); id != "" {
		return id
	}
	if user, pass, ok := r.BasicAuth(); ok && pass == "" {
		return user
	}
	return ""
}

func scopeSubset(requested, granted string) bool {
	grantedSet := map[string]bool{}
	for _, s := range strings.Fields(granted) {
		grantedSet[s] = true
	}
	for _, s := range strings.Fields(requested) {
		if !grantedSet[s] {
			return false
		}
	}
	return true
}

func (o *OAuthServer) oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}
