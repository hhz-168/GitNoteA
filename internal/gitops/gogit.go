package gitops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/houzin/webnote/internal/model"
)

// openRepo 開啟工作副本並注入排除規則（.trash 不進 Status / commit）。
func (c *Client) openRepo(repoDir string) (*gogit.Repository, *gogit.Worktree, error) {
	r, err := gogit.PlainOpen(repoDir)
	if err != nil {
		return nil, nil, err
	}
	wt, err := r.Worktree()
	if err != nil {
		return nil, nil, err
	}
	// LFS / sha256 / reftable 一律拒絕；index 損毀或為 split index 時只重建 index。
	if err := c.EnsureConsistent(repoDir); err != nil {
		return nil, nil, err
	}
	if err := ensureIndexUsable(repoDir, r); err != nil {
		return nil, nil, err
	}
	// Windows：只有模式不同的條目 index 對齊磁碟，讓 go-git 的 stat 快取命中（見 winmode.go）。
	if err := pinWindowsIndexModes(r); err != nil {
		return nil, nil, err
	}
	wt.Excludes = append(wt.Excludes,
		gitignore.ParsePattern(".trash/", nil),
		gitignore.ParsePattern(".git/webnote/", nil),
	)
	return r, wt, nil
}

// IsGitRepo 檢查目錄內是否存在 .git，且為有效 Git 工作樹。
func (c *Client) IsGitRepo(ctx context.Context, repoDir string) bool {
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		return false
	}
	r, err := gogit.PlainOpen(repoDir)
	if err != nil {
		return false
	}
	if _, err := r.Worktree(); err != nil {
		return false
	}
	return true
}

// RemoteOriginURL 取得工作副本的 origin remote URL。
func (c *Client) RemoteOriginURL(ctx context.Context, repoDir string) (string, error) {
	r, err := gogit.PlainOpen(repoDir)
	if err != nil {
		return "", err
	}
	cfg, err := r.Config()
	if err != nil {
		return "", err
	}
	if rc, ok := cfg.Remotes["origin"]; ok && len(rc.URLs) > 0 {
		return rc.URLs[0], nil
	}
	return "", errors.New("remote origin not found")
}

func sameRemoteURL(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return true
	}
	return normalizeRemoteURL(a) == normalizeRemoteURL(b)
}

func normalizeRemoteURL(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		return filepath.ToSlash(filepath.Clean(s))
	}
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if u.Scheme == "file" {
		p := filepath.ToSlash(filepath.Clean(u.Path))
		// Windows：file:///C:/x -> C:/x
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return p
	}
	u.User = nil
	return u.String()
}

// verifyClone 驗證剛 clone 完成的暫存目錄。
func (c *Client) verifyClone(ctx context.Context, dir, wantOrigin string) error {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return errors.New("clone 結果驗證失敗：不是有效的 Git 工作樹")
	}
	cfg, err := r.Config()
	if err == nil {
		if rc, ok := cfg.Remotes["origin"]; ok && len(rc.URLs) > 0 {
			if !sameRemoteURL(rc.URLs[0], wantOrigin) {
				return errors.New("clone 結果驗證失敗：remote origin 與預期不符")
			}
		}
	}
	if _, err := r.Head(); err != nil {
		// 空的遠端儲存庫沒有任何 commit：僅在完全沒有 branch ref 時才視為合法
		refs, refErr := r.References()
		if refErr != nil {
			return errors.New("clone 結果驗證失敗：無法解析 HEAD")
		}
		count := 0
		_ = refs.ForEach(func(ref *plumbing.Reference) error {
			if ref.Type() == plumbing.HashReference && ref.Name() != plumbing.HEAD {
				count++
			}
			return nil
		})
		if count != 0 {
			return errors.New("clone 結果驗證失敗：無法解析 HEAD")
		}
	}
	return nil
}

