package auth

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// Minimal JWS (ES256 / ECDSA P-256) issue/parse for JWTs, done by hand to
// avoid pulling another dep. Signing keys are asymmetric; the public half is
// published at /.well-known/jwks.json so third parties can validate tokens
// (see keys.go).
//
// Two token profiles share this code:
//
//   - Browser session tokens: typ "JWT", sub/iat/exp only. No audience —
//     they're only ever validated by the issuing deployment's middleware.
//   - MCP access tokens: typ "at+jwt" (RFC 9068 profile) with iss, aud
//     (RFC 8707 resource indicator), scope, client_id and jti claims.

var (
	ErrJWTMalformed = errors.New("jwt malformed")
	ErrJWTBadSig    = errors.New("jwt bad signature")
	ErrJWTExpired   = errors.New("jwt expired")
	ErrJWTAudience  = errors.New("jwt audience mismatch")
	ErrJWTIssuer    = errors.New("jwt issuer mismatch")
)

// BrowserClaims is the minimal claim set validated for browser session tokens.
type BrowserClaims struct {
	Subject  int64
	IssuedAt time.Time
	Expires  time.Time
}

// AccessTokenClaims is the claim set carried by MCP access tokens.
type AccessTokenClaims struct {
	Subject  int64
	Issuer   string
	Audience string
	Scope    string
	ClientID string
	JTI      string
	IssuedAt time.Time
	Expires  time.Time
}

// IssueAccessToken mints a browser session token.
func IssueAccessToken(ks *KeySet, issuer string, userID int64, ttl time.Duration, now time.Time) (string, error) {
	payload := map[string]any{
		"iss": issuer,
		"sub": strconv.FormatInt(userID, 10),
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
	}
	return signJWS(ks, "JWT", payload)
}

// IssueMCPAccessToken mints an MCP access token (RFC 9068 at+jwt profile).
// audience is the RFC 8707 resource indicator of the MCP endpoint.
func IssueMCPAccessToken(ks *KeySet, issuer string, userID int64, audience, scope, clientID string, ttl time.Duration, now time.Time) (string, error) {
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("jti: %w", err)
	}
	payload := map[string]any{
		"iss":       issuer,
		"sub":       strconv.FormatInt(userID, 10),
		"aud":       audience,
		"scope":     scope,
		"client_id": clientID,
		"jti":       base64.RawURLEncoding.EncodeToString(jti),
		"iat":       now.Unix(),
		"exp":       now.Add(ttl).Unix(),
	}
	return signJWS(ks, "at+jwt", payload)
}

// ParseAccessToken verifies signature + expiry for a browser session token.
func ParseAccessToken(ks *KeySet, token string, now time.Time) (*BrowserClaims, error) {
	payload, err := verifyJWS(ks, token)
	if err != nil {
		return nil, err
	}
	c, err := browserClaimsFromPayload(payload)
	if err != nil {
		return nil, err
	}
	if !now.Before(c.Expires) {
		return nil, ErrJWTExpired
	}
	return c, nil
}

// ParseMCPAccessToken verifies signature, expiry, issuer and audience for an
// MCP access token.
func ParseMCPAccessToken(ks *KeySet, token, issuer, audience string, now time.Time) (*AccessTokenClaims, error) {
	payload, err := verifyJWS(ks, token)
	if err != nil {
		return nil, err
	}
	c, err := accessClaimsFromPayload(payload)
	if err != nil {
		return nil, err
	}
	if !now.Before(c.Expires) {
		return nil, ErrJWTExpired
	}
	if c.Audience != audience {
		return nil, ErrJWTAudience
	}
	if issuer != "" && c.Issuer != issuer {
		return nil, ErrJWTIssuer
	}
	return c, nil
}

// --- signing ---

func signJWS(ks *KeySet, typ string, payload map[string]any) (string, error) {
	header := map[string]any{"alg": "ES256", "typ": typ, "kid": ks.KID}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	signing := b64url(headerJSON) + "." + b64url(payloadJSON)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, ks.Private, digest[:])
	if err != nil {
		return "", fmt.Errorf("es256 sign: %w", err)
	}
	// JOSE: raw r||s, each left-padded to the 32-byte field size. big.Int
	// trims leading zero bytes, and copy() writes left-aligned, so a value
	// shorter than 32 bytes must be shifted to the right end of its half.
	// (Getting this wrong invalidates ~1 in 128 signatures: the ones where
	// r or s happens to start with a zero byte.)
	sig := make([]byte, 64)
	rb, sb := r.Bytes(), s.Bytes()
	copy(sig[32-len(rb):32], rb)
	copy(sig[64-len(sb):64], sb)
	return signing + "." + b64url(sig), nil
}

func verifyJWS(ks *KeySet, token string) (map[string]any, error) {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, ErrJWTMalformed
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, ErrJWTMalformed
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[0:32])
	s := new(big.Int).SetBytes(sig[32:64])
	if !ecdsa.Verify(&ks.Private.PublicKey, digest[:], r, s) {
		return nil, ErrJWTBadSig
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrJWTMalformed
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, ErrJWTMalformed
	}
	return payload, nil
}

// --- claim extraction ---

func browserClaimsFromPayload(p map[string]any) (*BrowserClaims, error) {
	c := BrowserClaims{}
	sub, err := claimString(p, "sub")
	if err != nil {
		return nil, err
	}
	c.Subject, err = strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: parse sub", ErrJWTMalformed)
	}
	if c.IssuedAt, err = claimTime(p, "iat"); err != nil {
		return nil, err
	}
	if c.Expires, err = claimTime(p, "exp"); err != nil {
		return nil, err
	}
	return &c, nil
}

func accessClaimsFromPayload(p map[string]any) (*AccessTokenClaims, error) {
	c := AccessTokenClaims{}
	sub, err := claimString(p, "sub")
	if err != nil {
		return nil, err
	}
	c.Subject, err = strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: parse sub", ErrJWTMalformed)
	}
	if c.Audience, err = claimString(p, "aud"); err != nil {
		return nil, err
	}
	if c.Scope, err = claimString(p, "scope"); err != nil {
		return nil, err
	}
	if c.ClientID, err = claimString(p, "client_id"); err != nil {
		return nil, err
	}
	if c.JTI, err = claimString(p, "jti"); err != nil {
		return nil, err
	}
	if c.Issuer, err = claimString(p, "iss"); err != nil {
		return nil, err
	}
	if c.IssuedAt, err = claimTime(p, "iat"); err != nil {
		return nil, err
	}
	if c.Expires, err = claimTime(p, "exp"); err != nil {
		return nil, err
	}
	return &c, nil
}

func claimString(p map[string]any, key string) (string, error) {
	v, ok := p[key].(string)
	if !ok || v == "" {
		return "", fmt.Errorf("%w: missing %s claim", ErrJWTMalformed, key)
	}
	return v, nil
}

func claimTime(p map[string]any, key string) (time.Time, error) {
	f, ok := p[key].(float64)
	if !ok {
		return time.Time{}, fmt.Errorf("%w: missing %s claim", ErrJWTMalformed, key)
	}
	return time.Unix(int64(f), 0), nil
}

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}
