package keystore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/crypto"
)

func TestLoadOrCreateIsStableAndUsable(t *testing.T) {
	dir := t.TempDir()

	first, err := LoadOrCreate(dir, "com.houzin.webnote.test")
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if len(first.Key) != 64 {
		t.Fatalf("expected 64 hex chars, got %d (%q)", len(first.Key), first.Key)
	}
	switch first.Source {
	case SourceDPAPI, SourceKeychain, SourceFile:
	default:
		t.Fatalf("unexpected source %q", first.Source)
	}
	if first.Source == SourceFile && first.Warning == "" {
		t.Fatalf("file-based key must carry a warning")
	}

	second, err := LoadOrCreate(dir, "com.houzin.webnote.test")
	if err != nil {
		t.Fatalf("LoadOrCreate (second): %v", err)
	}
	if second.Key != first.Key {
		t.Fatalf("key must be stable across loads")
	}

	// 產生的金鑰必須能直接用於 TokenCipher，且加解密可往返
	cipher, err := crypto.NewTokenCipher(first.Key)
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	enc, err := cipher.Encrypt("pat-secret")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	plain, err := cipher.Decrypt(enc)
	if err != nil || plain != "pat-secret" {
		t.Fatalf("roundtrip failed: %v (%q)", err, plain)
	}
}

func TestLoadOrCreateCreatesDirectoryAndRestrictsFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	if _, err := LoadOrCreate(dir, "com.houzin.webnote.test"); err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	keyPath := filepath.Join(dir, keyFileName)
	stat, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("key file missing: %v", err)
	}
	// Windows 上 os.FileMode 權限不具意義（DPAPI blob 由 ACL 保護），只在類 Unix 檢查。
	if os.PathSeparator == '/' {
		if stat.Mode().Perm()&0o077 != 0 {
			t.Fatalf("key file must not be readable by others, mode=%v", stat.Mode().Perm())
		}
	}
}

func TestLoadOrCreateReusesFileWhenCorrupted(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir, "com.houzin.webnote.test"); err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	keyPath := filepath.Join(dir, keyFileName)
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("x", 16)), 0o600); err != nil {
		t.Fatal(err)
	}
	// 內容壞掉時應重新產生可用的金鑰，而不是讓 App 起不來
	res, err := LoadOrCreate(dir, "com.houzin.webnote.test")
	if err != nil {
		t.Fatalf("LoadOrCreate should recover from corrupt key file: %v", err)
	}
	if len(res.Key) != 64 {
		t.Fatalf("expected regenerated key, got %q", res.Key)
	}
}

func TestLoadOrCreateRejectsEmptyDir(t *testing.T) {
	if _, err := LoadOrCreate("  ", "svc"); err == nil {
		t.Fatalf("expected error for empty dir")
	}
}