// initEmptyRepo 在空遠端 clone 失敗後建立本地空儲存庫，並設定 origin 與 upstream。
func initEmptyRepo(partialDir, cloneURL, branch string) error {
	if strings.TrimSpace(branch) == "" {
		branch = "main"
	}
	r, err := gogit.PlainInitWithOptions(partialDir, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName(branch)},
		Bare:        false,
	})
	if err != nil {
		return err
	}
	if _, err := r.CreateRemote(&config.RemoteConfig{
		Name:  "origin",
		URLs:  []string{cloneURL},
		Fetch: []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*"},
	}); err != nil {
		return err
	}
	cfg, err := r.Config()
	if err != nil {
		return err
	}
	if cfg.Branches == nil {
		cfg.Branches = map[string]*config.Branch{}
	}
	cfg.Branches[branch] = &config.Branch{
		Name:   branch,
		Remote: "origin",
		Merge:  plumbing.NewBranchReferenceName(branch),
	}
	return r.SetConfig(cfg)
}

// CloneWithOptions 先 clone 到 <destDir>.partial，驗證成功後原子 rename。
func (c *Client) CloneWithOptions(ctx context.Context, cloneURL, branch, destDir string, auth *AuthOptions, opts CloneOptions) error {
	if err := ValidateCloneURL(cloneURL, c.allowFileProtocol); err != nil {
		return err
	}
	if branch != "" {
		if err := ValidateBranch(branch); err != nil {
			return err
		}
	}
	destDir = filepath.Clean(destDir)
	if entries, err := os.ReadDir(destDir); err == nil {
		if len(entries) > 0 {
			return fmt.Errorf("%w: destination directory already exists and is non-empty", ErrInvalidGitParam)
		}
		return fmt.Errorf("%w: destination directory already exists", ErrInvalidGitParam)
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return err
	}

	partialDir := destDir + PartialSuffix
	// resume：沿用上次「已下載完成但改名失敗」的 .partial，跳過下載。
	resume := false
	if _, err := os.Lstat(partialDir); err == nil {
		if reusablePartial(partialDir, cloneURL) {
			resume = true
		} else {
			removePartialDir(partialDir)
		}
	}
	succeeded := false
	// keepPartial：改名階段失敗時保留 .partial（已下載完成），讓重試直接改名、不必重新下載。
	keepPartial := false
	defer func() {
		if !succeeded && !keepPartial {
			removePartialDir(partialDir)
		}
	}()

	var progress *progressAdapter
	if opts.OnProgress != nil {
		progress = &progressAdapter{onProgress: opts.OnProgress}
	}

	runClone := func(withBranch bool) error {
		co := &gogit.CloneOptions{
			URL:          cloneURL,
			RemoteName:   "origin",
			SingleBranch: withBranch && branch != "",
			Tags:         gogit.NoTags,
			Auth:         authMethod(auth),
			CABundle:     caBundle(auth),
		}
		if withBranch && branch != "" {
			co.ReferenceName = plumbing.NewBranchReferenceName(branch)
		}
		if progress != nil {
			co.Progress = progress
		}
		cloneCtx, cancel := context.WithTimeout(ctx, c.cloneTimeout())
		defer cancel()
		// go-git 沒有用戶端傳輸進度，改以 .partial/.git 成長量回報
		stopTrack := trackCloneBytes(partialDir, opts.TotalBytes, opts.OnProgress)
		defer stopTrack()
		_, err := gogit.PlainCloneContext(cloneCtx, partialDir, false, co)
		if progress != nil {
			progress.flush()
		}
		return err
	}

	if !resume {
		err := runClone(true)
		if err != nil {
			if errors.Is(err, transport.ErrEmptyRemoteRepository) {
				// 空遠端：清除半成品後建立本地空庫
				removePartialDir(partialDir)
				if initErr := initEmptyRepo(partialDir, cloneURL, branch); initErr != nil {
					return fmt.Errorf("初始化空遠端儲存庫失敗: %w", initErr)
				}
			} else if branch != "" && isReferenceNotFound(err) {
				removePartialDir(partialDir)
				if err2 := runClone(false); err2 != nil {
					return mapCloneError(err2, auth)
				}
			} else {
				return mapCloneError(err, auth)
			}
		}
	}

	// 確保 remote origin 不含任何認證資訊
	if r, openErr := gogit.PlainOpen(partialDir); openErr == nil {
		if cfg, cfgErr := r.Config(); cfgErr == nil {
			if rc, ok := cfg.Remotes["origin"]; ok {
				rc.URLs = []string{cloneURL}
				_ = r.SetConfig(cfg)
			}
		}
	}

	if err := c.verifyClone(ctx, partialDir, cloneURL); err != nil {
		return err
	}
	if err := c.EnsureConsistent(partialDir); err != nil {
		return err
	}
	if err := ensureGitExcludeTrash(partialDir); err != nil {
		return err
	}
	if opts.BeforeCommit != nil {
		if err := opts.BeforeCommit(partialDir); err != nil {
			return err
		}
	}
	// go-git 不輸出用戶端 checkpoint 進度：內容已全部落地，補上最後一格避免進度停在半途
	if opts.OnProgress != nil {
		opts.OnProgress("Updating files", 100)
	}
	if _, err := os.Lstat(destDir); err == nil {
		return fmt.Errorf("%w: destination directory appeared during clone, refusing to overwrite", ErrInvalidGitParam)
	}
	// 標記「下載與驗證都完成了」：若接下來改名因 Windows 檔案鎖失敗，
	// 重試時可據此直接改名，不必重新下載整個儲存庫。
	if err := writeCompleteMarker(partialDir, cloneURL); err != nil {
		return err
	}
	// 到這裡下載與驗證都完成，之後若改名失敗必須保留 .partial 供重試續用
	keepPartial = true
	if err := renameWithRetry(partialDir, destDir); err != nil {
		return fmt.Errorf("%w: %v", ErrCloneRenameLocked, err)
	}
	succeeded = true
	return nil
}

