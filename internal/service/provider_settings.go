package service

import (
	"errors"
	"fmt"
	"strings"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
)

var (
	ErrProviderSettingsUnavailable = errors.New("OAuth provider 設定服務不可用（需設定 WEBNOTE_TOKEN_KEY）")
	ErrProviderSecretRequired      = errors.New("新增 provider 時必須提供 client_secret")
	ErrProviderIDImmutable         = errors.New("provider id 建立後不可變更")
)

// ProviderSettingsService 管理 DB 中的 OAuth Provider 設定，並熱更新 Registry。
type ProviderSettingsService struct {
	cfg             config.Config
	appDB           *appdb.DB
	cipher          *crypto.TokenCipher
	registry        *gitprovider.Registry
	publicBaseURLFn func() string
}

func NewProviderSettingsService(
	cfg config.Config,
	db *appdb.DB,
	cipher *crypto.TokenCipher,
	registry *gitprovider.Registry,
) *ProviderSettingsService {
	return &ProviderSettingsService{
		cfg:      cfg,
		appDB:    db,
		cipher:   cipher,
		registry: registry,
		publicBaseURLFn: func() string {
			return strings.TrimRight(strings.TrimSpace(cfg.Auth.PublicBaseURL), "/")
		},
	}
}

// SetPublicBaseURLFunc 注入可熱更新的 public base URL 讀取函式（通常來自 AuthService）。
func (s *ProviderSettingsService) SetPublicBaseURLFunc(fn func() string) {
	if s == nil {
		return
	}
	s.publicBaseURLFn = fn
}

func (s *ProviderSettingsService) Available() bool {
	return s != nil && s.appDB != nil && s.cipher != nil && s.registry != nil
}

// BootstrapFromYAMLIfEmpty 首次啟動：DB 尚無 provider 時，從 yaml providers 匯入（secret 加密）。
func (s *ProviderSettingsService) BootstrapFromYAMLIfEmpty(yamlProviders []config.OAuthProviderConfig) (imported int, err error) {
	if !s.Available() {
		if len(yamlProviders) == 0 {
			return 0, nil
		}
		return 0, ErrProviderSettingsUnavailable
	}
	count, err := s.appDB.CountOAuthProviderSettings()
	if err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, nil
	}
	for i, p := range yamlProviders {
		cp := p
		if err := config.NormalizeAndValidateProvider(&cp, true); err != nil {
			return imported, err
		}
		enc, err := s.cipher.Encrypt(cp.ClientSecret)
		if err != nil {
			return imported, err
		}
		row := appdb.OAuthProviderSetting{
			ID:              cp.ID,
			Type:            cp.Type,
			Name:            cp.Name,
			BaseURL:         cp.BaseURL,
			InternalURL:     cp.InternalURL,
			ClientID:        cp.ClientID,
			EncClientSecret: enc,
			CAFile:          cp.CAFile,
			Scopes:          cp.Scopes,
			AllowAny:        cp.Allow.Any,
			AllowUsers:      cp.Allow.Users,
			Enabled:         true,
			SortOrder:       i,
		}
		if err := s.appDB.UpsertOAuthProviderSetting(row); err != nil {
			return imported, fmt.Errorf("import provider %q: %w", cp.ID, err)
		}
		imported++
	}
	return imported, nil
}

// ReloadRegistry 從 DB 載入 enabled providers 並 Replace Registry。
func (s *ProviderSettingsService) ReloadRegistry() error {
	if s == nil || s.registry == nil {
		return nil
	}
	if s.appDB == nil || s.cipher == nil {
		return s.registry.Replace(nil)
	}
	rows, err := s.appDB.ListOAuthProviderSettings(false)
	if err != nil {
		return err
	}
	cfgs := make([]config.OAuthProviderConfig, 0, len(rows))
	for _, row := range rows {
		cfg, err := s.rowToRuntimeConfig(row)
		if err != nil {
			return err
		}
		cfgs = append(cfgs, cfg)
	}
	return s.registry.Replace(cfgs)
}

func (s *ProviderSettingsService) ListAdmin(includeDisabled bool) ([]model.AdminOAuthProvider, error) {
	if !s.Available() {
		return nil, ErrProviderSettingsUnavailable
	}
	rows, err := s.appDB.ListOAuthProviderSettings(includeDisabled)
	if err != nil {
		return nil, err
	}
	out := make([]model.AdminOAuthProvider, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.toAdminDTO(row))
	}
	return out, nil
}

