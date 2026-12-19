package auth

import (
	"errors"
	"testing"
	"time"
)

func TestPasswordRoundtrip(t *testing.T) {
	hash, err := HashPassword("hunter2-correct-horse")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPassword(hash, "hunter2-correct-horse"); err != nil {
		t.Fatalf("expected match, got %v", err)
	}
	if err := VerifyPassword(hash, "wrong"); !errors.Is(err, ErrPasswordMismatch) {
		t.Fatalf("expected mismatch, got %v", err)
	}
}

func newTestKeySet(t *testing.T) *KeySet {
	t.Helper()
	ks, err := GenerateKeySet()
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func TestJWTRoundtrip(t *testing.T) {
	ks := newTestKeySet(t)
	now := time.Now()
	tok, err := IssueAccessToken(ks, "https://x.example", 42, time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := ParseAccessToken(ks, tok, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != 42 {
		t.Fatalf("subject = %d, want 42", claims.Subject)
	}
}

func TestJWTExpiry(t *testing.T) {
	ks := newTestKeySet(t)
	now := time.Now()
	tok, err := IssueAccessToken(ks, "https://x.example", 1, time.Second, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAccessToken(ks, tok, now.Add(2*time.Second)); !errors.Is(err, ErrJWTExpired) {
		t.Fatalf("expected expired, got %v", err)
	}
}

func TestJWTBadSig(t *testing.T) {
	ks := newTestKeySet(t)
	other := newTestKeySet(t)
	tok, _ := IssueAccessToken(ks, "https://x.example", 1, time.Minute, time.Now())
	if _, err := ParseAccessToken(other, tok, time.Now()); !errors.Is(err, ErrJWTBadSig) {
		t.Fatalf("expected bad sig, got %v", err)
	}
}

func TestMCPAccessToken(t *testing.T) {
	ks := newTestKeySet(t)
	now := time.Now()
	const iss, aud = "https://x.example", "https://x.example/mcp"

	tok, err := IssueMCPAccessToken(ks, iss, 1, aud, "read write", "mcp-claude", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseMCPAccessToken(ks, tok, iss, aud, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != 1 || c.Audience != aud || c.Scope != "read write" || c.ClientID != "mcp-claude" || c.JTI == "" {
		t.Fatalf("unexpected claims: %+v", c)
	}

	// Wrong audience → reject (RFC 8707 resource binding).
	if _, err := ParseMCPAccessToken(ks, tok, iss, "https://other.example/mcp", now); !errors.Is(err, ErrJWTAudience) {
		t.Fatalf("expected audience mismatch, got %v", err)
	}
	// Wrong issuer → reject.
	if _, err := ParseMCPAccessToken(ks, tok, "https://other.example", aud, now); !errors.Is(err, ErrJWTIssuer) {
		t.Fatalf("expected issuer mismatch, got %v", err)
	}
}

func TestJWKAndThumbprint(t *testing.T) {
	ks := newTestKeySet(t)
	jwk := ks.PublicJWK()
	if jwk.KTY != "EC" || jwk.CRV != "P-256" || jwk.ALG != "ES256" || jwk.KID == "" {
		t.Fatalf("unexpected jwk: %+v", jwk)
	}
	if ks.KID != jwk.KID {
		t.Fatalf("kid mismatch: %q vs %q", ks.KID, jwk.KID)
	}
	// Same key must always produce the same thumbprint.
	if JWKMThumbprint(ks.Private) != ks.KID {
		t.Fatal("thumbprint not stable")
	}
}

func TestRefreshTokenHash(t *testing.T) {
	tok, hash, err := GenerateRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if HashRefreshToken(tok) != hash {
		t.Fatal("hash mismatch")
	}
}

// TestJWTHandlesShortCoordinates is a regression test for signature
// encoding: big.Int drops leading zero bytes, so about 1 in 128 signatures
// have an r or s shorter than 32 bytes. Those must still verify.
func TestJWTHandlesShortCoordinates(t *testing.T) {
	ks := newTestKeySet(t)
	now := time.Now()
	const n = 20000 // P(no short coordinate in n signatures) ≈ (127/128)^n ≈ 0
	for i := 0; i < n; i++ {
		tok, err := IssueAccessToken(ks, "https://x.example", 1, time.Minute, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseAccessToken(ks, tok, now); err != nil {
			t.Fatalf("signature %d failed to verify: %v", i, err)
		}
	}
}
