package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Server      ServerConfig      `mapstructure:"server"`
	Vault       VaultConfig       `mapstructure:"vault"`
	Index       IndexConfig       `mapstructure:"index"`
	App         AppConfig         `mapstructure:"app"`
	Workspace   WorkspaceConfig   `mapstructure:"workspace"`
	Auth        AuthConfig        `mapstructure:"auth"`
	PrivateZone PrivateZoneConfig `mapstructure:"private_zone"`
	OnlyOffice  OnlyOfficeConfig  `mapstructure:"onlyoffice"`
}

type AppConfig struct {
	DBPath string `mapstructure:"db_path"`
}

type WorkspaceConfig struct {
	RootDir             string `mapstructure:"root_dir"`
	IdleTTLMinutes      int    `mapstructure:"idle_ttl_minutes"`
	AllowPublicRepos    bool   `mapstructure:"allow_public_repos"`
	MaxRepoSizeMB       int    `mapstructure:"max_repo_size_mb"`
	MaxUserDiskMB       int    `mapstructure:"max_user_disk_mb"`
	GitTimeoutSeconds   int    `mapstructure:"git_timeout_seconds"`
	MaxConcurrentClones int    `mapstructure:"max_concurrent_clones"`
}

// OnlyOfficeConfig 設定 ONLYOFFICE Document Server（Office 文件線上編輯）。
type OnlyOfficeConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// PublicURL 瀏覽器連到 Document Server 的位址（載入編輯器 JS 用）
	PublicURL string `mapstructure:"public_url"`
	// InternalURL 後端連到 Document Server 的位址（讀取回存檔案用）
	InternalURL string `mapstructure:"internal_url"`
	// BackendURL Document Server 連回本後端的位址（下載文件與 callback 用）
	BackendURL string `mapstructure:"backend_url"`
	// JWTSecret 必須與 Document Server 的 JWT_SECRET 相同
	JWTSecret string `mapstructure:"jwt_secret"`
}

type ServerConfig struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

type VaultConfig struct {
	Path       string   `mapstructure:"path"`
	IgnoreDirs []string `mapstructure:"ignore_dirs"`
}

type IndexConfig struct {
	DBPath string `mapstructure:"db_path"`
}

type AuthConfig struct {
	Enabled              bool                  `mapstructure:"enabled"`
	PasswordLoginEnabled *bool                 `mapstructure:"password_login_enabled"`
	Username             string                `mapstructure:"username"`
	Password             string                `mapstructure:"password"`
	JWTSecret            string                `mapstructure:"jwt_secret"`
	TokenTTLHours        int                   `mapstructure:"token_ttl_hours"`
	PublicBaseURL        string                `mapstructure:"public_base_url"`
	// ServiceURL 為桌面／行動端「一鍵 OAuth」預設連線的 GitNoteA 服務網址；
	// 未設定時使用 DefaultServiceURL，開發或自架可用環境變數 WEBNOTE_SERVICE_URL 覆寫。
	ServiceURL         string                `mapstructure:"service_url"`
	TokenEncryptionKey string                `mapstructure:"token_encryption_key"`
	// Admins 額外管理員 bootstrap（本機帳號名稱或 OAuth login／remote_user_id）；固定本機帳 admin 永遠是管理員。
	Admins    []string              `mapstructure:"admins"`
	Providers []OAuthProviderConfig `mapstructure:"providers"`
}

// BootstrapAdminUsername / BootstrapAdminPassword 為固定的第一個本機管理員帳密（密碼登入）。
const (
	BootstrapAdminUsername = "admin"
	BootstrapAdminPassword = "admin"
)

// DefaultServiceURL 為桌面／行動端「一鍵 OAuth」內建的 GitNoteA 服務網址。
// 使用者不需在 UI 設定；開發或自架部署可用 WEBNOTE_SERVICE_URL 覆寫。
const DefaultServiceURL = "https://note.minortool.com"

func (a AuthConfig) IsPasswordLoginEnabled() bool {
	return a.PasswordLoginEnabled == nil || *a.PasswordLoginEnabled
}

