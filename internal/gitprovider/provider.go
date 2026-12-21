package gitprovider

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/houzin/webnote/internal/config"
)

const maxAPIResponseBytes = 10 << 20 // 10 MiB

var (
	ErrUnauthorized       = errors.New("遠端 Git 平台授權已失效或被撤銷")
	ErrForbidden          = errors.New("沒有操作此儲存庫的權限")
	ErrRepoNotFound       = errors.New("找不到指定的儲存庫")
	ErrRepoExists         = errors.New("儲存庫名稱已存在")
	ErrRefreshUnsupported = errors.New("此 Git 平台不支援刷新 Token，請重新授權登入")
	ErrInvalidRepoName    = errors.New("不合法的儲存庫名稱")
	ErrProviderFailed     = errors.New("遠端 Git 平台 API 請求失敗")
)

type OAuthToken struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // Unix seconds, 0 means unknown/no expiration
}

type RemoteUser struct {
	RemoteID    string
	Login       string
	DisplayName string
	Email       string
	Avatar      string
}

// 儲存庫可見性（以最保守的方式正規化各平台差異）。
const (
	VisibilityPublic   = "public"   // 任何人可見（含匿名）
	VisibilityInternal = "internal" // 組織內部：所有已登入該平台的使用者皆可見（Gitea limited/internal、GitLab internal、GitHub Enterprise internal）
	VisibilityPrivate  = "private"  // 僅被授權的成員可見
)

type RemoteRepo struct {
	ID       string
	FullName string
	Name     string
	// Private 只在儲存庫「確實為 private」時為 true；internal 與 public 皆為 false（維持既有語意，不破壞舊程式碼與測試）。
	Private bool
	// Visibility 為明確的可見性：public | internal | private。空字串時以 Private 推導（見 EffectiveVisibility）。
	Visibility    string
	CloneURL      string
	DefaultBranch string
	SizeKB        int64
	UpdatedAt     string
	Description   string
	CanPush       bool
}

// RemoteBranch 表示遠端儲存庫的一個分支（IsDefault 為 platform 標記的預設分支）。
type RemoteBranch struct {
	Name      string
	IsDefault bool
}

// EffectiveVisibility 回傳明確的可見性；若 provider 未填 Visibility，則依 Private 推導為 private / public。
func (r RemoteRepo) EffectiveVisibility() string {
	switch r.Visibility {
	case VisibilityPublic, VisibilityInternal, VisibilityPrivate:
		return r.Visibility
	}
	if r.Private {
		return VisibilityPrivate
	}
	return VisibilityPublic
}

// IsExposed 表示儲存庫內容可被「非授權成員」看到（public 或 internal）。
// 此類儲存庫放入 _private 私密區有外洩風險，需受 allow_public_repos 限制。
func (r RemoteRepo) IsExposed() bool {
	return r.EffectiveVisibility() != VisibilityPrivate
}

// normalizeVisibility 將 (private, internal) 或平台 visibility 字串轉成統一的三態。
func normalizeVisibility(private, internal bool, visibility string) string {
	switch strings.ToLower(strings.TrimSpace(visibility)) {
	case "private":
		return VisibilityPrivate
	case "internal", "limited":
		return VisibilityInternal
	case "public":
		if !private && !internal {
			return VisibilityPublic
		}
	}
	// Gitea / GitHub 的 private 與 internal 為獨立布爾欄位；private 優先（最保守）
	if private {
		return VisibilityPrivate
	}
	if internal {
		return VisibilityInternal
	}
	return VisibilityPublic
}

type CreateRepoRequest struct {
	Name        string
	Description string
}

type Provider interface {
	ID() string
	Type() string
	Name() string
	Host() string
	BaseURL() string
	InternalURL() string
	CAFile() string
	AllowRule() config.AllowRule
	AuthorizeURL(state, redirectURI string) string
	ExchangeCode(ctx context.Context, code, redirectURI string) (*OAuthToken, error)
	RefreshToken(ctx context.Context, refreshToken string) (*OAuthToken, error)
	GetUser(ctx context.Context, accessToken string) (*RemoteUser, error)
	ListWritableRepos(ctx context.Context, accessToken string) ([]RemoteRepo, error)
	GetRepo(ctx context.Context, accessToken, fullName string) (*RemoteRepo, error)
	// ListBranches 列出遠端儲存庫的分支；呼叫端據此讓使用者在 clone 前選分支。
	ListBranches(ctx context.Context, accessToken, fullName string) ([]RemoteBranch, error)
	CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (*RemoteRepo, error)
	GitAuthUsername(login string) string
	RewriteCloneURL(cloneURL string) string
	CommitAuthor(user RemoteUser) (name, email string)
}

