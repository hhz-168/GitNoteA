package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/houzin/webnote/internal/model"
)

const MaxGitHubFileBytes = 100 << 20 // 100 MiB

var (
	ErrGitUnavailable        = errors.New("Git 引擎目前無法執行此操作")
	ErrGitAuthFailed         = errors.New("Git 遠端驗證失敗（401/403），請重新授權")
	ErrDirtyWorktree         = errors.New("工作區有未提交的變更，請先 Commit 或勾選暫存變更後再 Pull")
	ErrNothingToCommit       = errors.New("沒有需要提交的變更")
	ErrLargeFileWarn         = errors.New("偵測到超過 100MB 的大型檔案（GitHub 將拒絕推送），請確認是否仍要提交")
	ErrPushRejected          = errors.New("遠端儲存庫有更新尚未拉取，Push 被拒絕，請先執行 Pull 合併後再試")
	ErrInvalidGitParam       = errors.New("不合法的 Git 參數")
	ErrDiskQuotaExceed       = errors.New("工作區磁碟用量已達配額上限")
	ErrUnsupportedRepoFormat = errors.New("不支援的儲存庫格式（LFS / SHA-256 / reftable）")
	// ErrCloneRenameLocked：clone 已下載完成，但暫存目錄被其他程式（防毒／索引服務）
	// 佔用而無法改名為正式目錄。暫存目錄會保留，重試時直接改名、不需重新下載。
	ErrCloneRenameLocked = errors.New("clone 已下載完成，但暫存目錄被其他程式佔用而無法完成（防毒或索引服務正在掃描檔案）；稍後重試即可，不需重新下載")
)

// Version 為內建 go-git 引擎版本字串。
const engineVersion = "go-git v5.19.4 (pure-go)"

type AuthOptions struct {
	Username string
	Token    string
	CAFile   string
}

// Engine 是 WorkspaceManager 依賴的 Git 引擎介面。
// 保留介面可讓舊的 CLI 實作（若需要）作為緊急回復路徑。
type Engine interface {
	Available() bool
	Version() string
	IsGitRepo(ctx context.Context, repoDir string) bool
	RemoteOriginURL(ctx context.Context, repoDir string) (string, error)
	Clone(ctx context.Context, cloneURL, branch, destDir string, auth *AuthOptions) error
	CloneWithOptions(ctx context.Context, cloneURL, branch, destDir string, auth *AuthOptions, opts CloneOptions) error
	Status(ctx context.Context, repoDir, repoFullName string, isPrivate bool) (model.GitStatusResponse, error)
	Fetch(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions) (model.GitStatusResponse, error)
	Pull(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions, authorName, authorEmail string, autostash bool) (PullOutcome, error)
	Commit(ctx context.Context, repoDir, repoFullName string, isPrivate bool, message, authorName, authorEmail string, confirmLargeFiles bool) (model.GitCommitResponse, error)
	Push(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions) (model.GitPushResponse, error)
	DiscardPaths(ctx context.Context, repoDir string, paths []string) error
	FileDiff(ctx context.Context, repoDir, path string) (model.GitFileDiffResponse, error)
	// ReadHeadFile 讀取 HEAD 上的檔案內容；不存在時回 (nil, false, nil)。
	ReadHeadFile(ctx context.Context, repoDir, path string) ([]byte, bool, error)
}

type Client struct {
	version           string
	emptyHooksDir     string
	timeout           time.Duration
	allowFileProtocol bool
}

type Option func(*Client)

// WithAllowFileProtocolForTest 僅供測試環境允許本地 bare repo（file:// 與本地路徑）。
func WithAllowFileProtocolForTest() Option {
	return func(c *Client) {
		c.allowFileProtocol = true
	}
}

func NewClient(emptyHooksDir string, timeout time.Duration, opts ...Option) *Client {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	c := &Client{
		emptyHooksDir: emptyHooksDir,
		timeout:       timeout,
		version:       engineVersion,
	}
	for _, opt := range opts {
		opt(c)
	}
	if emptyHooksDir != "" {
		_ = os.MkdirAll(emptyHooksDir, 0o755)
	}
	return c
}

// Available 恆為 true：go-git 為純 Go 實作，不再依賴系統 git 指令。
func (c *Client) Available() bool { return true }
func (c *Client) Version() string { return c.version }

var validBranchPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

func ValidateBranch(branch string) error {
	b := strings.TrimSpace(branch)
	if b == "" || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.Contains(b, "..") || strings.Contains(b, "@{") || strings.Contains(b, "\\") || !validBranchPattern.MatchString(b) {
		return fmt.Errorf("%w: branch %q", ErrInvalidGitParam, branch)
	}
	return nil
}

func ValidateCloneURL(rawURL string, allowFile bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return fmt.Errorf("%w: empty clone URL", ErrInvalidGitParam)
	}
	if allowFile {
		// 測試環境允許本地 bare repo 路徑或 file://
		if !strings.Contains(trimmed, "://") {
			return nil
		}
		u, err := url.Parse(trimmed)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidGitParam, err)
		}
		if u.Scheme == "file" || u.Scheme == "http" || u.Scheme == "https" {
			return nil
		}
		return fmt.Errorf("%w: unsupported scheme %q", ErrInvalidGitParam, u.Scheme)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%w: only http/https clone URLs are permitted", ErrInvalidGitParam)
	}
	if u.User != nil {
		return fmt.Errorf("%w: embedded credentials in URL are not allowed", ErrInvalidGitParam)
	}
	return nil
}

// authMethod 將 AuthOptions 轉為 go-git 的 transport.AuthMethod。
func authMethod(auth *AuthOptions) transport.AuthMethod {
	if auth == nil || strings.TrimSpace(auth.Token) == "" {
		return nil
	}
	user := auth.Username
	if user == "" {
		user = "git"
	}
	return &http.BasicAuth{Username: user, Password: auth.Token}
}

// caBundle 讀取自訂 CA 檔案（若有）。
func caBundle(auth *AuthOptions) []byte {
	if auth == nil || strings.TrimSpace(auth.CAFile) == "" {
		return nil
	}
	raw, err := os.ReadFile(auth.CAFile)
	if err != nil {
		return nil
	}
	return raw
}

// PartialSuffix 為 clone 暫存目錄後綴：clone 先寫入 <正式目錄>.partial，驗證成功後才原子改名。
const PartialSuffix = ".partial"

// CloneOptions 為 CloneWithOptions 的選用參數。
type CloneOptions struct {
	// OnProgress 於解析到 clone 進度時回呼（phase 例如 "Receiving objects"，percent 0~100）。
	OnProgress func(phase string, percent int)
	// BeforeCommit 於 clone 並驗證成功、尚未改名為正式目錄前呼叫（參數為 .partial 目錄）；回傳錯誤則中止並清除 .partial。
	BeforeCommit func(partialDir string) error
	// TotalBytes 為遠端儲存庫預估大小（bytes）。>0 時會依 .partial/.git 實際成長量回報
	// "Receiving objects" 進度，補足 go-git 只轉發遠端 counting/compressing 階段、
	// 不輸出用戶端傳輸進度的問題。
	TotalBytes int64
}

var gitProgressRe = regexp.MustCompile(`^(?:remote:\s*)?([A-Za-z][A-Za-z ]*?):\s+(\d{1,3})%`)

// ParseGitProgress 解析 git 進度行，例如 "Receiving objects:  45% (9/20), 1.2 MiB | 2.0 MiB/s"，
// 回傳階段名稱（"Receiving objects"）與百分比（45）。非進度行或百分比超出 0~100 時 ok 為 false。
func ParseGitProgress(line string) (phase string, percent int, ok bool) {
	m := gitProgressRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n < 0 || n > 100 {
		return "", 0, false
	}
	return strings.TrimSpace(m[1]), n, true
}

// progressAdapter 接收 go-git 的進度輸出，逐行解析並回呼。
type progressAdapter struct {
	onProgress func(phase string, percent int)
	pending    []byte
	last       string
}

func (p *progressAdapter) Write(b []byte) (int, error) {
	if p.onProgress == nil {
		return len(b), nil
	}
	for _, ch := range b {
		if ch == '\r' || ch == '\n' {
			p.flush()
			continue
		}
		p.pending = append(p.pending, ch)
	}
	return len(b), nil
}