type OAuthProviderConfig struct {
	ID           string    `mapstructure:"id"`
	Type         string    `mapstructure:"type"` // github | gitlab | gitea
	Name         string    `mapstructure:"name"`
	BaseURL      string    `mapstructure:"base_url"`
	InternalURL  string    `mapstructure:"internal_url"`
	ClientID     string    `mapstructure:"client_id"`
	ClientSecret string    `mapstructure:"client_secret"`
	CAFile       string    `mapstructure:"ca_file"`
	Scopes       string    `mapstructure:"scopes"`
	Allow        AllowRule `mapstructure:"allow"`
}

// AllowRule 支援 YAML 的 `allow: any` 或 `allow: { users: ["alice"] }`。
type AllowRule struct {
	Any   bool     `mapstructure:"any" yaml:"any"`
	Users []string `mapstructure:"users" yaml:"users"`
}

func (a *AllowRule) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		if strings.EqualFold(strings.TrimSpace(value.Value), "any") {
			a.Any = true
			a.Users = nil
			return nil
		}
		return fmt.Errorf("invalid allow value %q: expected \"any\" or { users: [...] }", value.Value)
	}
	type rawAllow struct {
		Any   bool     `yaml:"any"`
		Users []string `yaml:"users"`
	}
	var raw rawAllow
	if err := value.Decode(&raw); err != nil {
		return err
	}
	a.Any = raw.Any
	a.Users = raw.Users
	return nil
}

func (a AllowRule) IsAllowed(login, remoteUserID string) bool {
	if a.Any {
		return true
	}
	for _, u := range a.Users {
		trimmed := strings.TrimSpace(u)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, login) || (remoteUserID != "" && trimmed == remoteUserID) {
			return true
		}
	}
	return false
}

type PrivateZoneConfig struct {
	Enabled      bool   `mapstructure:"enabled"`
	FolderPrefix string `mapstructure:"folder_prefix"`
	PIN          string `mapstructure:"pin"`
	TTLMinutes   int    `mapstructure:"ttl_minutes"`
}

func (c Config) HasOAuthProviders() bool {
	return len(c.Auth.Providers) > 0
}

func Load() (*Config, error) {
	return loadWithPath("")
}

// LoadFromFile 從指定 YAML 路徑載入設定（主要供測試使用）。
func LoadFromFile(path string) (*Config, error) {
	return loadWithPath(path)
}

