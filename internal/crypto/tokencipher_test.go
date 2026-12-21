package crypto

import (
	"errors"
	"testing"
)

func TestTokenCipherRoundTripAndErrors(t *testing.T) {
	keys := []string{
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"my-strong-passphrase-at-least-16",
	}

	for _, k := range keys {
		c, err := NewTokenCipher(k)
		if err != nil {
			t.Fatalf("NewTokenCipher(%q) failed: %v", k, err)
		}

		enc1, err := c.Encrypt("gho_secret_token_123")
		if err != nil {
			t.Fatal(err)
		}
		enc2, err := c.Encrypt("gho_secret_token_123")
		if err != nil {
			t.Fatal(err)
		}
		if enc1 == enc2 {
			t.Fatal("expected unique random nonce per encryption")
		}

		dec, err := c.Decrypt(enc1)
		if err != nil || dec != "gho_secret_token_123" {
			t.Fatalf("Decrypt failed: got %q, err=%v", dec, err)
		}

		if _, err := c.Decrypt(enc1 + "tamper"); !errors.Is(err, ErrInvalidCiphertext) {
			t.Fatalf("expected ErrInvalidCiphertext on tamper, got %v", err)
		}
	}

	other, _ := NewTokenCipher("different-passphrase-1234567890")
	c, _ := NewTokenCipher(keys[2])
	enc, _ := c.Encrypt("secret")
	if _, err := other.Decrypt(enc); !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("expected ErrInvalidCiphertext with wrong key, got %v", err)
	}

	if _, err := NewTokenCipher(""); !errors.Is(err, ErrEmptyEncryptionKey) {
		t.Fatalf("expected ErrEmptyEncryptionKey, got %v", err)
	}
	if _, err := NewTokenCipher("short"); !errors.Is(err, ErrWeakEncryptionKey) {
		t.Fatalf("expected ErrWeakEncryptionKey, got %v", err)
	}
}