// CloneCompleteMarkerPath 回傳 .partial 內「clone 已完成」標記檔路徑。
func CloneCompleteMarkerPath(partialDir string) string {
	return filepath.Join(partialDir, ".git", completeMarkerName)
}

// reusablePartial 判斷既有的 .partial 是否為「已下載完成、只差改名」的可用暫存目錄。
func reusablePartial(partialDir, cloneURL string) bool {
	raw, err := os.ReadFile(CloneCompleteMarkerPath(partialDir))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == strings.TrimSpace(cloneURL)
}

// writeCompleteMarker 在 .git 內寫下完成標記（內容為 clone URL，避免誤用不同遠端的暫存目錄）。
func writeCompleteMarker(partialDir, cloneURL string) error {
	if _, err := os.Stat(filepath.Join(partialDir, ".git")); err != nil {
		return err
	}
	if err := os.WriteFile(CloneCompleteMarkerPath(partialDir), []byte(strings.TrimSpace(cloneURL)), 0o644); err != nil {
		return fmt.Errorf("寫入 clone 完成標記失敗: %w", err)
	}
	return nil
}

func isReferenceNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "reference not found") ||
		strings.Contains(s, "couldn't find remote ref") ||
		strings.Contains(s, "remote ref does not exist")
}

func mapCloneError(err error, auth *AuthOptions) error {
	if isGitAuthError(err) {
		return ErrGitAuthFailed
	}
	msg := redactSecret(err.Error(), auth)
	if errors.Is(err, transport.ErrRepositoryNotFound) {
		return fmt.Errorf("git clone failed: %w", transport.ErrRepositoryNotFound)
	}
	return fmt.Errorf("git clone failed: %s", msg)
}

// Clone 將遠端儲存庫複製到指定 destDir，並設定本地 .git/info/exclude 排除 .trash/。
func (c *Client) Clone(ctx context.Context, cloneURL, branch, destDir string, auth *AuthOptions) error {
	return c.CloneWithOptions(ctx, cloneURL, branch, destDir, auth, CloneOptions{})
}

// currentBranch 取得目前分支名稱（包含 unborn HEAD）。
func currentBranch(r *gogit.Repository) string {
	if ref, err := r.Reference(plumbing.HEAD, false); err == nil && ref.Type() == plumbing.SymbolicReference {
		name := ref.Target().Short()
		if name != "" && name != "HEAD" {
			return name
		}
	}
	if head, err := r.Head(); err == nil {
		return head.Name().Short()
	}
	return ""
}