type Registry struct {
	mu        sync.RWMutex
	order     []string
	providers map[string]Provider
}

func NewRegistry(cfgs []config.OAuthProviderConfig) (*Registry, error) {
	reg := &Registry{
		providers: make(map[string]Provider, len(cfgs)),
	}
	if err := reg.Replace(cfgs); err != nil {
		return nil, err
	}
	return reg, nil
}

// Replace 以新的 provider 清單熱更新整個 Registry（單實例假設；改完立刻生效）。
func (r *Registry) Replace(cfgs []config.OAuthProviderConfig) error {
	if r == nil {
		return fmt.Errorf("registry is nil")
	}
	next := make(map[string]Provider, len(cfgs))
	order := make([]string, 0, len(cfgs))
	seen := make(map[string]struct{}, len(cfgs))
	for _, c := range cfgs {
		idKey := strings.ToLower(strings.TrimSpace(c.ID))
		if idKey == "" {
			return fmt.Errorf("oauth provider id is empty")
		}
		if _, dup := seen[idKey]; dup {
			return fmt.Errorf("duplicate oauth provider id %q", c.ID)
		}
		p, err := NewProvider(c)
		if err != nil {
			return err
		}
		seen[idKey] = struct{}{}
		order = append(order, c.ID)
		next[c.ID] = p
	}
	r.mu.Lock()
	r.order = order
	r.providers = next
	r.mu.Unlock()
	return nil
}

func (r *Registry) Get(id string) (Provider, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[id]
	return p, ok
}

func (r *Registry) List() []Provider {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Provider, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.providers[id])
	}
	return out
}

func NewProvider(cfg config.OAuthProviderConfig) (Provider, error) {
	client, err := buildHTTPClient(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("provider %q tls config: %w", cfg.ID, err)
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("provider %q invalid base_url: %w", cfg.ID, err)
	}
	base := baseProvider{
		cfg:    cfg,
		host:   u.Host,
		client: client,
	}
	switch strings.ToLower(cfg.Type) {
	case "github":
		return &githubProvider{baseProvider: base}, nil
	case "gitlab":
		return &gitlabProvider{baseProvider: base}, nil
	case "gitea":
		return &giteaProvider{baseProvider: base}, nil
	default:
		return nil, fmt.Errorf("unsupported provider type %q", cfg.Type)
	}
}

func buildHTTPClient(caFile string) (*http.Client, error) {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          20,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	if strings.TrimSpace(caFile) != "" {
		pemBytes, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file %q: %w", caFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("invalid PEM certificates in %q", caFile)
		}
		tr.TLSClientConfig = &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
	}, nil
}

type baseProvider struct {
	cfg    config.OAuthProviderConfig
	host   string
	client *http.Client
}

func (b *baseProvider) ID() string                  { return b.cfg.ID }
func (b *baseProvider) Type() string                { return b.cfg.Type }
func (b *baseProvider) Name() string                { return b.cfg.Name }
func (b *baseProvider) Host() string                { return b.host }
func (b *baseProvider) BaseURL() string             { return strings.TrimRight(b.cfg.BaseURL, "/") }
func (b *baseProvider) InternalURL() string         { return strings.TrimRight(b.cfg.InternalURL, "/") }
func (b *baseProvider) CAFile() string              { return b.cfg.CAFile }
func (b *baseProvider) AllowRule() config.AllowRule { return b.cfg.Allow }

func (b *baseProvider) backendBase() string {
	if b.cfg.InternalURL != "" {
		return strings.TrimRight(b.cfg.InternalURL, "/")
	}
	return strings.TrimRight(b.cfg.BaseURL, "/")
}

func (b *baseProvider) RewriteCloneURL(cloneURL string) string {
	if b.cfg.InternalURL == "" {
		return cloneURL
	}
	baseU, err1 := url.Parse(b.cfg.BaseURL)
	intU, err2 := url.Parse(b.cfg.InternalURL)
	cloneU, err3 := url.Parse(cloneURL)
	if err1 != nil || err2 != nil || err3 != nil {
		return cloneURL
	}
	if strings.EqualFold(cloneU.Host, baseU.Host) && strings.EqualFold(cloneU.Scheme, baseU.Scheme) {
		cloneU.Scheme = intU.Scheme
		cloneU.Host = intU.Host
		if basePath := strings.TrimRight(baseU.Path, "/"); basePath != "" && strings.HasPrefix(cloneU.Path, basePath) {
			intPath := strings.TrimRight(intU.Path, "/")
			cloneU.Path = intPath + strings.TrimPrefix(cloneU.Path, basePath)
		}
		return cloneU.String()
	}
	return cloneURL
}

