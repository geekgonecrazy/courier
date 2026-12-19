// Command genkeys prints the keys the server needs for config.
//
// Usage:
//
//	go run ./cmd/genkeys
//
// Output: an ES256 (P-256) signing key for JWT_PRIVATE_KEY — a PKCS#8 PEM
// private key (for config file use) and the same key as single-line base64
// (for the environment variable) — plus a random AES-256 key for
// MAIL_ENCRYPTION_KEY, which encrypts IMAP and CalDAV passwords at rest. The
// derived key ID and public JWK are printed for reference.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/secret"
)

func main() {
	ks, err := auth.GenerateKeySet()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate: %v\n", err)
		os.Exit(1)
	}
	pem, err := ks.MarshalPEM()
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode: %v\n", err)
		os.Exit(1)
	}
	b64, err := ks.MarshalBase64()
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode: %v\n", err)
		os.Exit(1)
	}
	encryptionKey, err := secret.GenerateKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate encryption key: %v\n", err)
		os.Exit(1)
	}

	jwk := ks.PublicJWK()
	jwkJSON, _ := json.MarshalIndent(struct {
		Keys []auth.JWK `json:"keys"`
	}{[]auth.JWK{jwk}}, "", "  ")

	fmt.Print(pem)
	fmt.Printf("\nsigning key (ES256), env form (single line, for JWT_PRIVATE_KEY):\nJWT_PRIVATE_KEY=%s\n", b64)
	fmt.Printf("\npassword encryption key (AES-256-GCM), env form (for MAIL_ENCRYPTION_KEY):\nMAIL_ENCRYPTION_KEY=%s\n", encryptionKey)
	fmt.Printf("\nkid: %s\n", ks.KID)
	fmt.Printf("public JWK (informational; served at /.well-known/jwks.json):\n%s\n", jwkJSON)
}