func (p *progressAdapter) flush() {
	if len(p.pending) == 0 {
		return
	}
	line := string(p.pending)
	p.pending = p.pending[:0]
	if phase, pct, ok := ParseGitProgress(line); ok {
		if line != p.last {
			p.last = line
			p.onProgress(phase, pct)
		}
	}
}

// dirBytes 遞迴統計目錄大小（bytes）；用於 clone 期間估算已下載量。
func dirBytes(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

// trackCloneBytes 在 clone 期間定期回報 "Receiving objects" 進度。
// go-git 只會轉發遠端 counting/compressing 階段的 sideband 訊息，用戶端真正下載
// packfile 的過程沒有任何回呼，因此以 .git 目錄實際成長量對照預估大小來回報。
// 回傳的 stop 需在 clone 結束後呼叫（可重複呼叫）。
func trackCloneBytes(partialDir string, totalBytes int64, onProgress func(phase string, percent int)) func() {
	if onProgress == nil || totalBytes <= 0 {
		return func() {}
	}
	gitDir := filepath.Join(partialDir, ".git")
	done := make(chan struct{})
	var once sync.Once
	go func() {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		last := -1
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				got := dirBytes(gitDir)
				pct := int(got * 100 / totalBytes)
				if pct > 99 {
					pct = 99
				}
				if pct > last {
					last = pct
					onProgress("Receiving objects", pct)
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// removeAllBudget 為目錄刪除的總重試預算；與 rename 同樣會遇到 Windows 檔案鎖。
var removeAllBudget = 30 * time.Second

// removeAllFn 抽成變數以便測試注入。
var removeAllFn = os.RemoveAll

// RemoveAllWithRetry 以指數退避刪除目錄，處理 Windows 上「檔案仍被開啟」導致的錯誤。
// 目錄已不存在時視為成功。
func RemoveAllWithRetry(dir string) error {
	if runtime.GOOS == "windows" {
		runtime.GC()
	}
	var err error
	backoff := 100 * time.Millisecond
	deadline := time.Now().Add(removeAllBudget)
	for attempt := 1; ; attempt++ {
		if err = removeAllFn(dir); err == nil {
			return nil
		}
		if _, statErr := os.Lstat(dir); os.IsNotExist(statErr) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return err
		}
		if runtime.GOOS == "windows" && attempt%5 == 0 {
			runtime.GC()
		}
		sleepFn(backoff)
		if backoff < 2*time.Second {
			backoff *= 2
		}
	}
}

// cloneTimeout 為 clone 專用的逾時：clone 可能遠比一般 git 操作耗時，因此不低於 15 分鐘。
func (c *Client) cloneTimeout() time.Duration {
	if c.timeout < 15*time.Minute {
		return 15 * time.Minute
	}
	return c.timeout
}

// removePartialDir 僅在路徑確實以 .partial 結尾時才刪除，避免誤刪任何正式目錄。
func removePartialDir(partialDir string) {
	if strings.HasSuffix(filepath.Clean(partialDir), PartialSuffix) {
		_ = os.RemoveAll(partialDir)
	}
}

// completeMarkerName 是寫在 .git/ 內的「clone 已完成」標記檔名。
// 有了它，改名失敗（Windows 檔案鎖）後重試時可直接改名，不必重新下載。
const completeMarkerName = "webnote-clone-complete"

// renameRetryBudget 為目錄改名的總等待預算。Windows 上防毒／索引服務在大量新檔案寫入後
// 可能持續佔用 handle 數十秒，太短的預算會讓已下載完成的 clone 白費。
var renameRetryBudget = 30 * time.Second

// renameFn / sleepFn 抽成變數以便測試注入。
var (
	renameFn = os.Rename
	sleepFn  = time.Sleep
)

// renameWithRetry 以指數退避重試目錄改名。
//
// Windows 上 os.Rename 對「目錄內有檔案仍被開啟」會回 ERROR_ACCESS_DENIED：
//  1. go-git 丟棄的 Repository 其 packfile handle 由 GC finalizer 關閉，所以先強制 GC；
//  2. 防毒／Search Indexer 掃描剛寫入的大量檔案，需要等待。
//
// 目的地已存在時屬確定性失敗，立即回報不再重試。
func renameWithRetry(from, to string) error {
	if runtime.GOOS == "windows" {
		runtime.GC()
	}
	var err error
	backoff := 100 * time.Millisecond
	deadline := time.Now().Add(renameRetryBudget)
	for attempt := 1; ; attempt++ {
		if err = renameFn(from, to); err == nil {
			return nil
		}
		if _, statErr := os.Lstat(to); statErr == nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return err
		}
		if runtime.GOOS == "windows" && attempt%5 == 0 {
			// 再次回收可能被 go-git 尚未關閉的檔案 handle
			runtime.GC()
		}
		sleepFn(backoff)
		if backoff < 2*time.Second {
			backoff *= 2
		}
	}
}

func ensureGitExcludeTrash(repoDir string) error {
	excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	raw, _ := os.ReadFile(excludePath)
	text := string(raw)
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == ".trash/" || strings.TrimSpace(line) == ".trash" {
			return nil
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += ".trash/\n"
	return os.WriteFile(excludePath, []byte(text), 0o644)
}

// EnsureGitIgnoreTrash 若工作區沒有 .gitignore 或未排除 .trash/，將 .trash/ 加入 .gitignore。
func EnsureGitIgnoreTrash(repoDir string) error {
	giPath := filepath.Join(repoDir, ".gitignore")
	raw, err := os.ReadFile(giPath)
	if err == nil {
		for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(line)
			if t == ".trash/" || t == ".trash" || t == "/.trash/" {
				return nil
			}
		}
		text := string(raw)
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += ".trash/\n"
		return os.WriteFile(giPath, []byte(text), 0o644)
	}
	if !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(giPath, []byte(".trash/\n"), 0o644)
}

func uniqueConflictRelPath(repoDir, relSlash string, now time.Time) string {
	ext := filepath.Ext(relSlash)
	base := strings.TrimSuffix(relSlash, ext)
	stamp := now.Format("20060102-150405")
	candidate := fmt.Sprintf("%s (衝突 %s)%s", base, stamp, ext)
	for i := 2; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(repoDir, filepath.FromSlash(candidate))); os.IsNotExist(err) {
			return candidate
		}
		candidate = fmt.Sprintf("%s (衝突 %s-%d)%s", base, stamp, i, ext)
	}
	return candidate
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// isTrashPath 判斷路徑是否位於本機垃圾桶（不得進入 Status / commit）。
func isTrashPath(p string) bool {
	p = filepath.ToSlash(strings.TrimSpace(p))
	return p == ".trash" || strings.HasPrefix(p, ".trash/")
}

// normalizeEOLBytes 將 CRLF 正規化為 LF，用於「僅換行差異」判定。
func normalizeEOLBytes(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

func eolEqualBytes(a, b []byte) bool {
	return bytes.Equal(normalizeEOLBytes(a), normalizeEOLBytes(b))
}

// isGitAuthError 將 go-git / transport 的驗證錯誤統一辨識。
func isGitAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, transport.ErrAuthenticationRequired) || errors.Is(err, transport.ErrAuthorizationFailed) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "authentication required") ||
		strings.Contains(s, "authentication failed") ||
		strings.Contains(s, "authorization failed") ||
		strings.Contains(s, "returned error: 401") ||
		strings.Contains(s, "returned error: 403") ||
		strings.Contains(s, "401 unauthorized") ||
		strings.Contains(s, "403 forbidden") ||
		strings.Contains(s, "could not read username") ||
		strings.Contains(s, "invalid username or token") ||
		strings.Contains(s, "http basic: access denied") ||
		strings.Contains(s, "bad credentials")
}

// redactSecret 從錯誤訊息中移除 token（避免寫入日誌）。
func redactSecret(s string, auth *AuthOptions) string {
	if auth == nil || auth.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, auth.Token, "***")
}

// isPushRejectedError 判斷 push 是否因為遠端已前進而被拒絕。
func isPushRejectedError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "non-fast-forward") ||
		strings.Contains(s, "fetch first") ||
		strings.Contains(s, "failed to push some refs") ||
		strings.Contains(s, "[rejected]") ||
		strings.Contains(s, "stale info") ||
		strings.Contains(s, "some refs were not updated") ||
		// go-git 的 RequireRemoteRefs（lease）失敗訊息：
		// "remote ref refs/heads/main required to be <hash> but is <hash>"
		strings.Contains(s, "required to be") ||
		strings.Contains(s, "but is")
}
