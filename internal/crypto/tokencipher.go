package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

const cipherPrefix = "v1:"

var (
	ErrEmptyEncryptionKey = errors.New("token encryption key is empty")
	ErrWeakEncryptionKey  = errors.New("token encryption key must be at least 16 characters (or 32-byte hex/base64)")
	ErrInvalidCiphertext  = errors.New("invalid encrypted token payload")
)

// TokenCipher 使用 AES-256-GCM 加解密 OAuth Access / Refresh Token。
type TokenCipher struct {
	aead cipher.AEAD
}

// NewTokenCipher 由設定字串建立 AES-256-GCM 加密器：
// 支援 64 字元 Hex、Base64 編碼之 32 bytes 金鑰，或長度 >=16 字元之密碼字串（經 SHA-256 衍生 32 bytes）。
func NewTokenCipher(rawKey string) (*TokenCipher, error) {
	keyStr := strings.TrimSpace(rawKey)
	if keyStr == "" {
		return nil, ErrEmptyEncryptionKey
	}

	keyBytes, err := deriveKey32(keyStr)
	if err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("create aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	return &TokenCipher{aead: aead}, nil
}

func deriveKey32(keyStr string) ([]byte, error) {
	if len(keyStr) == 64 {
		if b, err := hex.DecodeString(keyStr); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(keyStr); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(keyStr); err == nil && len(b) == 32 {
		return b, nil
	}
	if len(keyStr) < 16 {
		return nil, ErrWeakEncryptionKey
	}
	sum := sha256.Sum256([]byte(keyStr))
	return sum[:], nil
}

func (c *TokenCipher) Encrypt(plaintext string) (string, error) {
	if c == nil || c.aead == nil {
		return "", ErrEmptyEncryptionKey
	}
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return cipherPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (c *TokenCipher) Decrypt(encoded string) (string, error) {
	if c == nil || c.aead == nil {
		return "", ErrEmptyEncryptionKey
	}
	if encoded == "" {
		return "", nil
	}
	if !strings.HasPrefix(encoded, cipherPrefix) {
		return "", ErrInvalidCiphertext
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, cipherPrefix))
	if err != nil {
		return "", ErrInvalidCiphertext
	}
	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", ErrInvalidCiphertext
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", ErrInvalidCiphertext
	}
	return string(plain), nil
}
