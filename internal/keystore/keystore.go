// Package keystore 負責保管「Token 加密金鑰」（AES-256-GCM 的主金鑰）。
//
// 設計目標：
//   - 桌面版首次啟動時自動產生 32 bytes 隨機金鑰，使用者不需要手動設定環境變數；
//   - 金鑰本身不落明文：Windows 用 DPAPI（綁定目前 Windows 使用者）、macOS 用 Keychain；
//   - 其他平台（或上面兩種機制不可用時）退回「0600 權限檔案」並回報 Warning，讓上層可以提示使用者。
//
// 注意：金鑰遺失（換電腦、重裝系統、清除 Keychain）等同既有加密 Token 無法解密，
// 使用者只需重新輸入一次 PAT；本機筆記與工作副本不受影響。
package keystore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SourceDPAPI 表示金鑰由 Windows DPAPI 保護。
	SourceDPAPI = "dpapi"
	// SourceKeychain 表示金鑰存放在 macOS Keychain。
	SourceKeychain = "keychain"
	// SourceFile 表示金鑰以 0600 權限的檔案保存（未額外保護）。
	SourceFile = "file"
)

// keyFileName 為金鑰檔名（Windows DPAPI blob / 其他平台的 hex 文字）。
const keyFileName = "token.key"

// keyBytes 為主金鑰長度（AES-256）。
const keyBytes = 32

// fileWarning 為「只有檔案權限保護」時回報給上層的提示文字。
const fileWarning = "Token 加密金鑰僅以檔案權限（0600）保護；此平台未提供 DPAPI／Keychain 等安全儲存"

// errNoSecret 表示尚未產生過金鑰（首次啟動）。
var errNoSecret = errors.New("keystore: key not found")

// Result 為 LoadOrCreate 的結果。
type Result struct {
	// Key 為 64 字元 hex 字串（32 bytes），可直接交給 crypto.NewTokenCipher。
	Key string
	// Source 為實際使用的保護方式（dpapi / keychain / file）。
	Source string
	// Warning 非空代表金鑰只有最基本的檔案權限保護，應提示使用者。
	Warning string
}

// LoadOrCreate 讀取既有金鑰；不存在或無法解密時產生新金鑰並存回 dir。
func LoadOrCreate(dir, service string) (Result, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return Result{}, errors.New("keystore: data dir is empty")
	}
	if strings.TrimSpace(service) == "" {
		service = "com.houzin.webnote"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Result{}, fmt.Errorf("keystore: create dir: %w", err)
	}
	keyPath := filepath.Join(dir, keyFileName)

	if secret, source, warning, err := loadSecret(keyPath, service); err == nil && len(secret) == keyBytes {
		return Result{Key: hex.EncodeToString(secret), Source: source, Warning: warning}, nil
	}

	secret := make([]byte, keyBytes)
	if _, err := rand.Read(secret); err != nil {
		return Result{}, fmt.Errorf("keystore: generate key: %w", err)
	}
	source, warning, err := saveSecret(keyPath, service, secret)
	if err != nil {
		return Result{}, err
	}
	return Result{Key: hex.EncodeToString(secret), Source: source, Warning: warning}, nil
}

// writeFilePrivate 以 0600 權限寫入（先寫暫存檔再改名，避免中斷造成半個檔案）。
func writeFilePrivate(path string, data []byte) error {	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".token.key.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// readFileKey 讀取 0600 檔案中的 hex 金鑰。
func readFileKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoSecret
		}
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errNoSecret
	}
	secret, err := hex.DecodeString(trimmed)
	if err != nil {
		return nil, errNoSecret
	}
	return secret, nil
}

// writeFileKey 以 hex 文字形式寫入 0600 金鑰檔（未額外保護時的退路）。
func writeFileKey(path string, secret []byte) error {
	return writeFilePrivate(path, []byte(hex.EncodeToString(secret)))
}