// headTree 取得 HEAD 對應的 tree（unborn 時回 nil）。
func headTree(r *gogit.Repository) *object.Tree {
	head, err := r.Head()
	if err != nil {
		return nil
	}
	c, err := r.CommitObject(head.Hash())
	if err != nil {
		return nil
	}
	t, err := c.Tree()
	if err != nil {
		return nil
	}
	return t
}

func headHash(r *gogit.Repository) (plumbing.Hash, bool) {
	head, err := r.Head()
	if err != nil {
		return plumbing.ZeroHash, false
	}
	return head.Hash(), true
}

// resolveUpstream 取得 branch 的上游 ref（優先 branch.<b>.merge，其次 origin/<b>）。
func resolveUpstream(r *gogit.Repository, branch string) (plumbing.ReferenceName, bool) {
	if branch == "" || branch == "HEAD" {
		return "", false
	}
	if cfg, err := r.Config(); err == nil {
		if b, ok := cfg.Branches[branch]; ok && b.Remote != "" && b.Merge != "" {
			name := plumbing.NewRemoteReferenceName(b.Remote, b.Merge.Short())
			if _, err := r.Reference(name, true); err == nil {
				return name, true
			}
		}
	}
	name := plumbing.NewRemoteReferenceName("origin", branch)
	if _, err := r.Reference(name, true); err == nil {
		return name, true
	}
	return "", false
}

// ancestorSet 從 from 開始往上收集祖先 commit（含自己），最多 max 個。
func ancestorSet(r *gogit.Repository, from plumbing.Hash, max int) map[plumbing.Hash]struct{} {
	seen := make(map[plumbing.Hash]struct{}, 256)
	stack := []plumbing.Hash{from}
	for len(stack) > 0 && len(seen) < max {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		c, err := r.CommitObject(h)
		if err != nil {
			continue
		}
		for _, ph := range c.ParentHashes {
			if _, ok := seen[ph]; !ok {
				stack = append(stack, ph)
			}
		}
	}
	return seen
}

// aheadBehind 計算本地 HEAD 相對上游的 ahead / behind 數量。
func aheadBehind(r *gogit.Repository, upstream plumbing.ReferenceName) (int, int) {
	head, err := r.Head()
	if err != nil {
		return 0, 0
	}
	up, err := r.Reference(upstream, true)
	if err != nil {
		return 0, 0
	}
	if head.Hash() == up.Hash() {
		return 0, 0
	}
	const maxCommits = 50000
	headSet := ancestorSet(r, head.Hash(), maxCommits)
	upSet := ancestorSet(r, up.Hash(), maxCommits)
	ahead, behind := 0, 0
	for h := range headSet {
		if _, ok := upSet[h]; !ok {
			ahead++
		}
	}
	for h := range upSet {
		if _, ok := headSet[h]; !ok {
			behind++
		}
	}
	return ahead, behind
}

// loadStatus 在已開啟的 repo 上計算狀態（不含額外 open / recovery）。
func (c *Client) loadStatus(r *gogit.Repository, wt *gogit.Worktree, repoDir, repoFullName string, isPrivate bool) (model.GitStatusResponse, error) {
	st, _, err := c.loadStatusRaw(r, wt, repoDir, repoFullName, isPrivate)
	return st, err
}

