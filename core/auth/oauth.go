package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"regexp"
)

// Authorization code + PKCE (RFC 7636) helpers. The MCP spec requires OAuth
// 2.1, which drops the plain challenge method — S256 only.

// GenerateAuthorizationCode returns (code, sha256HexHash). Same shape as
// GenerateRefreshToken: the code goes to the client URL, only the hash is
// stored (one-time use, 60s TTL).
func GenerateAuthorizationCode() (code, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("rand: %w", err)
	}
	code = base64.RawURLEncoding.EncodeToString(buf)
	return code, HashAuthorizationCode(code), nil
}

func HashAuthorizationCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// VerifyPKCES256 checks code_verifier against the stored S256 challenge:
// base64url(SHA256(verifier)) == challenge (RFC 7636 §4.6).
func VerifyPKCES256(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	expected := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(expected), []byte(challenge)) == 1
}

// verifierRe matches RFC 7636 §4.1: 43-128 chars of [A-Za-z0-9-._~].
var verifierRe = regexp.MustCompile(`^[A-Za-z0-9\-._~]{43,128}$`)

// ValidCodeVerifier reports whether the verifier is well-formed before we
// spend a code redemption on it.
func ValidCodeVerifier(verifier string) bool {
	return verifierRe.MatchString(verifier)
}
