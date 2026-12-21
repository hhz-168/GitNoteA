//go:build !windows && !darwin

package keystore

// loadSecret 在沒有系統金鑰保管服務的平台（Linux、BSD 等）直接讀取 0600 檔案。
func loadSecret(path, service string) ([]byte, string, string, error) {
	secret, err := readFileKey(path)
	if err != nil {
		return nil, "", "", err
	}
	return secret, SourceFile, fileWarning, nil
}

// saveSecret 以 0600 權限的檔案保存金鑰。
//
// TODO(desktop-linux): 接上 libsecret（`secret-tool`）後即可與 macOS Keychain 對齊；
// 目前的退路是計畫書允許的「600 權限檔案 ＋ 警告」。
func saveSecret(path, service string, secret []byte) (string, string, error) {
	if err := writeFileKey(path, secret); err != nil {
		return "", "", err
	}
	return SourceFile, fileWarning, nil
}