// loadStatusRaw 同 loadStatus，並回傳 go-git 的原始 status（Commit 重用，避免整個工作樹再算一次）。
func (c *Client) loadStatusRaw(r *gogit.Repository, wt *gogit.Worktree, repoDir, repoFullName string, isPrivate bool) (model.GitStatusResponse, gogit.Status, error) {
	st := model.GitStatusResponse{
		RepoFullName: repoFullName,
		IsPrivate:    isPrivate,
		ChangedFiles: []model.GitChangedFile{},
		LargeFiles:   []model.GitLargeFile{},
	}

	if _, err := os.Stat(filepath.Join(repoDir, ".gitignore")); err == nil {
		st.HasGitIgnore = true
	}
	if !isPrivate {
		st.PrivateNotice = "警告：目前選擇的是非私人儲存庫（公開或組織內部可見），筆記內容推送後，遠端的公開訪客或同組織其他用戶都可能看到。"
	}

	st.Branch = currentBranch(r)

	if upRef, hasUp := resolveUpstream(r, st.Branch); hasUp {
		st.HasUpstream = true
		st.Ahead, st.Behind = aheadBehind(r, upRef)
	}

	rawStatus, err := wt.StatusWithOptions(gogit.StatusOptions{Strategy: gogit.Preload})
	if err != nil {
		return st, nil, err
	}

	tree := headTree(r)
	heads := loadHeadFiles(r, tree)
	idx, _ := r.Storer.Index()
	changes := make([]model.GitChangedFile, 0, len(rawStatus))
	for p, fs := range rawStatus {
		if isTrashPath(p) {
			continue
		}
		// Windows：index 與 HEAD 只差檔案模式（內容相同）不算變更
		if stagedModeOnlyChange(fs, p, heads, idx) {
			continue
		}
		status := classifyFileStatus(fs)
		if status == "" {
			continue
		}
		// CRLF 安全網：內容 hash 不同但正規化後相同時，不視為變更。
		// Windows 模式安全網：只有檔案模式不同（內容相同）時，不視為變更。
		if status == "modified" && fs.Staging == gogit.Unmodified && tree != nil {
			if modeOnlyChange(repoDir, heads, p) || eolOnlyChange(repoDir, tree, p) {
				continue
			}
		}
		changes = append(changes, model.GitChangedFile{
			Path:   filepath.ToSlash(p),
			Status: status,
		})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	st.ChangedFiles = changes
	st.Dirty = len(changes) > 0

	for _, ch := range changes {
		if ch.Status == "deleted" {
			continue
		}
		abs := filepath.Join(repoDir, filepath.FromSlash(ch.Path))
		if info, statErr := os.Stat(abs); statErr == nil && !info.IsDir() && info.Size() > MaxGitHubFileBytes {
			st.LargeFiles = append(st.LargeFiles, model.GitLargeFile{
				Path:      ch.Path,
				SizeBytes: info.Size(),
			})
		}
	}
	return st, rawStatus, nil
}

func classifyFileStatus(fs *gogit.FileStatus) string {
	switch {
	case fs.Staging == gogit.Untracked || fs.Worktree == gogit.Untracked:
		return "untracked"
	case fs.Staging == gogit.Deleted || fs.Worktree == gogit.Deleted:
		return "deleted"
	case fs.Staging == gogit.Renamed || fs.Worktree == gogit.Renamed:
		return "renamed"
	case fs.Staging == gogit.Added || fs.Worktree == gogit.Added:
		return "added"
	case fs.Staging == gogit.Unmodified && fs.Worktree == gogit.Unmodified:
		return ""
	default:
		return "modified"
	}
}

// eolOnlyChange 判斷工作樹檔案與 HEAD blob 是否只在 CRLF/LF 上不同。
func eolOnlyChange(repoDir string, tree *object.Tree, rel string) bool {
	f, err := tree.File(filepath.ToSlash(rel))
	if err != nil {
		return false
	}
	blobContent, err := f.Contents()
	if err != nil {
		return false
	}
	disk, err := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(rel)))
	if err != nil {
		return false
	}
	return eolEqualBytes(disk, []byte(blobContent))
}

func (c *Client) Status(ctx context.Context, repoDir, repoFullName string, isPrivate bool) (model.GitStatusResponse, error) {
	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return model.GitStatusResponse{RepoFullName: repoFullName, IsPrivate: isPrivate, ChangedFiles: []model.GitChangedFile{}, LargeFiles: []model.GitLargeFile{}}, err
	}
	return c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
}

func (c *Client) fetchInternal(ctx context.Context, r *gogit.Repository, auth *AuthOptions) error {
	rem, err := r.Remote("origin")
	if err != nil {
		return err
	}
	err = rem.FetchContext(ctx, &gogit.FetchOptions{
		RemoteName: "origin",
		Tags:       gogit.NoTags,
		Prune:      true,
		Force:      true,
		Auth:       authMethod(auth),
		CABundle:   caBundle(auth),
	})
	if err == nil || errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

func (c *Client) Fetch(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions) (model.GitStatusResponse, error) {
	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return model.GitStatusResponse{}, err
	}
	if err := c.fetchInternal(ctx, r, auth); err != nil {
		if isGitAuthError(err) {
			return model.GitStatusResponse{}, ErrGitAuthFailed
		}
		return model.GitStatusResponse{}, fmt.Errorf("git fetch failed: %s", redactSecret(err.Error(), auth))
	}
	return c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
}