func (b *baseProvider) doJSON(ctx context.Context, method, rawURL string, headers map[string]string, body io.Reader, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "Houzin-WebNote/1.0")
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProviderFailed, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProviderFailed, err)
	}
	if len(raw) > maxAPIResponseBytes {
		return nil, fmt.Errorf("%w: response too large", ErrProviderFailed)
	}

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		// 401 也常帶原因（例如 Gitea 的 "token is required"／GitHub 的 "Bad credentials"），
		// 別丟掉——沒有原文時才回裸哨兵。
		if msg := extractProviderErrMsg(raw); msg != "" {
			return resp.Header, fmt.Errorf("%w: %s", ErrUnauthorized, msg)
		}
		return resp.Header, ErrUnauthorized
	case http.StatusForbidden:
		return resp.Header, fmt.Errorf("%w: %s", ErrForbidden, extractProviderErrMsg(raw))
	case http.StatusNotFound:
		return resp.Header, ErrRepoNotFound
	case http.StatusConflict:
		return resp.Header, ErrRepoExists
	case http.StatusUnprocessableEntity:
		msg := extractProviderErrMsg(raw)
		if strings.Contains(strings.ToLower(msg), "exist") || strings.Contains(strings.ToLower(msg), "already") {
			return resp.Header, ErrRepoExists
		}
		return resp.Header, fmt.Errorf("%w (HTTP 422): %s", ErrProviderFailed, msg)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.Header, fmt.Errorf("%w (HTTP %d): %s", ErrProviderFailed, resp.StatusCode, extractProviderErrMsg(raw))
	}

	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.Header, fmt.Errorf("%w: decode response: %v", ErrProviderFailed, err)
		}
	}
	return resp.Header, nil
}

func extractProviderErrMsg(raw []byte) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"error_description", "message", "error"} {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

/*
providerErrSentinels 是對外錯誤的分類哨兵。平台原文用
`fmt.Errorf("%w: %s", sentinel, msg)` 接在後面，ProviderMessage 再剝回來。

注意 ErrProviderFailed 的格式是 `"%w (HTTP %d): %s"`，所以剝除時不能只認 ": "。
*/
var providerErrSentinels = []error{
	ErrUnauthorized,
	ErrForbidden,
	ErrRepoNotFound,
	ErrRepoExists,
	ErrProviderFailed,
	ErrInvalidRepoName,
}

/*
ProviderMessage 取出遠端平台回傳的原始訊息，供介面直接顯示。

為什麼要有這個：各家 API 的錯誤本文就是最精確的說明——
Gitea 回 `token does not have at least one of required scope(s): write:repository`、
GitLab 回 `insufficient_scope`、GitHub 回 `Resource not accessible by personal access token`。
以前 handler 把它整段換成「請改用具備建立權限的 Token（GitLab 需 api）」，
拿 Gitea 的人看到「GitLab」只會更困惑，也看不到真正的原因。

沒有可顯示的原文（裸哨兵）時回空字串，呼叫端自行決定要顯示什麼。
*/
func ProviderMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	for _, sentinel := range providerErrSentinels {
		base := sentinel.Error()
		if !strings.HasPrefix(msg, base) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimLeft(msg[len(base):], ": "))
		return rest
	}
	return msg
}

var validRepoSeg = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
var validRepoCreateName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidateRepoFullName 檢查遠端儲存庫完整路徑（例如 owner/repo 或 group/sub/repo）。
func ValidateRepoFullName(fullName string) error {
	cleaned := strings.TrimSpace(fullName)
	if cleaned == "" || strings.HasPrefix(cleaned, "/") || strings.HasSuffix(cleaned, "/") || strings.Contains(cleaned, "..") || strings.ContainsAny(cleaned, "\\:\x00 ") {
		return ErrInvalidRepoName
	}
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 {
		return ErrInvalidRepoName
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" || !validRepoSeg.MatchString(seg) {
			return ErrInvalidRepoName
		}
	}
	return nil
}

// ValidateNewRepoName 檢查新建儲存庫名稱。
func ValidateNewRepoName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." || !validRepoCreateName.MatchString(trimmed) {
		return ErrInvalidRepoName
	}
	return nil
}