func (s *ProviderSettingsService) GetAdmin(id string) (model.AdminOAuthProvider, error) {
	if !s.Available() {
		return model.AdminOAuthProvider{}, ErrProviderSettingsUnavailable
	}
	row, err := s.appDB.GetOAuthProviderSetting(id)
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}
	return s.toAdminDTO(row), nil
}

func (s *ProviderSettingsService) Create(req model.AdminOAuthProviderUpsertRequest) (model.AdminOAuthProvider, error) {
	if !s.Available() {
		return model.AdminOAuthProvider{}, ErrProviderSettingsUnavailable
	}
	cfg := upsertReqToConfig(req)
	if err := config.NormalizeAndValidateProvider(&cfg, true); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	if strings.TrimSpace(req.ClientSecret) == "" {
		return model.AdminOAuthProvider{}, ErrProviderSecretRequired
	}

	if existing, err := s.appDB.GetOAuthProviderSettingIncludingDeleted(cfg.ID); err == nil && existing.DeletedAt == "" {
		return model.AdminOAuthProvider{}, fmt.Errorf("provider id %q 已存在", cfg.ID)
	} else if err != nil && !errors.Is(err, appdb.ErrNotFound) {
		return model.AdminOAuthProvider{}, err
	}

	enc, err := s.cipher.Encrypt(cfg.ClientSecret)
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}
	sortOrder, err := s.appDB.NextOAuthProviderSortOrder()
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	row := appdb.OAuthProviderSetting{
		ID:              cfg.ID,
		Type:            cfg.Type,
		Name:            cfg.Name,
		BaseURL:         cfg.BaseURL,
		InternalURL:     cfg.InternalURL,
		ClientID:        cfg.ClientID,
		EncClientSecret: enc,
		CAFile:          cfg.CAFile,
		Scopes:          cfg.Scopes,
		AllowAny:        cfg.Allow.Any,
		AllowUsers:      cfg.Allow.Users,
		Enabled:         enabled,
		SortOrder:       sortOrder,
	}
	if err := s.appDB.UpsertOAuthProviderSetting(row); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	if err := s.ReloadRegistry(); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	return s.GetAdmin(cfg.ID)
}

func (s *ProviderSettingsService) Update(id string, req model.AdminOAuthProviderUpsertRequest) (model.AdminOAuthProvider, error) {
	if !s.Available() {
		return model.AdminOAuthProvider{}, ErrProviderSettingsUnavailable
	}
	id = strings.TrimSpace(id)
	if req.ID != "" && !strings.EqualFold(strings.TrimSpace(req.ID), id) {
		return model.AdminOAuthProvider{}, ErrProviderIDImmutable
	}
	existing, err := s.appDB.GetOAuthProviderSetting(id)
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}

	cfg := upsertReqToConfig(req)
	cfg.ID = existing.ID
	// 表單未送（空字串）＝保留原進階欄，避免編輯時誤清空
	if strings.TrimSpace(req.CAFile) == "" {
		cfg.CAFile = existing.CAFile
	}
	if strings.TrimSpace(req.Scopes) == "" {
		cfg.Scopes = existing.Scopes
	}
	requireSecret := strings.TrimSpace(req.ClientSecret) != ""
	if err := config.NormalizeAndValidateProvider(&cfg, requireSecret); err != nil {
		return model.AdminOAuthProvider{}, err
	}

	encSecret := existing.EncClientSecret
	if requireSecret {
		encSecret, err = s.cipher.Encrypt(cfg.ClientSecret)
		if err != nil {
			return model.AdminOAuthProvider{}, err
		}
	}

	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	row := appdb.OAuthProviderSetting{
		ID:              existing.ID,
		Type:            cfg.Type,
		Name:            cfg.Name,
		BaseURL:         cfg.BaseURL,
		InternalURL:     cfg.InternalURL,
		ClientID:        cfg.ClientID,
		EncClientSecret: encSecret,
		CAFile:          cfg.CAFile,
		Scopes:          cfg.Scopes,
		AllowAny:        cfg.Allow.Any,
		AllowUsers:      cfg.Allow.Users,
		Enabled:         enabled,
		SortOrder:       existing.SortOrder,
		CreatedAt:       existing.CreatedAt,
	}
	if err := s.appDB.UpdateOAuthProviderSetting(row); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	if err := s.ReloadRegistry(); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	return s.GetAdmin(existing.ID)
}