// Commit 建立本地 commit（stage 所有非忽略變更）。
func (c *Client) Commit(ctx context.Context, repoDir, repoFullName string, isPrivate bool, message, authorName, authorEmail string, confirmLargeFiles bool) (model.GitCommitResponse, error) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return model.GitCommitResponse{}, fmt.Errorf("%w: 請輸入 Commit 訊息", ErrInvalidGitParam)
	}
	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return model.GitCommitResponse{}, err
	}
	st, rawStatus, err := c.loadStatusRaw(r, wt, repoDir, repoFullName, isPrivate)
	if err != nil {
		return model.GitCommitResponse{}, err
	}
	if !st.Dirty {
		return model.GitCommitResponse{}, ErrNothingToCommit
	}
	var warnings []string
	if len(st.LargeFiles) > 0 {
		for _, lf := range st.LargeFiles {
			warnings = append(warnings, fmt.Sprintf("%s (%.1f MB)", lf.Path, float64(lf.SizeBytes)/(1024*1024)))
		}
		if !confirmLargeFiles {
			return model.GitCommitResponse{Warnings: warnings, Status: st}, ErrLargeFileWarn
		}
	}

	tree := headTree(r)
	idx, err := r.Storer.Index()
	if err != nil {
		return model.GitCommitResponse{}, err
	}
	autoCRLF := repoAutoCRLF(repoDir)
	// Windows：內容同 HEAD、只差模式的條目先改回 HEAD 模式（100755），讓 commit 的 tree 保留原模式；
	// 這些條目不 stage（見下方 stagedModeOnlyChange）。
	heads := loadHeadFiles(r, tree)
	retargetIndexModesForCommit(idx, heads)
	for p, fs := range rawStatus {
		if isTrashPath(p) {
			continue
		}
		if stagedModeOnlyChange(fs, p, heads, idx) {
			continue
		}
		// Preload 會把 index 內未變更的節點也放進 map（且對含目錄的 repo 會多出
		// 去掉目錄前綴的假路徑），因此一律以分類結果為準、並確認檔案真的存在。
		status := classifyFileStatus(fs)
		if status == "" {
			continue
		}
		rel := filepath.ToSlash(p)
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		if status == "deleted" {
			_, _ = idx.Remove(rel)
			continue
		}
		if _, statErr := os.Lstat(abs); statErr != nil {
			continue
		}
		if status == "modified" && fs.Staging == gogit.Unmodified && tree != nil &&
			(modeOnlyChange(repoDir, heads, rel) || eolOnlyChange(repoDir, tree, rel)) {
			// 僅 EOL 或僅檔案模式差異：不 stage，避免把 CRLF blob 或 100644 推上遠端
			continue
		}
		if _, serr := stageWorktreeFile(repoDir, r, idx, rel, autoCRLF); serr != nil {
			return model.GitCommitResponse{}, fmt.Errorf("git add failed: %w", serr)
		}
	}
	// index 只寫一次（見 stageWorktreeFile 的說明）。
	if err := r.Storer.SetIndex(idx); err != nil {
		return model.GitCommitResponse{}, err
	}

	if authorName == "" {
		authorName = "WebNote User"
	}
	if authorEmail == "" {
		authorEmail = "webnote@users.noreply.local"
	}
	sig := &object.Signature{Name: authorName, Email: authorEmail, When: time.Now()}
	commitHash, err := wt.Commit(msg, &gogit.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		if errors.Is(err, gogit.ErrEmptyCommit) {
			return model.GitCommitResponse{}, ErrNothingToCommit
		}
		return model.GitCommitResponse{}, fmt.Errorf("git commit failed: %w", err)
	}

	// Windows：commit 前為了保留 100755 而改回 HEAD 模式的條目，這裡還原成磁碟模式，
	// 否則下面的 status 會失去 stat 快取、整個附件目錄重新 hash。失敗時下次 openRepo 會再試。
	_ = pinWindowsIndexModes(r)

	latest, err := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
	if err != nil {
		return model.GitCommitResponse{}, err
	}
	return model.GitCommitResponse{
		CommitSHA: commitHash.String()[:7],
		Warnings:  warnings,
		Status:    latest,
	}, nil
}