func escapePathSegments(fullName string) string {
	parts := strings.Split(fullName, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// --- GitHub Provider ---

type githubProvider struct {
	baseProvider
}

func (g *githubProvider) apiBase() string {
	if g.cfg.InternalURL != "" {
		return strings.TrimRight(g.cfg.InternalURL, "/")
	}
	u, err := url.Parse(g.cfg.BaseURL)
	if err == nil {
		h := strings.ToLower(u.Hostname())
		if h == "github.com" || h == "www.github.com" {
			return "https://api.github.com"
		}
	}
	return strings.TrimRight(g.cfg.BaseURL, "/") + "/api/v3"
}

func (g *githubProvider) AuthorizeURL(state, redirectURI string) string {
	scope := g.cfg.Scopes
	if scope == "" {
		scope = "read:user repo"
	}
	q := url.Values{}
	q.Set("client_id", g.cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	q.Set("state", state)
	return g.BaseURL() + "/login/oauth/authorize?" + q.Encode()
}

func (g *githubProvider) ExchangeCode(ctx context.Context, code, redirectURI string) (*OAuthToken, error) {
	form := url.Values{}
	form.Set("client_id", g.cfg.ClientID)
	form.Set("client_secret", g.cfg.ClientSecret)
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)

	var res struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int64  `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_, err := g.doJSON(ctx, http.MethodPost, g.backendBase()+"/login/oauth/access_token", map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Accept":       "application/json",
	}, strings.NewReader(form.Encode()), &res)
	if err != nil {
		return nil, err
	}
	if res.Error != "" {
		msg := res.ErrorDescription
		if msg == "" {
			msg = res.Error
		}
		return nil, fmt.Errorf("%w: %s", ErrProviderFailed, msg)
	}
	if res.AccessToken == "" {
		return nil, fmt.Errorf("%w: missing access_token", ErrProviderFailed)
	}
	var exp int64
	if res.ExpiresIn > 0 {
		exp = time.Now().Unix() + res.ExpiresIn
	}
	return &OAuthToken{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		ExpiresAt:    exp,
	}, nil
}

func (g *githubProvider) RefreshToken(ctx context.Context, refreshToken string) (*OAuthToken, error) {
	return nil, ErrRefreshUnsupported
}

func (g *githubProvider) GetUser(ctx context.Context, accessToken string) (*RemoteUser, error) {
	var res struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Name      string `json:"name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}
	_, err := g.doJSON(ctx, http.MethodGet, g.apiBase()+"/user", map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/vnd.github+json",
	}, nil, &res)
	if err != nil {
		return nil, err
	}
	if res.ID <= 0 || res.Login == "" {
		return nil, fmt.Errorf("%w: invalid github user payload", ErrProviderFailed)
	}
	return &RemoteUser{
		RemoteID:    strconv.FormatInt(res.ID, 10),
		Login:       res.Login,
		DisplayName: res.Name,
		Email:       res.Email,
		Avatar:      res.AvatarURL,
	}, nil
}

type githubRepoPayload struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	Visibility    string `json:"visibility"` // GitHub Enterprise 可能為 public | private | internal
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Size          int64  `json:"size"` // KB
	UpdatedAt     string `json:"updated_at"`
	PushedAt      string `json:"pushed_at"`
	Description   string `json:"description"`
	Permissions   *struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func (g *githubProvider) mapRepo(r githubRepoPayload) RemoteRepo {
	canPush := true
	if r.Permissions != nil {
		canPush = r.Permissions.Push
	}
	branch := r.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	updated := r.PushedAt
	if updated == "" {
		updated = r.UpdatedAt
	}
	vis := normalizeVisibility(r.Private, false, r.Visibility)
	return RemoteRepo{
		ID:            strconv.FormatInt(r.ID, 10),
		FullName:      r.FullName,
		Name:          r.Name,
		Private:       vis == VisibilityPrivate,
		Visibility:    vis,
		CloneURL:      r.CloneURL,
		DefaultBranch: branch,
		SizeKB:        r.Size,
		UpdatedAt:     updated,
		Description:   r.Description,
		CanPush:       canPush,
	}
}

func (g *githubProvider) ListWritableRepos(ctx context.Context, accessToken string) ([]RemoteRepo, error) {
	var out []RemoteRepo
	nextURL := g.apiBase() + "/user/repos?affiliation=owner,collaborator&sort=pushed&per_page=100"
	for page := 0; page < 5 && nextURL != ""; page++ {
		var batch []githubRepoPayload
		hdr, err := g.doJSON(ctx, http.MethodGet, nextURL, map[string]string{
			"Authorization": "Bearer " + accessToken,
			"Accept":        "application/vnd.github+json",
		}, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, r := range batch {
			mapped := g.mapRepo(r)
			if mapped.CanPush {
				out = append(out, mapped)
			}
		}
		nextURL = parseNextLink(hdr.Get("Link"))
	}
	if out == nil {
		out = []RemoteRepo{}
	}
	return out, nil
}

func (g *githubProvider) GetRepo(ctx context.Context, accessToken, fullName string) (*RemoteRepo, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	var res githubRepoPayload
	_, err := g.doJSON(ctx, http.MethodGet, g.apiBase()+"/repos/"+escapePathSegments(fullName), map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/vnd.github+json",
	}, nil, &res)
	if err != nil {
		return nil, err
	}
	mapped := g.mapRepo(res)
	return &mapped, nil
}

func (g *githubProvider) ListBranches(ctx context.Context, accessToken, fullName string) ([]RemoteBranch, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	repo, err := g.GetRepo(ctx, accessToken, fullName)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/vnd.github+json",
	}
	out := []RemoteBranch{}
	nextURL := g.apiBase() + "/repos/" + escapePathSegments(fullName) + "/branches?per_page=100"
	for page := 0; page < 5 && nextURL != ""; page++ {
		var batch []struct {
			Name string `json:"name"`
		}
		hdr, err := g.doJSON(ctx, http.MethodGet, nextURL, headers, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, b := range batch {
			name := strings.TrimSpace(b.Name)
			if name == "" {
				continue
			}
			out = append(out, RemoteBranch{Name: name, IsDefault: strings.EqualFold(name, repo.DefaultBranch)})
		}
		nextURL = parseNextLink(hdr.Get("Link"))
	}
	return out, nil
}

func (g *githubProvider) CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (*RemoteRepo, error) {
	if err := ValidateNewRepoName(req.Name); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{
		"name":        strings.TrimSpace(req.Name),
		"description": strings.TrimSpace(req.Description),
		"private":     true,
		"auto_init":   false,
	})
	var res githubRepoPayload
	_, err := g.doJSON(ctx, http.MethodPost, g.apiBase()+"/user/repos", map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/vnd.github+json",
		"Content-Type":  "application/json",
	}, bytes.NewReader(payload), &res)
	if err != nil {
		return nil, err
	}
	mapped := g.mapRepo(res)
	return &mapped, nil
}