func loadWithPath(explicitFile string) (*Config, error) {
	v := viper.New()

	v.SetDefault("server.host", "0.0.0.0")
	v.SetDefault("server.port", 8080)
	v.SetDefault("vault.path", "C:/projs/my/houzin.note")
	v.SetDefault("vault.ignore_dirs", []string{".obsidian", ".git", ".cursor", ".trash", "node_modules", "attachments"})
	v.SetDefault("index.db_path", "./data/index.db")

	v.SetDefault("app.db_path", "./data/app.db")
	v.SetDefault("workspace.root_dir", "./data/users")
	v.SetDefault("workspace.idle_ttl_minutes", 30)
	v.SetDefault("workspace.allow_public_repos", false)
	v.SetDefault("workspace.max_repo_size_mb", 500)
	v.SetDefault("workspace.max_user_disk_mb", 1024)
	v.SetDefault("workspace.git_timeout_seconds", 120)
	v.SetDefault("workspace.max_concurrent_clones", 2)

	v.SetDefault("auth.enabled", true)
	v.SetDefault("auth.password_login_enabled", true)
	v.SetDefault("auth.username", "houzin")
	v.SetDefault("auth.password", "houzin123")
	v.SetDefault("auth.jwt_secret", "houzin-webnote-default-jwt-secret-key")
	v.SetDefault("auth.token_ttl_hours", 168)
	v.SetDefault("auth.public_base_url", "")
	v.SetDefault("auth.token_encryption_key", "")

	// 私密區功能目前停用（程式碼保留）；私密筆記權限由 Git 服務端設定，設為 true 可重新啟用
	v.SetDefault("private_zone.enabled", false)
	v.SetDefault("private_zone.folder_prefix", "_private")
	v.SetDefault("private_zone.pin", "888888")
	v.SetDefault("private_zone.ttl_minutes", 15)

	v.SetDefault("onlyoffice.enabled", false)
	v.SetDefault("onlyoffice.public_url", "http://localhost:8082")
	v.SetDefault("onlyoffice.internal_url", "http://localhost:8082")
	v.SetDefault("onlyoffice.backend_url", "http://localhost:8080")
	v.SetDefault("onlyoffice.jwt_secret", "")

	if explicitFile != "" {
		v.SetConfigFile(explicitFile)
		if err := v.ReadInConfig(); err != nil {
			return nil, err
		}
	} else {
		v.SetConfigName("config")
		v.SetConfigType("yaml")
		v.AddConfigPath(".")
		_ = v.ReadInConfig()
	}

	// 支援簡易 .env 載入
	loadDotEnvIfPresent(".env")

	v.SetEnvPrefix("WEBNOTE")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// 相容簡短環境變數名稱
	bindEnvAlias(v, "server.port", "WEBNOTE_SERVER_PORT")
	bindEnvAlias(v, "server.host", "WEBNOTE_SERVER_HOST")
	bindEnvAlias(v, "vault.path", "WEBNOTE_VAULT_PATH")
	bindEnvAlias(v, "index.db_path", "WEBNOTE_INDEX_DB_PATH")
	bindEnvAlias(v, "app.db_path", "WEBNOTE_APP_DB_PATH")
	bindEnvAlias(v, "workspace.root_dir", "WEBNOTE_WORKSPACE_ROOT_DIR")
	bindEnvAlias(v, "workspace.idle_ttl_minutes", "WEBNOTE_WORKSPACE_IDLE_TTL_MINUTES")
	bindEnvAlias(v, "workspace.allow_public_repos", "WEBNOTE_ALLOW_PUBLIC_REPOS")
	bindEnvAlias(v, "workspace.max_repo_size_mb", "WEBNOTE_MAX_REPO_SIZE_MB")
	bindEnvAlias(v, "workspace.max_user_disk_mb", "WEBNOTE_MAX_USER_DISK_MB")
	bindEnvAlias(v, "workspace.git_timeout_seconds", "WEBNOTE_WORKSPACE_GIT_TIMEOUT_SECONDS")
	bindEnvAlias(v, "workspace.max_concurrent_clones", "WEBNOTE_WORKSPACE_MAX_CONCURRENT_CLONES")

	bindEnvAlias(v, "auth.enabled", "WEBNOTE_AUTH_ENABLED")
	bindEnvAlias(v, "auth.password_login_enabled", "WEBNOTE_AUTH_PASSWORD_LOGIN_ENABLED")
	bindEnvAlias(v, "auth.username", "WEBNOTE_AUTH_USERNAME")
	bindEnvAlias(v, "auth.password", "WEBNOTE_AUTH_PASSWORD")
	bindEnvAlias(v, "auth.jwt_secret", "WEBNOTE_AUTH_JWT_SECRET")
	bindEnvAlias(v, "auth.token_ttl_hours", "WEBNOTE_AUTH_TOKEN_TTL_HOURS")
	bindEnvAlias(v, "auth.public_base_url", "WEBNOTE_AUTH_PUBLIC_BASE_URL")
	bindEnvAlias(v, "auth.service_url", "WEBNOTE_SERVICE_URL")
	bindEnvAlias(v, "auth.token_encryption_key", "WEBNOTE_TOKEN_KEY")
	bindEnvAlias(v, "auth.token_encryption_key", "WEBNOTE_AUTH_TOKEN_ENCRYPTION_KEY")

	bindEnvAlias(v, "private_zone.pin", "WEBNOTE_PRIVATE_PIN")
	bindEnvAlias(v, "private_zone.ttl_minutes", "WEBNOTE_PRIVATE_TTL_MINUTES")

	var cfg Config
	decodeHook := mapstructure.ComposeDecodeHookFunc(
		allowRuleDecodeHook(),
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.StringToSliceHookFunc(","),
	)
	if err := v.Unmarshal(&cfg, viper.DecodeHook(decodeHook)); err != nil {
		return nil, err
	}

	if err := normalizeAndValidate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

var braceEnvPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandBraceEnv 僅展開 `${VAR}` 語法，保留 bcrypt 雜湊中的 `$2a$...`。
func expandBraceEnv(s string) string {
	return braceEnvPattern.ReplaceAllStringFunc(s, func(match string) string {
		sub := braceEnvPattern.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		if val, ok := os.LookupEnv(sub[1]); ok {
			return val
		}
		return ""
	})
}

func allowRuleDecodeHook() mapstructure.DecodeHookFuncType {
	allowType := reflect.TypeOf(AllowRule{})
	return func(from reflect.Type, to reflect.Type, data any) (any, error) {
		if to != allowType {
			return data, nil
		}
		switch val := data.(type) {
		case string:
			if strings.EqualFold(strings.TrimSpace(val), "any") {
				return AllowRule{Any: true}, nil
			}
			return nil, fmt.Errorf("invalid allow string %q: only \"any\" is allowed", val)
		case map[string]any:
			rule := AllowRule{}
			if anyVal, ok := val["any"]; ok {
				if b, ok := anyVal.(bool); ok {
					rule.Any = b
				}
			}
			if usersVal, ok := val["users"]; ok && usersVal != nil {
				switch list := usersVal.(type) {
				case []string:
					rule.Users = append(rule.Users, list...)
				case []any:
					for _, item := range list {
						if s, ok := item.(string); ok {
							rule.Users = append(rule.Users, s)
						}
					}
				}
			}
			return rule, nil
		default:
			return data, nil
		}
	}
}

var validProviderIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func normalizeAndValidate(cfg *Config) error {
	cfg.Vault.Path = filepath.Clean(expandBraceEnv(cfg.Vault.Path))
	cfg.Index.DBPath = filepath.Clean(expandBraceEnv(cfg.Index.DBPath))
	cfg.App.DBPath = filepath.Clean(expandBraceEnv(cfg.App.DBPath))
	cfg.Workspace.RootDir = filepath.Clean(expandBraceEnv(cfg.Workspace.RootDir))

	cfg.Auth.Username = expandBraceEnv(cfg.Auth.Username)
	cfg.Auth.Password = expandBraceEnv(cfg.Auth.Password)
	cfg.Auth.JWTSecret = expandBraceEnv(cfg.Auth.JWTSecret)
	cfg.Auth.PublicBaseURL = strings.TrimRight(strings.TrimSpace(expandBraceEnv(cfg.Auth.PublicBaseURL)), "/")
	cfg.Auth.ServiceURL = strings.TrimRight(strings.TrimSpace(expandBraceEnv(cfg.Auth.ServiceURL)), "/")
	if cfg.Auth.ServiceURL == "" {
		cfg.Auth.ServiceURL = DefaultServiceURL
	}
	cfg.Auth.TokenEncryptionKey = strings.TrimSpace(expandBraceEnv(cfg.Auth.TokenEncryptionKey))
	cfg.PrivateZone.PIN = expandBraceEnv(cfg.PrivateZone.PIN)
	cfg.OnlyOffice.JWTSecret = expandBraceEnv(cfg.OnlyOffice.JWTSecret)

	if cfg.Workspace.IdleTTLMinutes <= 0 {
		cfg.Workspace.IdleTTLMinutes = 30
	}
	if cfg.Workspace.MaxRepoSizeMB <= 0 {
		cfg.Workspace.MaxRepoSizeMB = 500
	}
	if cfg.Workspace.MaxUserDiskMB <= 0 {
		cfg.Workspace.MaxUserDiskMB = 1024
	}
	if cfg.Workspace.GitTimeoutSeconds <= 0 {
		cfg.Workspace.GitTimeoutSeconds = 120
	}
	if cfg.Workspace.MaxConcurrentClones <= 0 {
		cfg.Workspace.MaxConcurrentClones = 2
	}

	for i := range cfg.Auth.Admins {
		cfg.Auth.Admins[i] = strings.TrimSpace(expandBraceEnv(cfg.Auth.Admins[i]))
	}
	cfg.Auth.Admins = nonEmptyTrimmed(cfg.Auth.Admins)

	seenIDs := make(map[string]struct{}, len(cfg.Auth.Providers))
	for i := range cfg.Auth.Providers {
		p := &cfg.Auth.Providers[i]
		if err := NormalizeAndValidateProvider(p, true); err != nil {
			return err
		}
		idKey := strings.ToLower(p.ID)
		if _, dup := seenIDs[idKey]; dup {
			return fmt.Errorf("duplicate oauth provider id %q", p.ID)
		}
		seenIDs[idKey] = struct{}{}
	}

	if len(cfg.Auth.Providers) > 0 {
		if cfg.Auth.TokenEncryptionKey == "" {
			return fmt.Errorf("auth.token_encryption_key (WEBNOTE_TOKEN_KEY) is required when oauth providers are configured")
		}
	}
	return nil
}

// NormalizeAndValidateProvider 正規化並驗證單一 OAuth provider 設定。
// requireSecret=false 時允許 client_secret 為空（編輯時保留原密鑰）。
func NormalizeAndValidateProvider(p *OAuthProviderConfig, requireSecret bool) error {
	if p == nil {
		return fmt.Errorf("oauth provider is nil")
	}
	p.ID = strings.TrimSpace(expandBraceEnv(p.ID))
	p.Type = strings.ToLower(strings.TrimSpace(expandBraceEnv(p.Type)))
	p.Name = strings.TrimSpace(expandBraceEnv(p.Name))
	p.BaseURL = strings.TrimRight(strings.TrimSpace(expandBraceEnv(p.BaseURL)), "/")
	p.InternalURL = strings.TrimRight(strings.TrimSpace(expandBraceEnv(p.InternalURL)), "/")
	p.ClientID = strings.TrimSpace(expandBraceEnv(p.ClientID))
	p.ClientSecret = strings.TrimSpace(expandBraceEnv(p.ClientSecret))
	p.CAFile = strings.TrimSpace(expandBraceEnv(p.CAFile))
	p.Scopes = strings.TrimSpace(expandBraceEnv(p.Scopes))
	p.Allow.Users = nonEmptyTrimmed(p.Allow.Users)

	if !validProviderIDPattern.MatchString(p.ID) {
		return fmt.Errorf("invalid oauth provider id %q", p.ID)
	}

	switch p.Type {
	case "github":
		if p.BaseURL == "" {
			p.BaseURL = "https://github.com"
		}
		if p.Name == "" {
			p.Name = "GitHub"
		}
	case "gitlab":
		if p.BaseURL == "" {
			p.BaseURL = "https://gitlab.com"
		}
		if p.Name == "" {
			p.Name = "GitLab"
		}
	case "gitea":
		if p.BaseURL == "" {
			return fmt.Errorf("provider %q (gitea) requires base_url", p.ID)
		}
		if p.Name == "" {
			p.Name = "Gitea"
		}
	default:
		return fmt.Errorf("provider %q has unsupported type %q", p.ID, p.Type)
	}

	if err := validateHTTPURL("base_url", p.BaseURL); err != nil {
		return fmt.Errorf("provider %q: %w", p.ID, err)
	}
	if p.InternalURL != "" {
		if err := validateHTTPURL("internal_url", p.InternalURL); err != nil {
			return fmt.Errorf("provider %q: %w", p.ID, err)
		}
	}
	if p.ClientID == "" {
		return fmt.Errorf("provider %q requires client_id", p.ID)
	}
	if requireSecret && p.ClientSecret == "" {
		return fmt.Errorf("provider %q requires client_secret", p.ID)
	}

	// 預設允許 allow: any（含 github.com）；亦可非空 users 白名單
	if !p.Allow.Any && len(p.Allow.Users) == 0 {
		return fmt.Errorf("provider %q must configure allow: any or non-empty allow.users", p.ID)
	}
	return nil
}

// IsAdminIdentity 判斷給定本機帳號／OAuth login／remote_user_id 是否為管理員。
func (a AuthConfig) IsAdminIdentity(identities ...string) bool {
	for _, id := range identities {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, BootstrapAdminUsername) {
			return true
		}
		for _, admin := range a.Admins {
			if strings.EqualFold(admin, trimmed) {
				return true
			}
		}
	}
	return false
}

func validateHTTPURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid %s %q: must be http or https URL", field, raw)
	}
	return nil
}

func nonEmptyTrimmed(items []string) []string {
	var out []string
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func bindEnvAlias(v *viper.Viper, key, envName string) {
	if val, ok := os.LookupEnv(envName); ok && strings.TrimSpace(val) != "" {
		v.Set(key, val)
	}
}

func loadDotEnvIfPresent(filename string) {
	raw, err := os.ReadFile(filename)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.TrimSpace(parts[0])
		val := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, val)
		}
	}
}
