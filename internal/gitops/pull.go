package gitops

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/utils/merkletrie"
	"github.com/houzin/webnote/internal/merge3"
	"github.com/houzin/webnote/internal/model"
)

type PullOutcome struct {
	Response    model.GitPullResponse
	UpsertPaths []string
	DeletePaths []string
}

// Pull 先 fetch，再依 ahead/behind 決定 fast-forward 或三方合併。
func (c *Client) Pull(ctx context.Context, repoDir, repoFullName string, isPrivate bool, auth *AuthOptions, authorName, authorEmail string, autostash bool) (PullOutcome, error) {
	var outcome PullOutcome
	r, wt, err := c.openRepo(repoDir)
	if err != nil {
		return outcome, err
	}
	_ = c.recoverAutostash(repoDir, r, wt)

	if err := c.fetchInternal(ctx, r, auth); err != nil {
		if isGitAuthError(err) {
			return outcome, ErrGitAuthFailed
		}
		return outcome, fmt.Errorf("git fetch failed: %s", redactSecret(err.Error(), auth))
	}

	st, err := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
	if err != nil {
		return outcome, err
	}

	stashed := false
	if st.Dirty {
		if !autostash {
			return outcome, ErrDirtyWorktree
		}
		snap, snapErr := snapshotWorktree(repoDir, r, wt)
		if snapErr != nil {
			return outcome, fmt.Errorf("autostash failed: %w", snapErr)
		}
		stashed = snap != nil
		if st2, stErr := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate); stErr == nil {
			st = st2
		}
	}

	finish := func(strategy string, upToDate bool) (PullOutcome, error) {
		if stashed {
			conflicts, ups, del, rerr := restoreWorktree(repoDir, r, wt)
			if rerr != nil {
				return outcome, rerr
			}
			outcome.Response.Conflicts = append(outcome.Response.Conflicts, conflicts...)
			outcome.UpsertPaths = append(outcome.UpsertPaths, ups...)
			outcome.DeletePaths = append(outcome.DeletePaths, del...)
		}
		outcome.UpsertPaths = uniqueStrings(outcome.UpsertPaths)
		outcome.DeletePaths = uniqueStrings(outcome.DeletePaths)
		outcome.Response.UpToDate = upToDate
		outcome.Response.Strategy = strategy
		outcome.Response.Updated = append(append([]string{}, outcome.UpsertPaths...), outcome.DeletePaths...)
		if outcome.Response.Conflicts == nil {
			outcome.Response.Conflicts = []model.GitConflictCopy{}
		}
		latest, lerr := c.loadStatus(r, wt, repoDir, repoFullName, isPrivate)
		if lerr != nil {
			return outcome, lerr
		}
		outcome.Response.Status = latest
		return outcome, nil
	}

	upRef, hasUp := resolveUpstream(r, st.Branch)
	if !hasUp || st.Behind == 0 {
		return finish("none", true)
	}

	head, err := r.Head()
	if err != nil {
		if stashed {
			_, _, _, _ = restoreWorktree(repoDir, r, wt)
		}
		return outcome, err
	}
	oldHash := head.Hash()
	oldCommit, err := r.CommitObject(oldHash)
	if err != nil {
		return outcome, err
	}
	oldTree, err := oldCommit.Tree()
	if err != nil {
		return outcome, err
	}
	up, err := r.Reference(upRef, true)
	if err != nil {
		return outcome, err
	}
	theirsHash := up.Hash()

	if st.Behind > 0 && st.Ahead == 0 {
		// fast-forward：先建立 backup ref，再更新分支指標，最後只套用 diff 到工作樹。
		_ = c.snapshotHead(r, "pre-pull-ff")
		theirsCommit, cerr := r.CommitObject(theirsHash)
		if cerr != nil {
			return outcome, cerr
		}
		newTree, terr := theirsCommit.Tree()
		if terr != nil {
			return outcome, terr
		}
		if err := wt.Reset(&gogit.ResetOptions{Commit: theirsHash, Mode: gogit.MixedReset}); err != nil {
			return outcome, fmt.Errorf("fast-forward pull failed: %w", err)
		}
		if _, err := c.safeApplyTree(repoDir, r, oldTree, newTree); err != nil {
			return outcome, fmt.Errorf("fast-forward apply failed: %w", err)
		}
	} else {
		_ = c.snapshotHead(r, "pre-pull-merge")
		conflicts, merr := c.mergePull(repoDir, r, wt, oldHash, theirsHash, authorName, authorEmail)
		if merr != nil {
			return outcome, merr
		}
		outcome.Response.Conflicts = append(outcome.Response.Conflicts, conflicts...)
	}

	newHash, ok := headHash(r)
	if ok && newHash != oldHash {
		ups, del := diffTreePaths(r, oldHash, newHash)
		outcome.UpsertPaths = append(outcome.UpsertPaths, ups...)
		outcome.DeletePaths = append(outcome.DeletePaths, del...)
	}

	strategy := "fast-forward"
	if st.Ahead > 0 {
		strategy = "merge"
	}
	return finish(strategy, false)
}

