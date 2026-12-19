package secret

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

const testKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // base64 of 32 ascii bytes

func mustNew(t *testing.T, key string) *Box {
	t.Helper()
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundtrip(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	b := mustNew(t, key)
	ct, err := b.Encrypt([]byte("app-specific-password"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ct, "v1:") {
		t.Fatalf("missing version prefix: %q", ct)
	}
	if strings.Contains(ct, "app-specific-password") {
		t.Fatal("plaintext leaked into ciphertext")
	}
	pt, err := b.Decrypt(ct)
	if err != nil {
		t.Fatal(err)
	}
	if string(pt) != "app-specific-password" {
		t.Fatalf("roundtrip mismatch: %q", pt)
	}

	// Two encryptions of the same value differ (fresh nonce per call).
	ct2, _ := b.Encrypt([]byte("app-specific-password"))
	if ct == ct2 {
		t.Fatal("nonce reuse: identical ciphertexts")
	}
}

func TestKeyEncodings(t *testing.T) {
	// Bytes chosen so every base64 alphabet differs in output.
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(0xfb + i)
	}
	encodings := map[string]*base64.Encoding{
		"std":    base64.StdEncoding,
		"rawstd": base64.RawStdEncoding,
		"url":    base64.URLEncoding,
		"rawurl": base64.RawURLEncoding,
	}
	for name, enc := range encodings {
		for _, wrap := range []func(string) string{identity, func(s string) string { return "  " + s + "\n" }} {
			key, err := ParseKey(wrap(enc.EncodeToString(raw)))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if !bytes.Equal(key[:], raw) {
				t.Errorf("%s: key bytes differ", name)
			}
		}
	}
	key, err := ParseKey(hex.EncodeToString(raw))
	if err != nil || !bytes.Equal(key[:], raw) {
		t.Errorf("hex: err=%v", err)
	}
	if key, err := ParseKey(strings.ToUpper(hex.EncodeToString(raw))); err != nil || !bytes.Equal(key[:], raw) {
		t.Errorf("HEX: err=%v", err)
	}

	for name, bad := range map[string]string{
		"empty":   "",
		"short":   base64.StdEncoding.EncodeToString([]byte("too short")),
		"nothex":  strings.Repeat("z", 64),
		"junk":    "not a key",
		"partial": testKey[:10],
	} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func identity(s string) string { return s }

func TestWrongKeyAndTampering(t *testing.T) {
	k1, _ := GenerateKey()
	k2, _ := GenerateKey()
	b1, b2 := mustNew(t, k1), mustNew(t, k2)
	ct, err := b1.Encrypt([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b2.Decrypt(ct); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: got %v", err)
	}

	// Change one character in the middle of the ciphertext (a position
	// whose bits are all significant): GCM must reject it.
	raw := []byte(ct)
	i := len(raw) / 2
	if raw[i] == 'A' {
		raw[i] = 'B'
	} else {
		raw[i] = 'A'
	}
	if string(raw) == ct {
		t.Fatal("test bug: tampering changed nothing")
	}
	if _, err := b1.Decrypt(string(raw)); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}

	for _, bad := range []string{"", "v1", "v1:", "v1:!!!", "nope:AAAA"} {
		if _, err := b1.Decrypt(bad); !errors.Is(err, ErrCiphertext) {
			t.Fatalf("Decrypt(%q): got %v", bad, err)
		}
	}
}

func TestLargePlaintext(t *testing.T) {
	b := mustNew(t, testKey)
	plain := bytes.Repeat([]byte("x"), 1<<20)
	ct, err := b.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Decrypt(ct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatal("large plaintext mismatch")
	}
}