func (g *githubProvider) GitAuthUsername(login string) string {
	return "x-access-token"
}

func (g *githubProvider) CommitAuthor(u RemoteUser) (string, string) {
	name := strings.TrimSpace(u.DisplayName)
	if name == "" {
		name = u.Login
	}
	email := strings.TrimSpace(u.Email)
	if email == "" {
		email = fmt.Sprintf("%s+%s@users.noreply.github.com", u.RemoteID, u.Login)
	}
	return name, email
}

func parseNextLink(linkHeader string) string {
	if linkHeader == "" {
		return ""
	}
	for _, part := range strings.Split(linkHeader, ",") {
		segs := strings.Split(strings.TrimSpace(part), ";")
		if len(segs) < 2 {
			continue
		}
		target := strings.TrimSpace(segs[0])
		rel := strings.TrimSpace(segs[1])
		if strings.Contains(rel, `rel="next"`) && strings.HasPrefix(target, "<") && strings.HasSuffix(target, ">") {
			return target[1 : len(target)-1]
		}
	}
	return ""
}

// --- GitLab Provider ---

type gitlabProvider struct {
	baseProvider
}

func (gl *gitlabProvider) AuthorizeURL(state, redirectURI string) string {
	scope := gl.cfg.Scopes
	if scope == "" {
		scope = "api"
	}
	q := url.Values{}
	q.Set("client_id", gl.cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", scope)
	q.Set("state", state)
	return gl.BaseURL() + "/oauth/authorize?" + q.Encode()
}

func (gl *gitlabProvider) ExchangeCode(ctx context.Context, code, redirectURI string) (*OAuthToken, error) {
	form := url.Values{}
	form.Set("client_id", gl.cfg.ClientID)
	form.Set("client_secret", gl.cfg.ClientSecret)
	form.Set("code", code)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", redirectURI)
	return gl.postTokenForm(ctx, form)
}

func (gl *gitlabProvider) RefreshToken(ctx context.Context, refreshToken string) (*OAuthToken, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, ErrUnauthorized
	}
	form := url.Values{}
	form.Set("client_id", gl.cfg.ClientID)
	form.Set("client_secret", gl.cfg.ClientSecret)
	form.Set("refresh_token", refreshToken)
	form.Set("grant_type", "refresh_token")
	return gl.postTokenForm(ctx, form)
}