// diffTreePaths 計算兩個 commit 之間的新增/修改與刪除路徑。
func diffTreePaths(r *gogit.Repository, oldHash, newHash plumbing.Hash) (upserts, deletes []string) {
	oldCommit, err := r.CommitObject(oldHash)
	if err != nil {
		return nil, nil
	}
	newCommit, err := r.CommitObject(newHash)
	if err != nil {
		return nil, nil
	}
	oldTree, err := oldCommit.Tree()
	if err != nil {
		return nil, nil
	}
	newTree, err := newCommit.Tree()
	if err != nil {
		return nil, nil
	}
	changes, err := object.DiffTree(oldTree, newTree)
	if err != nil {
		return nil, nil
	}
	for _, ch := range changes {
		act, err := ch.Action()
		if err != nil {
			continue
		}
		switch act {
		case merkletrie.Insert:
			upserts = append(upserts, ch.To.Name)
		case merkletrie.Delete:
			deletes = append(deletes, ch.From.Name)
		default:
			upserts = append(upserts, ch.To.Name)
		}
	}
	return upserts, deletes
}

func sameTreeEntry(a, b object.TreeEntry) bool {
	return a.Hash == b.Hash && a.Mode == b.Mode
}

// mergePull 以 merge-base 三方合併 ours/theirs，並建立雙親 merge commit。
func (c *Client) mergePull(repoDir string, r *gogit.Repository, wt *gogit.Worktree, oursHash, theirsHash plumbing.Hash, authorName, authorEmail string) ([]model.GitConflictCopy, error) {
	oursCommit, err := r.CommitObject(oursHash)
	if err != nil {
		return nil, err
	}
	theirsCommit, err := r.CommitObject(theirsHash)
	if err != nil {
		return nil, err
	}
	oursTree, err := oursCommit.Tree()
	if err != nil {
		return nil, err
	}
	theirsTree, err := theirsCommit.Tree()
	if err != nil {
		return nil, err
	}

	var baseTree *object.Tree
	if bases, bErr := oursCommit.MergeBase(theirsCommit); bErr == nil && len(bases) > 0 {
		baseTree, _ = bases[0].Tree()
	}
	baseMap, err := flattenTree(baseTree)
	if err != nil {
		return nil, err
	}
	oursMap, err := flattenTree(oursTree)
	if err != nil {
		return nil, err
	}
	theirsMap, err := flattenTree(theirsTree)
	if err != nil {
		return nil, err
	}

	pathSet := make(map[string]struct{}, len(oursMap)+len(theirsMap)+len(baseMap))
	for p := range baseMap {
		pathSet[p] = struct{}{}
	}
	for p := range oursMap {
		pathSet[p] = struct{}{}
	}
	for p := range theirsMap {
		pathSet[p] = struct{}{}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		if isTrashPath(p) {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)

	mergedMap := make(map[string]object.TreeEntry, len(oursMap)+len(theirsMap))
	var conflicts []model.GitConflictCopy
	now := time.Now()

	for _, p := range paths {
		b, hasBase := baseMap[p]
		o, hasOurs := oursMap[p]
		t, hasTheirs := theirsMap[p]

		if !hasOurs && !hasTheirs {
			continue
		}
		if hasOurs && hasTheirs && sameTreeEntry(o, t) {
			mergedMap[p] = o
			continue
		}
		if !hasOurs {
			if hasBase && sameTreeEntry(t, b) {
				continue // 本地刪除且遠端未改：保持刪除
			}
			mergedMap[p] = t
			continue
		}
		if !hasTheirs {
			if hasBase && sameTreeEntry(o, b) {
				continue // 遠端刪除且本地未改：跟隨刪除
			}
			mergedMap[p] = o
			continue
		}
		if hasBase && sameTreeEntry(o, b) {
			mergedMap[p] = t
			continue
		}
		if hasBase && sameTreeEntry(t, b) {
			mergedMap[p] = o
			continue
		}

		// 兩邊都改：嘗試行級三方合併
		var baseData []byte
		if hasBase {
			baseData, _ = readBlobBytes(r, b.Hash)
		}
		oursData, oursErr := readBlobBytes(r, o.Hash)
		theirsData, theirsErr := readBlobBytes(r, t.Hash)
		if oursErr == nil && theirsErr == nil {
			if res, mErr := merge3.Merge(baseData, oursData, theirsData, merge3.Options{}); mErr == nil && res.Clean {
				newHash, sErr := storeBlob(r, res.Content)
				if sErr != nil {
					return nil, sErr
				}
				mode := o.Mode
				if mode != filemode.Regular && mode != filemode.Executable {
					mode = filemode.Regular
				}
				mergedMap[p] = object.TreeEntry{Name: p, Mode: mode, Hash: newHash}
				continue
			}
		}

		// 衝突：遠端版留原路徑，本地版另存衝突副本
		mergedMap[p] = t
		copyRel := uniqueConflictRelPath(repoDir, p, now)
		for i := 2; ; i++ {
			if _, exists := mergedMap[copyRel]; !exists {
				break
			}
			copyRel = uniqueConflictRelPath(repoDir, p, now.Add(time.Duration(i)*time.Second))
		}
		mergedMap[copyRel] = object.TreeEntry{Name: copyRel, Mode: oursMode(o.Mode), Hash: o.Hash}
		conflicts = append(conflicts, model.GitConflictCopy{OriginalPath: p, ConflictPath: copyRel})
	}

	// 將 index 重設為 ours，再把合併結果套用到工作樹與 index。
	if err := wt.Reset(&gogit.ResetOptions{Commit: oursHash, Mode: gogit.MixedReset}); err != nil {
		return nil, err
	}
	idx, err := r.Storer.Index()
	if err != nil {
		return nil, err
	}
	if _, err := applyMaps(repoDir, r, idx, oursMap, mergedMap); err != nil {
		return nil, err
	}

	if authorName == "" {
		authorName = "WebNote User"
	}
	if authorEmail == "" {
		authorEmail = "webnote@users.noreply.local"
	}
	sig := &object.Signature{Name: authorName, Email: authorEmail, When: time.Now()}
	msg := fmt.Sprintf("Merge remote-tracking branch 'origin/%s'", strings.TrimSpace(branchNameOf(r)))
	if _, err := wt.Commit(msg, &gogit.CommitOptions{
		Author:            sig,
		Committer:         sig,
		Parents:           []plumbing.Hash{oursHash, theirsHash},
		AllowEmptyCommits: true,
	}); err != nil {
		return nil, fmt.Errorf("merge commit failed: %w", err)
	}
	return conflicts, nil
}

func oursMode(m filemode.FileMode) filemode.FileMode {
	if m == filemode.Executable || m == filemode.Symlink {
		return m
	}
	return filemode.Regular
}

func branchNameOf(r *gogit.Repository) string {
	if ref, err := r.Reference(plumbing.HEAD, false); err == nil && ref.Type() == plumbing.SymbolicReference {
		return ref.Target().Short()
	}
	return "HEAD"
}

// snapshotHead 建立 refs/webnote/backup/<時間>-<tag>（go-git 無 reflog 的救援機制）。
func (c *Client) snapshotHead(r *gogit.Repository, tag string) error {
	head, err := r.Head()
	if err != nil {
		return nil
	}
	stamp := time.Now().Format("20060102-150405")
	name := plumbing.ReferenceName("refs/webnote/backup/" + stamp + "-" + tag)
	if err := r.Storer.SetReference(plumbing.NewHashReference(name, head.Hash())); err != nil {
		return err
	}
	return pruneBackupRefs(r, 20)
}

func pruneBackupRefs(r *gogit.Repository, max int) error {
	refs, err := r.References()
	if err != nil {
		return err
	}
	var backups []*plumbing.Reference
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(string(ref.Name()), "refs/webnote/backup/") {
			backups = append(backups, ref)
		}
		return nil
	})
	sort.Slice(backups, func(i, j int) bool { return backups[i].Name() < backups[j].Name() })
	for len(backups) > max {
		_ = r.Storer.RemoveReference(backups[0].Name())
		backups = backups[1:]
	}
	return nil
}