// Push 將目前分支推送到 origin。
func (c *Client) Push(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions) (model.GitPushResponse, error) {
	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return model.GitPushResponse{}, err
	}
	st, err := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
	if err != nil {
		return model.GitPushResponse{}, err
	}
	branch := st.Branch
	if branch == "" || branch == "HEAD" {
		return model.GitPushResponse{}, fmt.Errorf("%w: 目前不在任何分支上", ErrInvalidGitParam)
	}
	localHash, ok := headHash(r)
	if !ok {
		return model.GitPushResponse{}, ErrNothingToCommit
	}
	branchRef := plumbing.NewBranchReferenceName(branch)
	remoteRef := plumbing.NewBranchReferenceName(branch)

	po := &gogit.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec(fmt.Sprintf("%s:%s", branchRef, remoteRef))},
		Auth:       authMethod(auth),
		CABundle:   caBundle(auth),
	}
	if upRef, hasUp := resolveUpstream(r, branch); hasUp {
		if up, refErr := r.Reference(upRef, true); refErr == nil && up.Hash() != plumbing.ZeroHash {
			po.RequireRemoteRefs = []config.RefSpec{
				config.RefSpec(fmt.Sprintf("%s:%s", up.Hash(), remoteRef)),
			}
		}
	}

	rem, err := r.Remote("origin")
	if err != nil {
		return model.GitPushResponse{}, err
	}
	pushErr := rem.PushContext(ctx, po)
	if pushErr != nil && !errors.Is(pushErr, gogit.NoErrAlreadyUpToDate) {
		if isGitAuthError(pushErr) {
			return model.GitPushResponse{}, ErrGitAuthFailed
		}
		if errors.Is(pushErr, gogit.ErrForceNeeded) || isPushRejectedError(pushErr) {
			return model.GitPushResponse{}, ErrPushRejected
		}
		return model.GitPushResponse{}, fmt.Errorf("git push failed: %s", redactSecret(pushErr.Error(), auth))
	}

	// 更新本地 remote-tracking ref 與 upstream 設定（等同 push -u）
	_ = r.Storer.SetReference(plumbing.NewHashReference(
		plumbing.NewRemoteReferenceName("origin", branch), localHash))
	if cfg, cfgErr := r.Config(); cfgErr == nil {
		if cfg.Branches == nil {
			cfg.Branches = map[string]*config.Branch{}
		}
		cfg.Branches[branch] = &config.Branch{
			Name:   branch,
			Remote: "origin",
			Merge:  plumbing.NewBranchReferenceName(branch),
		}
		_ = r.SetConfig(cfg)
	}

	latest, err := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
	if err != nil {
		return model.GitPushResponse{}, err
	}
	return model.GitPushResponse{Status: latest}, nil
}

// filemodeToOS 將 git file mode 轉為檔案系統權限。
func filemodeToOS(m filemode.FileMode) os.FileMode {
	if m == filemode.Executable {
		return 0o755
	}
	return 0o644
}

// readBlobBytes 讀取 blob 內容。
func readBlobBytes(r *gogit.Repository, h plumbing.Hash) ([]byte, error) {
	blob, err := r.BlobObject(h)
	if err != nil {
		return nil, err
	}
	rd, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer rd.Close()
	return io.ReadAll(rd)
}

// storeBlob 將內容寫入 object store 並回傳 hash。
func storeBlob(r *gogit.Repository, data []byte) (plumbing.Hash, error) {
	obj := r.Storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write(data); err != nil {
		w.Close()
		return plumbing.ZeroHash, err
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return r.Storer.SetEncodedObject(obj)
}
