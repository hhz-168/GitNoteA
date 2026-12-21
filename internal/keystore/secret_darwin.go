//go:build darwin

package keystore

import (
	"encoding/hex"
	"os/exec"
	"strings"
)

// keychainAccount 為 Keychain 中的帳號欄位（同一台機器上的所有 WebNote 設定檔共用一把金鑰）。
const keychainAccount = "token-key"

// loadSecret 優先向 macOS Keychain 取金鑰；取不到再退回 0600 檔案。
func loadSecret(path, service string) ([]byte, string, string, error) {
	if out, err := exec.Command("security", "find-generic-password", "-s", service, "-a", keychainAccount, "-w").Output(); err == nil {
		if secret, decErr := hex.DecodeString(strings.TrimSpace(string(out))); decErr == nil && len(secret) == keyBytes {
			return secret, SourceKeychain, "", nil
		}
	}
	secret, err := readFileKey(path)
	if err != nil {
		return nil, "", "", err
	}
	return secret, SourceFile, fileWarning, nil
}

// saveSecret 寫入 macOS Keychain；CLI 不可用時退回 0600 檔案並回報 Warning。
func saveSecret(path, service string, secret []byte) (string, string, error) {
	encoded := hex.EncodeToString(secret)
	cmd := exec.Command("security", "add-generic-password", "-U", "-s", service, "-a", keychainAccount, "-w", encoded)
	if err := cmd.Run(); err == nil {
		return SourceKeychain, "", nil
	}
	if err := writeFileKey(path, secret); err != nil {
		return "", "", err
	}
	return SourceFile, fileWarning, nil
}