func (s *ProviderSettingsService) Patch(id string, req model.AdminOAuthProviderPatchRequest) (model.AdminOAuthProvider, error) {
	if !s.Available() {
		return model.AdminOAuthProvider{}, ErrProviderSettingsUnavailable
	}
	existing, err := s.appDB.GetOAuthProviderSetting(id)
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}

	secret, err := s.cipher.Decrypt(existing.EncClientSecret)
	if err != nil {
		return model.AdminOAuthProvider{}, err
	}
	cfg := config.OAuthProviderConfig{
		ID:           existing.ID,
		Type:         existing.Type,
		Name:         existing.Name,
		BaseURL:      existing.BaseURL,
		InternalURL:  existing.InternalURL,
		ClientID:     existing.ClientID,
		ClientSecret: secret,
		CAFile:       existing.CAFile,
		Scopes:       existing.Scopes,
		Allow: config.AllowRule{
			Any:   existing.AllowAny,
			Users: append([]string(nil), existing.AllowUsers...),
		},
	}
	if req.Allow != nil {
		cfg.Allow = allowDTOToRule(*req.Allow)
	}
	if err := config.NormalizeAndValidateProvider(&cfg, true); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	row := existing
	row.AllowAny = cfg.Allow.Any
	row.AllowUsers = cfg.Allow.Users
	row.Enabled = enabled
	if err := s.appDB.UpdateOAuthProviderSetting(row); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	if err := s.ReloadRegistry(); err != nil {
		return model.AdminOAuthProvider{}, err
	}
	return s.GetAdmin(existing.ID)
}

func (s *ProviderSettingsService) Delete(id string) error {
	if !s.Available() {
		return ErrProviderSettingsUnavailable
	}
	if err := s.appDB.SoftDeleteOAuthProviderSetting(id); err != nil {
		return err
	}
	return s.ReloadRegistry()
}

func (s *ProviderSettingsService) rowToRuntimeConfig(row appdb.OAuthProviderSetting) (config.OAuthProviderConfig, error) {
	secret, err := s.cipher.Decrypt(row.EncClientSecret)
	if err != nil {
		return config.OAuthProviderConfig{}, fmt.Errorf("decrypt provider %q secret: %w", row.ID, err)
	}
	cfg := config.OAuthProviderConfig{
		ID:           row.ID,
		Type:         row.Type,
		Name:         row.Name,
		BaseURL:      row.BaseURL,
		InternalURL:  row.InternalURL,
		ClientID:     row.ClientID,
		ClientSecret: secret,
		CAFile:       row.CAFile,
		Scopes:       row.Scopes,
		Allow: config.AllowRule{
			Any:   row.AllowAny,
			Users: append([]string(nil), row.AllowUsers...),
		},
	}
	if err := config.NormalizeAndValidateProvider(&cfg, true); err != nil {
		return config.OAuthProviderConfig{}, err
	}
	return cfg, nil
}

func (s *ProviderSettingsService) resolvePublicBaseURL() string {
	if s != nil && s.publicBaseURLFn != nil {
		return strings.TrimRight(strings.TrimSpace(s.publicBaseURLFn()), "/")
	}
	return strings.TrimRight(strings.TrimSpace(s.cfg.Auth.PublicBaseURL), "/")
}

func (s *ProviderSettingsService) toAdminDTO(row appdb.OAuthProviderSetting) model.AdminOAuthProvider {
	callback := ""
	if base := s.resolvePublicBaseURL(); base != "" {
		callback = fmt.Sprintf("%s/api/v1/auth/oauth/%s/callback", base, row.ID)
	}
	return model.AdminOAuthProvider{
		ID:             row.ID,
		Type:           row.Type,
		Name:           row.Name,
		BaseURL:        row.BaseURL,
		InternalURL:    row.InternalURL,
		ClientID:       row.ClientID,
		HasClientSecret: strings.TrimSpace(row.EncClientSecret) != "",
		CAFile:         row.CAFile,
		Scopes:         row.Scopes,
		Allow: model.AdminAllowRuleDTO{
			Any:   row.AllowAny,
			Users: append([]string(nil), row.AllowUsers...),
		},
		Enabled:     row.Enabled,
		CallbackURL: callback,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
	}
}

func upsertReqToConfig(req model.AdminOAuthProviderUpsertRequest) config.OAuthProviderConfig {
	return config.OAuthProviderConfig{
		ID:           req.ID,
		Type:         req.Type,
		Name:         req.Name,
		BaseURL:      req.BaseURL,
		InternalURL:  req.InternalURL,
		ClientID:     req.ClientID,
		ClientSecret: req.ClientSecret,
		CAFile:       req.CAFile,
		Scopes:       req.Scopes,
		Allow:        allowDTOToRule(req.Allow),
	}
}

func allowDTOToRule(dto model.AdminAllowRuleDTO) config.AllowRule {
	if dto.Any {
		return config.AllowRule{Any: true}
	}
	return config.AllowRule{Users: append([]string(nil), dto.Users...)}
}
