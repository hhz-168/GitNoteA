package gitprovider

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/houzin/webnote/internal/config"
)

// PATProviderIDPrefix 標記「本機 PAT 直連」的連線；資料庫中的 provider_id 以此開頭，
// 與管理員設定的 OAuth provider（registry）區分開來。
const PATProviderIDPrefix = "pat/"

var (
	ErrUnsupportedPATProvider = errors.New("不支援的 Git 平台類型")
	ErrInvalidPATBaseURL      = errors.New("Git 平台網址不合法（僅接受 http/https，且不可夾帶帳密或參數）")
)

// PATProviderTypes 為本機直連支援的平台類型（type → 顯示名稱）。
var PATProviderTypes = map[string]string{
	"github": "GitHub",
	"gitlab": "GitLab",
	"gitea":  "Gitea / Forgejo",
}

// NormalizePATBaseURL 驗證並正規化使用者輸入的 Git 平台網址。
// 規則：只接受 http/https、必須有 host、不得夾帶帳密／query／fragment（避免 token 洩漏到網址中）。
func NormalizePATBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrInvalidPATBaseURL
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", ErrInvalidPATBaseURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidPATBaseURL
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrInvalidPATBaseURL
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

// PATProviderID 依平台類型與網址產生穩定的 provider_id，讓「同一平台的同一個遠端使用者」
// 重複連線時更新同一筆資料，而不是長出多筆連線。
func PATProviderID(providerType, baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return PATProviderIDPrefix + strings.ToLower(strings.TrimSpace(providerType))
	}
	id := PATProviderIDPrefix + strings.ToLower(strings.TrimSpace(providerType)) + "/" + strings.ToLower(u.Host)
	if p := strings.Trim(u.Path, "/"); p != "" {
		id += "/" + p
	}
	return id
}

// IsPATProviderID 判斷 provider_id 是否代表本機 PAT 直連。
func IsPATProviderID(providerID string) bool {
	return strings.HasPrefix(strings.TrimSpace(providerID), PATProviderIDPrefix)
}

// NewPATProvider 以「平台類型 + 網址」直接建構 provider。
// 與 OAuth provider 共用同一套 API 實作，只是不需要 client_id / client_secret，
// 且不套用 allow 白名單（使用者本人提供的 token 即是授權來源）。
func NewPATProvider(providerType, baseURL string) (Provider, error) {
	ptype := strings.ToLower(strings.TrimSpace(providerType))
	if _, ok := PATProviderTypes[ptype]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedPATProvider, providerType)
	}
	normalized, err := NormalizePATBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return NewProvider(config.OAuthProviderConfig{
		ID:      PATProviderID(ptype, normalized),
		Type:    ptype,
		Name:    PATProviderTypes[ptype],
		BaseURL: normalized,
		Allow:   config.AllowRule{Any: true},
	})
}