func (gl *gitlabProvider) postTokenForm(ctx context.Context, form url.Values) (*OAuthToken, error) {
	var res struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	_, err := gl.doJSON(ctx, http.MethodPost, gl.backendBase()+"/oauth/token", map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	}, strings.NewReader(form.Encode()), &res)
	if err != nil {
		return nil, err
	}
	if res.Error != "" || res.AccessToken == "" {
		return nil, fmt.Errorf("%w: %s", ErrProviderFailed, res.Error)
	}
	var exp int64
	if res.ExpiresIn > 0 {
		exp = time.Now().Unix() + res.ExpiresIn
	}
	return &OAuthToken{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		ExpiresAt:    exp,
	}, nil
}

func (gl *gitlabProvider) GetUser(ctx context.Context, accessToken string) (*RemoteUser, error) {
	var res struct {
		ID        int64  `json:"id"`
		Username  string `json:"username"`
		Name      string `json:"name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}
	_, err := gl.doJSON(ctx, http.MethodGet, gl.backendBase()+"/api/v4/user", map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &res)
	if err != nil {
		return nil, err
	}
	if res.ID <= 0 || res.Username == "" {
		return nil, fmt.Errorf("%w: invalid gitlab user payload", ErrProviderFailed)
	}
	return &RemoteUser{
		RemoteID:    strconv.FormatInt(res.ID, 10),
		Login:       res.Username,
		DisplayName: res.Name,
		Email:       res.Email,
		Avatar:      res.AvatarURL,
	}, nil
}

type gitlabProjectPayload struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	Name              string `json:"name"`
	Visibility        string `json:"visibility"`
	HTTPURLToRepo     string `json:"http_url_to_repo"`
	DefaultBranch     string `json:"default_branch"`
	LastActivityAt    string `json:"last_activity_at"`
	Description       string `json:"description"`
	Statistics        *struct {
		RepositorySize int64 `json:"repository_size"`
	} `json:"statistics"`
	Permissions *struct {
		ProjectAccess *struct {
			AccessLevel int `json:"access_level"`
		} `json:"project_access"`
		GroupAccess *struct {
			AccessLevel int `json:"access_level"`
		} `json:"group_access"`
	} `json:"permissions"`
}

func (gl *gitlabProvider) mapProject(p gitlabProjectPayload) RemoteRepo {
	canPush := true
	if p.Permissions != nil {
		maxLvl := 0
		if p.Permissions.ProjectAccess != nil && p.Permissions.ProjectAccess.AccessLevel > maxLvl {
			maxLvl = p.Permissions.ProjectAccess.AccessLevel
		}
		if p.Permissions.GroupAccess != nil && p.Permissions.GroupAccess.AccessLevel > maxLvl {
			maxLvl = p.Permissions.GroupAccess.AccessLevel
		}
		if p.Permissions.ProjectAccess != nil || p.Permissions.GroupAccess != nil {
			canPush = maxLvl >= 30 // Developer or above
		}
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	// GitLab 的 visibility 為 private | internal | public，internal 代表所有已登入使用者可見
	vis := normalizeVisibility(false, false, p.Visibility)
	var sizeKB int64
	if p.Statistics != nil {
		sizeKB = p.Statistics.RepositorySize / 1024
	}
	return RemoteRepo{
		ID:            strconv.FormatInt(p.ID, 10),
		FullName:      p.PathWithNamespace,
		Name:          p.Name,
		Private:       vis == VisibilityPrivate,
		Visibility:    vis,
		CloneURL:      p.HTTPURLToRepo,
		DefaultBranch: branch,
		SizeKB:        sizeKB,
		UpdatedAt:     p.LastActivityAt,
		Description:   p.Description,
		CanPush:       canPush,
	}
}

func (gl *gitlabProvider) ListWritableRepos(ctx context.Context, accessToken string) ([]RemoteRepo, error) {
	var projects []gitlabProjectPayload
	_, err := gl.doJSON(ctx, http.MethodGet, gl.backendBase()+"/api/v4/projects?membership=true&min_access_level=30&order_by=last_activity_at&per_page=100&statistics=true", map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &projects)
	if err != nil {
		return nil, err
	}
	out := make([]RemoteRepo, 0, len(projects))
	for _, p := range projects {
		mapped := gl.mapProject(p)
		if mapped.CanPush {
			out = append(out, mapped)
		}
	}
	return out, nil
}

func (gl *gitlabProvider) GetRepo(ctx context.Context, accessToken, fullName string) (*RemoteRepo, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	var p gitlabProjectPayload
	_, err := gl.doJSON(ctx, http.MethodGet, gl.backendBase()+"/api/v4/projects/"+url.PathEscape(fullName)+"?statistics=true", map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &p)
	if err != nil {
		return nil, err
	}
	mapped := gl.mapProject(p)
	return &mapped, nil
}

func (gl *gitlabProvider) ListBranches(ctx context.Context, accessToken, fullName string) ([]RemoteBranch, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	headers := map[string]string{"Authorization": "Bearer " + accessToken}
	base := gl.backendBase() + "/api/v4/projects/" + url.PathEscape(fullName) + "/repository/branches?per_page=100"
	out := []RemoteBranch{}
	for page := 1; page <= 5; page++ {
		var batch []struct {
			Name    string `json:"name"`
			Default bool   `json:"default"`
		}
		_, err := gl.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s&page=%d", base, page), headers, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, b := range batch {
			name := strings.TrimSpace(b.Name)
			if name == "" {
				continue
			}
			out = append(out, RemoteBranch{Name: name, IsDefault: b.Default})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (gl *gitlabProvider) CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (*RemoteRepo, error) {
	if err := ValidateNewRepoName(req.Name); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{
		"name":                   strings.TrimSpace(req.Name),
		"description":            strings.TrimSpace(req.Description),
		"visibility":             "private",
		"initialize_with_readme": false,
	})
	var p gitlabProjectPayload
	_, err := gl.doJSON(ctx, http.MethodPost, gl.backendBase()+"/api/v4/projects", map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Content-Type":  "application/json",
	}, bytes.NewReader(payload), &p)
	if err != nil {
		return nil, err
	}
	mapped := gl.mapProject(p)
	return &mapped, nil
}

func (gl *gitlabProvider) GitAuthUsername(login string) string {
	return "oauth2"
}

func (gl *gitlabProvider) CommitAuthor(u RemoteUser) (string, string) {
	name := strings.TrimSpace(u.DisplayName)
	if name == "" {
		name = u.Login
	}
	email := strings.TrimSpace(u.Email)
	if email == "" {
		email = fmt.Sprintf("%s-%s@users.noreply.%s", u.RemoteID, u.Login, gl.Host())
	}
	return name, email
}

// --- Gitea / Forgejo Provider ---

type giteaProvider struct {
	baseProvider
}

func (gt *giteaProvider) AuthorizeURL(state, redirectURI string) string {
	q := url.Values{}
	q.Set("client_id", gt.cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("state", state)
	if gt.cfg.Scopes != "" {
		q.Set("scope", gt.cfg.Scopes)
	}
	return gt.BaseURL() + "/login/oauth/authorize?" + q.Encode()
}

func (gt *giteaProvider) ExchangeCode(ctx context.Context, code, redirectURI string) (*OAuthToken, error) {
	form := url.Values{}
	form.Set("client_id", gt.cfg.ClientID)
	form.Set("client_secret", gt.cfg.ClientSecret)
	form.Set("code", code)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", redirectURI)
	return gt.postTokenForm(ctx, form)
}

func (gt *giteaProvider) RefreshToken(ctx context.Context, refreshToken string) (*OAuthToken, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, ErrUnauthorized
	}
	form := url.Values{}
	form.Set("client_id", gt.cfg.ClientID)
	form.Set("client_secret", gt.cfg.ClientSecret)
	form.Set("refresh_token", refreshToken)
	form.Set("grant_type", "refresh_token")
	return gt.postTokenForm(ctx, form)
}

func (gt *giteaProvider) postTokenForm(ctx context.Context, form url.Values) (*OAuthToken, error) {
	var res struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	_, err := gt.doJSON(ctx, http.MethodPost, gt.backendBase()+"/login/oauth/access_token", map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	}, strings.NewReader(form.Encode()), &res)
	if err != nil {
		return nil, err
	}
	if res.Error != "" || res.AccessToken == "" {
		return nil, fmt.Errorf("%w: %s", ErrProviderFailed, res.Error)
	}
	var exp int64
	if res.ExpiresIn > 0 {
		exp = time.Now().Unix() + res.ExpiresIn
	}
	return &OAuthToken{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		ExpiresAt:    exp,
	}, nil
}

func (gt *giteaProvider) GetUser(ctx context.Context, accessToken string) (*RemoteUser, error) {
	var res struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Username  string `json:"username"`
		FullName  string `json:"full_name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}
	_, err := gt.doJSON(ctx, http.MethodGet, gt.backendBase()+"/api/v1/user", map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &res)
	if err != nil {
		return nil, err
	}
	login := res.Login
	if login == "" {
		login = res.Username
	}
	if res.ID <= 0 || login == "" {
		return nil, fmt.Errorf("%w: invalid gitea user payload", ErrProviderFailed)
	}
	return &RemoteUser{
		RemoteID:    strconv.FormatInt(res.ID, 10),
		Login:       login,
		DisplayName: res.FullName,
		Email:       res.Email,
		Avatar:      res.AvatarURL,
	}, nil
}

type giteaRepoPayload struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Name     string `json:"name"`
	Private  bool   `json:"private"`
	// Gitea API 的 internal 與 private 是兩個獨立布爾欄位：組織內部（limited）儲存庫為 private=false, internal=true
	Internal      bool   `json:"internal"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Size          int64  `json:"size"` // KB in Gitea
	UpdatedAt     string `json:"updated_at"`
	Description   string `json:"description"`
	Permissions   *struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func (gt *giteaProvider) mapRepo(r giteaRepoPayload) RemoteRepo {
	canPush := true
	if r.Permissions != nil {
		canPush = r.Permissions.Push
	}
	branch := r.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	vis := normalizeVisibility(r.Private, r.Internal, "")
	return RemoteRepo{
		ID:            strconv.FormatInt(r.ID, 10),
		FullName:      r.FullName,
		Name:          r.Name,
		Private:       vis == VisibilityPrivate,
		Visibility:    vis,
		CloneURL:      r.CloneURL,
		DefaultBranch: branch,
		SizeKB:        r.Size,
		UpdatedAt:     r.UpdatedAt,
		Description:   r.Description,
		CanPush:       canPush,
	}
}

func (gt *giteaProvider) ListWritableRepos(ctx context.Context, accessToken string) ([]RemoteRepo, error) {
	var repos []giteaRepoPayload
	_, err := gt.doJSON(ctx, http.MethodGet, gt.backendBase()+"/api/v1/user/repos?limit=100", map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &repos)
	if err != nil {
		return nil, err
	}
	out := make([]RemoteRepo, 0, len(repos))
	for _, r := range repos {
		mapped := gt.mapRepo(r)
		if mapped.CanPush {
			out = append(out, mapped)
		}
	}
	return out, nil
}

func (gt *giteaProvider) GetRepo(ctx context.Context, accessToken, fullName string) (*RemoteRepo, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	var r giteaRepoPayload
	_, err := gt.doJSON(ctx, http.MethodGet, gt.backendBase()+"/api/v1/repos/"+escapePathSegments(fullName), map[string]string{
		"Authorization": "Bearer " + accessToken,
	}, nil, &r)
	if err != nil {
		return nil, err
	}
	mapped := gt.mapRepo(r)
	return &mapped, nil
}

func (gt *giteaProvider) ListBranches(ctx context.Context, accessToken, fullName string) ([]RemoteBranch, error) {
	if err := ValidateRepoFullName(fullName); err != nil {
		return nil, err
	}
	repo, err := gt.GetRepo(ctx, accessToken, fullName)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{"Authorization": "Bearer " + accessToken}
	base := gt.backendBase() + "/api/v1/repos/" + escapePathSegments(fullName) + "/branches?limit=50"
	out := []RemoteBranch{}
	for page := 1; page <= 5; page++ {
		var batch []struct {
			Name string `json:"name"`
		}
		_, err := gt.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s&page=%d", base, page), headers, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, b := range batch {
			name := strings.TrimSpace(b.Name)
			if name == "" {
				continue
			}
			out = append(out, RemoteBranch{Name: name, IsDefault: strings.EqualFold(name, repo.DefaultBranch)})
		}
		if len(batch) < 50 {
			break
		}
	}
	return out, nil
}

func (gt *giteaProvider) CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (*RemoteRepo, error) {
	if err := ValidateNewRepoName(req.Name); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{
		"name":        strings.TrimSpace(req.Name),
		"description": strings.TrimSpace(req.Description),
		"private":     true,
		"auto_init":   false,
	})
	var r giteaRepoPayload
	_, err := gt.doJSON(ctx, http.MethodPost, gt.backendBase()+"/api/v1/user/repos", map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Content-Type":  "application/json",
	}, bytes.NewReader(payload), &r)
	if err != nil {
		return nil, err
	}
	mapped := gt.mapRepo(r)
	return &mapped, nil
}

func (gt *giteaProvider) GitAuthUsername(login string) string {
	if strings.TrimSpace(login) != "" {
		return login
	}
	return "git"
}

func (gt *giteaProvider) CommitAuthor(u RemoteUser) (string, string) {
	name := strings.TrimSpace(u.DisplayName)
	if name == "" {
		name = u.Login
	}
	email := strings.TrimSpace(u.Email)
	if email == "" {
		email = fmt.Sprintf("%s@users.noreply.%s", u.Login, gt.Host())
	}
	return name, email
}
