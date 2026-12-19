// Package secret encrypts secrets at rest (IMAP and CalDAV passwords) with
// AES-256-GCM.
//
// The key comes from config (an environment variable expanded by the config
// loader) and is 32 bytes, base64- or hex-encoded. Ciphertexts are stored as
// "v1:" + base64(nonce || ciphertext), so a future key or scheme change can
// be introduced as a new version prefix without touching old rows.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const versionPrefix = "v1:"

var (
	ErrKeyFormat   = errors.New("encryption key must be 32 bytes, base64- or hex-encoded")
	ErrCiphertext  = errors.New("ciphertext is malformed")
	ErrWrongKey    = errors.New("ciphertext could not be decrypted with this key")
	ErrKeyRequired = errors.New("encryption key is required")
)

// Box encrypts and decrypts with a fixed AES-256 key.
type Box struct {
	aead cipher.AEAD
}

// ParseKey decodes a 32-byte key. Accepted encodings: standard or URL-safe
// base64 (with or without padding), or 64 hex characters.
func ParseKey(s string) ([32]byte, error) {
	var key [32]byte
	raw := strings.TrimSpace(s)
	if raw == "" {
		return key, ErrKeyRequired
	}
	if b, ok := parseHex32(raw); ok {
		return [32]byte(b), nil
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		b, err := enc.DecodeString(raw)
		if err != nil || len(b) != 32 {
			continue
		}
		return [32]byte(b), nil
	}
	return key, ErrKeyFormat
}

// New builds a Box from a config-style key string.
func New(key string) (*Box, error) {
	k, err := ParseKey(key)
	if err != nil {
		return nil, err
	}
	return FromKey(k)
}

// FromKey builds a Box from raw key bytes.
func FromKey(key [32]byte) (*Box, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return &Box{aead: aead}, nil
}

// GenerateKey returns a fresh random key in the single-line base64 form used
// by config (and printed by cmd/genkeys).
func GenerateKey() (string, error) {
	var key [32]byte
	if _, err := io.ReadFull(rand.Reader, key[:]); err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(key[:]), nil
}

// Encrypt seals plaintext. The nonce (fresh per call) is prepended to the
// ciphertext; GCM's authentication tag catches tampering and wrong keys.
func (b *Box) Encrypt(plaintext []byte) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, plaintext, nil)
	return versionPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt opens a ciphertext produced by Encrypt.
func (b *Box) Decrypt(s string) ([]byte, error) {
	if !strings.HasPrefix(s, versionPrefix) {
		return nil, ErrCiphertext
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, versionPrefix))
	if err != nil {
		return nil, ErrCiphertext
	}
	nonceSize := b.aead.NonceSize()
	if len(raw) < nonceSize {
		return nil, ErrCiphertext
	}
	plain, err := b.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return nil, ErrWrongKey
	}
	return plain, nil
}

func parseHex32(s string) ([]byte, bool) {
	if len(s) != 64 {
		return nil, false
	}
	out := make([]byte, 32)
	for i := 0; i < len(s); i += 2 {
		hi, ok1 := hexNibble(s[i])
		lo, ok2 := hexNibble(s[i+1])
		if !ok1 || !ok2 {
			return nil, false
		}
		out[i/2] = hi<<4 | lo
	}
	return out, true
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
