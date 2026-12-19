package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// ES256 (ECDSA P-256) key handling for JWT signing and RFC 7517 JWK export.
// Keys live in config as PKCS#8 PEM; the public half is published via JWKS.

var (
	ErrKeyMalformed = errors.New("jwt key malformed")
)

// KeySet holds the signing key(s). Today: one key. The JWKS endpoint serves a
// slice so future rotation is additive (publish old+new, flip the signer).
type KeySet struct {
	Private *ecdsa.PrivateKey
	KID     string // RFC 7638 JWK thumbprint
}

// LoadKeySet decodes a private key: PKCS#8 PEM, SEC1 EC PEM, or single-line
// base64 (std or URL alphabet) of PKCS#8 DER. The base64 form exists because
// config env expansion happens before YAML parsing — a multi-line PEM
// environment variable would break the YAML scalar.
func LoadKeySet(pemBytes string) (*KeySet, error) {
	block, _ := pem.Decode([]byte(pemBytes))
	var der []byte
	if block != nil {
		der = block.Bytes
	} else if !strings.Contains(pemBytes, "-----BEGIN") {
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pemBytes)); err == nil {
			der = b
		} else if b, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(pemBytes)); err == nil {
			der = b
		} else if b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(pemBytes)); err == nil {
			der = b
		}
	}
	if der == nil {
		return nil, fmt.Errorf("%w: no PEM block or base64 key material found", ErrKeyMalformed)
	}
	generic, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		// Also accept SEC1 (what `openssl ecparam -genkey` emits) for convenience.
		if k, serr := x509.ParseECPrivateKey(der); serr == nil {
			generic = k
		} else {
			return nil, fmt.Errorf("%w: %v", ErrKeyMalformed, err)
		}
	}
	key, ok := generic.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: not an EC private key", ErrKeyMalformed)
	}
	if key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%w: curve must be P-256", ErrKeyMalformed)
	}
	return &KeySet{Private: key, KID: JWKMThumbprint(key)}, nil
}

// GenerateKeySet creates a fresh P-256 keyset (used by cmd/genkeys).
func GenerateKeySet() (*KeySet, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	return &KeySet{Private: key, KID: JWKMThumbprint(key)}, nil
}

// MarshalPEM encodes the private key as PKCS#8 PEM.
func (ks *KeySet) MarshalPEM() (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(ks.Private)
	if err != nil {
		return "", fmt.Errorf("marshal pkcs8: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// MarshalBase64 encodes the private key as a single-line base64 PKCS#8 DER —
// the form that survives `JWT_PRIVATE_KEY` env expansion (see LoadKeySet).
func (ks *KeySet) MarshalBase64() (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(ks.Private)
	if err != nil {
		return "", fmt.Errorf("marshal pkcs8: %w", err)
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

// JWKMThumbprint computes the RFC 7638 SHA-256 thumbprint of the public key,
// used as the JOSE `kid`.
func JWKMThumbprint(key *ecdsa.PrivateKey) string {
	canonical, err := json.Marshal(struct {
		CRV string `json:"crv"`
		KTY string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}{
		CRV: "P-256",
		KTY: "EC",
		X:   b64urlCoord(key.X.Bytes()),
		Y:   b64urlCoord(key.Y.Bytes()),
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// JWK is one RFC 7517 JSON Web Key describing an EC public key.
type JWK struct {
	KTY string `json:"kty"`
	CRV string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	KID string `json:"kid"`
	ALG string `json:"alg"`
	USE string `json:"use"`
}

// ecJWK builds the EC JWK fields for the key's public half.
func ecJWK(key *ecdsa.PrivateKey) JWK {
	return JWK{
		KTY: "EC",
		CRV: "P-256",
		X:   b64urlCoord(key.X.Bytes()),
		Y:   b64urlCoord(key.Y.Bytes()),
		KID: JWKMThumbprint(key),
		ALG: "ES256",
		USE: "sig",
	}
}

// PublicJWK returns the publishable JWK (no private material).
func (ks *KeySet) PublicJWK() JWK { return ecJWK(ks.Private) }

// b64urlCoord encodes a big-endian coordinate. x509 gives us left-trimmed
// bytes, so left-pad to the 32-byte P-256 field size as JOSE requires.
func b64urlCoord(b []byte) string {
	padded := make([]byte, 32)
	copy(padded[32-len(b):], b)
	return base64.RawURLEncoding.EncodeToString(padded)
}
