//go:build windows

package keystore

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// loadSecret 以 Windows DPAPI 解密金鑰（綁定目前 Windows 使用者／機器）。
func loadSecret(path, service string) ([]byte, string, string, error) {
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, "", "", errNoSecret
	}
	secret, err := dpapiUnprotect(blob)
	if err != nil || len(secret) != keyBytes {
		return nil, "", "", errNoSecret
	}
	return secret, SourceDPAPI, "", nil
}

// saveSecret 以 Windows DPAPI 加密後寫入檔案。
func saveSecret(path, service string, secret []byte) (string, string, error) {
	blob, err := dpapiProtect(secret)
	if err != nil {
		// DPAPI 不可用（極少見）時退回 0600 檔案，至少能啟動。
		if writeErr := writeFileKey(path, secret); writeErr != nil {
			return "", "", writeErr
		}
		return SourceFile, fileWarning, nil
	}
	if err := writeFilePrivate(path, blob); err != nil {
		return "", "", err
	}
	return SourceDPAPI, "", nil
}

func dpapiProtect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errNoSecret
	}
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := make([]byte, out.Size)
	copy(buf, unsafe.Slice(out.Data, out.Size))
	return buf, nil
}

func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errNoSecret
	}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := make([]byte, out.Size)
	copy(buf, unsafe.Slice(out.Data, out.Size))
	return buf, nil
}
