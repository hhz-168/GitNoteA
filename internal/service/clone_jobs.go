package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
)

// SSE 事件類型（依用戶隔離推送）。
const (
	SSEEventCloneProgress = "clone_progress"
	SSEEventCloneDone     = "clone_done"
	SSEEventCloneFailed   = "clone_failed"
	// 切換本機筆記庫時，搬移 Git 副本的進度與完成事件。
	SSEEventVaultMoveProgress = "vault_move_progress"
	SSEEventVaultMoveDone     = "vault_move_done"
)

const (
	// cloneProgressMinInterval 為 clone_progress 事件的最小推送間隔（狀態切換與完成事件不受限）。
	cloneProgressMinInterval = 500 * time.Millisecond
	// cloneJobTimeout 為單一任務的總逾時。
	cloneJobTimeout = 60 * time.Minute
	// finishedJobRetention 為已完成任務的記憶體保留時間，供前端刷新後查詢結果。
	finishedJobRetention = 30 * time.Minute
)

// CloneBusyError 表示該用戶已有進行中的任務（且儲存庫不同），對應 HTTP 409。
type CloneBusyError struct {
	Job model.CloneJobInfo
}

func (e *CloneBusyError) Error() string {
	return fmt.Sprintf("已有進行中的 clone 任務（%s），請等待完成後再試", e.Job.RepoFullName)
}

// ErrCloneJobsClosed 表示服務正在關閉，不再接受新任務。
var ErrCloneJobsClosed = errors.New("服務正在關閉，無法建立新的 clone 任務")

// cloneJob 為記憶體中的任務狀態；所有欄位皆由 WorkspaceManager.jobMu 保護。
type cloneJob struct {
	id           string
	userID       string
	repoFullName string
	// branch 為本次 clone 指定的分支；空字串代表遠端預設分支。
	branch       string
	status       string
	percent      int
	detail       string
	errMsg       string
	errCode      string
	startedAt    time.Time
	finishedAt   time.Time
	workspace    *model.WorkspaceSummary

	lastPushAt      time.Time
	lastPushPercent int
	lastPushStatus  string
}

func (j *cloneJob) info() model.CloneJobInfo {
	out := model.CloneJobInfo{
		ID:           j.id,
		RepoFullName: j.repoFullName,
		Branch:       j.branch,
		Status:       j.status,
		Percent:      j.percent,
		Detail:       j.detail,
		Error:        j.errMsg,
		ErrorCode:    j.errCode,
		StartedAt:    j.startedAt.Format(time.RFC3339),
	}
	if !j.finishedAt.IsZero() {
		out.FinishedAt = j.finishedAt.Format(time.RFC3339)
	}
	if j.workspace != nil {
		ws := *j.workspace
		out.Workspace = &ws
	}
	return out
}

// SetSSEPublisher 設定可帶結構化資料的 SSE 發佈函式（依用戶隔離）。未設定時不推送 clone 事件，前端仍可輪詢。
func (m *WorkspaceManager) SetSSEPublisher(fn func(userID string, msg model.SSEMessage)) {
	m.jobMu.Lock()
	m.ssePublish = fn
	m.jobMu.Unlock()
}

func newCloneJobID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("job_%d", time.Now().UnixNano())
	}
	return "job_" + hex.EncodeToString(b[:])
}

// TrySelectReusableLocal 若本機已有可重用工作副本，則同步切換 active workspace 並回傳摘要（HTTP 200 快速路徑）。
// 回傳 ok=false 表示應改走 StartCloneJob（首次 clone 或進行中任務冪等接續）。
// 若該用戶已有「不同儲存庫」的進行中任務，回傳 *CloneBusyError（HTTP 409）。
func (m *WorkspaceManager) TrySelectReusableLocal(ctx context.Context, userID, repoFullName string) (ws *model.WorkspaceSummary, ok bool, err error) {
	if !m.GitAvailable() {
		return nil, false, gitops.ErrGitUnavailable
	}
	if err := gitprovider.ValidateRepoFullName(repoFullName); err != nil {
		return nil, false, err
	}
	if err := validateSafeID(userID); err != nil {
		return nil, false, ErrInvalidRelPath
	}
	repoFullName = strings.TrimSpace(repoFullName)

	m.jobMu.Lock()
	if m.jobsClosed {
		m.jobMu.Unlock()
		return nil, false, ErrCloneJobsClosed
	}
	if active, exists := m.activeJobs[userID]; exists {
		info := active.info()
		m.jobMu.Unlock()
		if strings.EqualFold(active.repoFullName, repoFullName) {
			// 同 repo 已有進行中任務：交給 StartCloneJob 冪等回傳，不在此同步切換
			return nil, false, nil
		}
		return nil, false, &CloneBusyError{Job: info}
	}
	m.jobMu.Unlock()

	if _, found := m.findReusableLocalWorkspace(ctx, userID, repoFullName); !found {
		return nil, false, nil
	}

	summary, selErr := m.selectAndClone(ctx, userID, repoFullName, "", nil)
	if selErr != nil {
		return nil, false, selErr
	}
	return summary, true, nil
}

// StartCloneJob 為用戶建立背景選庫 / clone 任務並立即回傳（任務在 goroutine 中執行，不綁定 HTTP request context）。
//   - 同一用戶同時只允許一個進行中的任務；
//   - 同一儲存庫的重複請求冪等：回傳既有任務（existing=true）；
//   - 不同儲存庫則回傳 *CloneBusyError（HTTP 409），其中帶有進行中任務資訊。
func (m *WorkspaceManager) StartCloneJob(userID, repoFullName, branch string) (model.CloneJobInfo, bool, error) {
	if !m.GitAvailable() {
		return model.CloneJobInfo{}, false, gitops.ErrGitUnavailable
	}
	if err := gitprovider.ValidateRepoFullName(repoFullName); err != nil {
		return model.CloneJobInfo{}, false, err
	}
	if err := validateSafeID(userID); err != nil {
		return model.CloneJobInfo{}, false, ErrInvalidRelPath
	}
	repoFullName = strings.TrimSpace(repoFullName)
	branch = strings.TrimSpace(branch)
	if branch != "" {
		if err := gitops.ValidateBranch(branch); err != nil {
			return model.CloneJobInfo{}, false, fmt.Errorf("%w: 分支名稱不合法", gitops.ErrInvalidGitParam)
		}
	}

	m.jobMu.Lock()
	if m.jobsClosed {
		m.jobMu.Unlock()
		return model.CloneJobInfo{}, false, ErrCloneJobsClosed
	}
	if active, ok := m.activeJobs[userID]; ok {
		info := active.info()
		m.jobMu.Unlock()
		if strings.EqualFold(active.repoFullName, repoFullName) {
			return info, true, nil
		}
		return info, true, &CloneBusyError{Job: info}
	}
	job := &cloneJob{
		id:           newCloneJobID(),
		userID:       userID,
		repoFullName: repoFullName,
		branch:       branch,
		status:       model.CloneStatusPreparing,
		startedAt:    time.Now(),
	}
	m.activeJobs[userID] = job
	m.jobsByID[job.id] = job
	m.jobWG.Add(1)
	info := job.info()
	m.jobMu.Unlock()

	m.publishJob(job.userID, SSEEventCloneProgress, info)
	go m.runCloneJob(job)
	return info, false, nil
}

func (m *WorkspaceManager) runCloneJob(job *cloneJob) {
	defer m.jobWG.Done()

	var (
		ws  *model.WorkspaceSummary
		err error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("clone job panic", "jobID", job.id, "panic", r)
				err = fmt.Errorf("clone 任務發生內部錯誤")
			}
		}()
		// 使用管理器自己的 context：HTTP request 取消（刷新 / 關閉瀏覽器）不會中斷 clone
		ctx, cancel := context.WithTimeout(m.baseCtx, cloneJobTimeout)
		defer cancel()
		ws, err = m.selectAndClone(ctx, job.userID, job.repoFullName, job.branch, func(status, detail string, percent int) {
			m.updateCloneJob(job, status, detail, percent)
		})
	}()
	m.finishCloneJob(job, ws, err)
}

// updateCloneJob 更新任務狀態，並依節流規則推送 clone_progress。
func (m *WorkspaceManager) updateCloneJob(job *cloneJob, status, detail string, percent int) {
	m.jobMu.Lock()
	if job.status == model.CloneStatusDone || job.status == model.CloneStatusFailed {
		m.jobMu.Unlock()
		return
	}
	statusChanged := job.status != status
	job.status = status
	if detail != "" || statusChanged {
		job.detail = detail
	}
	percentChanged := false
	if percent >= 0 && percent > job.percent {
		job.percent = percent
		percentChanged = true
	}
	now := time.Now()
	push := statusChanged ||
		(percentChanged && job.percent != job.lastPushPercent && now.Sub(job.lastPushAt) >= cloneProgressMinInterval)
	var info model.CloneJobInfo
	if push {
		job.lastPushAt = now
		job.lastPushPercent = job.percent
		job.lastPushStatus = job.status
		info = job.info()
	}
	m.jobMu.Unlock()

	if push {
		m.publishJob(job.userID, SSEEventCloneProgress, info)
	}
}

func (m *WorkspaceManager) finishCloneJob(job *cloneJob, ws *model.WorkspaceSummary, err error) {
	m.jobMu.Lock()
	job.finishedAt = time.Now()
	eventType := SSEEventCloneDone
	if err != nil {
		eventType = SSEEventCloneFailed
		job.status = model.CloneStatusFailed
		job.errMsg = err.Error()
		job.errCode = cloneErrorCode(err)
		slog.Warn("clone job failed", "jobID", job.id, "user", job.userID, "repo", job.repoFullName, "code", job.errCode, "err", err)
	} else {
		job.status = model.CloneStatusDone
		job.percent = 100
		job.workspace = ws
		slog.Info("clone job completed", "jobID", job.id, "user", job.userID, "repo", job.repoFullName)
	}
	if cur, ok := m.activeJobs[job.userID]; ok && cur == job {
		delete(m.activeJobs, job.userID)
	}
	m.lastJobs[job.userID] = job
	// 清理過期的已完成任務（保留最近結果供前端查詢）
	for id, j := range m.jobsByID {
		if !j.finishedAt.IsZero() && time.Since(j.finishedAt) > finishedJobRetention && m.lastJobs[j.userID] != j {
			delete(m.jobsByID, id)
		}
	}
	info := job.info()
	m.jobMu.Unlock()

	m.publishJob(job.userID, eventType, info)
}

func (m *WorkspaceManager) publishJob(userID, eventType string, info model.CloneJobInfo) {
	m.jobMu.Lock()
	pub := m.ssePublish
	m.jobMu.Unlock()
	if pub == nil {
		return
	}
	pub(userID, model.SSEMessage{
		Type:      eventType,
		Path:      info.RepoFullName,
		Timestamp: time.Now().Format(time.RFC3339),
		Data:      info,
	})
}

// ActiveCloneJob 回傳用戶目前進行中的任務快照（沒有則為 nil）。
func (m *WorkspaceManager) ActiveCloneJob(userID string) *model.CloneJobInfo {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	if j, ok := m.activeJobs[userID]; ok {
		info := j.info()
		return &info
	}
	return nil
}

// CloneJobsState 回傳用戶進行中與最近一次完成的任務。
func (m *WorkspaceManager) CloneJobsState(userID string) model.CloneJobsStateResponse {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	var resp model.CloneJobsStateResponse
	if j, ok := m.activeJobs[userID]; ok {
		info := j.info()
		resp.Active = &info
	}
	if j, ok := m.lastJobs[userID]; ok {
		info := j.info()
		resp.Last = &info
	}
	return resp
}

// GetCloneJob 依任務 ID 查詢；只能查詢自己的任務。
func (m *WorkspaceManager) GetCloneJob(userID, jobID string) (model.CloneJobInfo, bool) {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	j, ok := m.jobsByID[jobID]
	if !ok || j.userID != userID {
		return model.CloneJobInfo{}, false
	}
	return j.info(), true
}

// shutdownCloneJobs 停止接受新任務、取消進行中任務並等待其清理 .partial 後返回。
func (m *WorkspaceManager) shutdownCloneJobs() {
	m.jobMu.Lock()
	m.jobsClosed = true
	m.jobMu.Unlock()
	if m.baseCancel != nil {
		m.baseCancel()
	}
	m.jobWG.Wait()
}

// clonePhasePercent 將 git/go-git 回報的階段進度換算為單調遞增的整體百分比：
// 遠端準備（Enumerating/Counting/Compressing）佔 0~8、傳輸（Receiving objects）佔 8~85、
// 解析差異 85~95、寫入檔案 95~99。
//
// 注意：go-git 只會轉發遠端 counting/compressing 的 sideband 訊息，用戶端傳輸進度
// 由 gitops.trackCloneBytes 以 "Receiving objects" 名義回報，因此兩者都要納入換算。
func overallClonePercent(phase string, pct int) (int, bool) {
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	switch strings.ToLower(phase) {
	case "enumerating objects":
		return clamp(pct*2/100, 0, 2), true
	case "counting objects":
		return 2 + clamp(pct*3/100, 0, 3), true
	case "compressing objects":
		return 5 + clamp(pct*3/100, 0, 3), true
	case "receiving objects":
		return 8 + clamp(pct*77/100, 0, 77), true
	case "resolving deltas":
		return 85 + clamp(pct*10/100, 0, 10), true
	case "updating files", "updating working tree", "checkout":
		return 95 + clamp(pct*4/100, 0, 4), true
	default:
		return 0, false
	}
}

// clonePhaseLabel 將階段名稱轉為給使用者看的中文說明。
func clonePhaseLabel(phase string) string {
	switch strings.ToLower(phase) {
	case "enumerating objects":
		return "整理遠端物件"
	case "counting objects":
		return "統計物件數量"
	case "compressing objects":
		return "壓縮物件"
	case "receiving objects":
		return "接收資料"
	case "resolving deltas":
		return "解析差異"
	case "updating files", "updating working tree", "checkout":
		return "寫入檔案"
	default:
		return phase
	}
}

// cloneErrorCode 將錯誤轉為穩定的錯誤碼（與 HTTP 層 writeDomainError 的 code 一致）。
func cloneErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrReauthRequired):
		return "REAUTH_REQUIRED"
	case errors.Is(err, ErrPublicRepoForbidden):
		return "PUBLIC_REPO_FORBIDDEN"
	case errors.Is(err, ErrRepoNoPushPerm), errors.Is(err, gitprovider.ErrForbidden):
		return "FORBIDDEN"
	case errors.Is(err, ErrRepoTooLarge), errors.Is(err, gitops.ErrDiskQuotaExceed):
		return "QUOTA_EXCEEDED"
	case errors.Is(err, gitprovider.ErrRepoNotFound):
		return "NOT_FOUND"
	case errors.Is(err, ErrWorkspaceDirConflict):
		return "CONFLICT"
	case errors.Is(err, gitops.ErrGitUnavailable):
		return "GIT_UNAVAILABLE"
	case errors.Is(err, gitops.ErrUnsupportedRepoFormat):
		return "UNSUPPORTED_REPO"
	case errors.Is(err, ErrInvalidRelPath), errors.Is(err, gitprovider.ErrInvalidRepoName), errors.Is(err, gitops.ErrInvalidGitParam):
		return "INVALID_PATH"
	case errors.Is(err, gitops.ErrCloneRenameLocked):
		return "RENAME_LOCKED"
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	default:
		return "CLONE_FAILED"
	}
}

// partialResumeRetention 為「已下載完成但改名失敗」的 .partial 保留期：
// 期間內服務重啟不會清掉它，使用者重試即可直接改名完成，不必重新下載。
const partialResumeRetention = 7 * 24 * time.Hour

// CleanupStalePartials 掃描 <RootDir>/<uid>/repos/ 下（含其下一層 connection 目錄）殘留的 *.partial 暫存目錄並刪除。
// 只處理名稱明確以 .partial 結尾、為真實目錄（非符號連結）且位於 RootDir 內的項目；絕不碰正式工作副本。
// 例外：帶有 clone 完成標記且未超過 partialResumeRetention 的 .partial 會保留，
// 讓「改名被 Windows 檔案鎖擋住」的 clone 重試時能直接完成（見 gitops.ErrCloneRenameLocked）。
// 應在服務啟動、尚無任何 clone 任務時呼叫，回傳已清理的目錄數。
func (m *WorkspaceManager) CleanupStalePartials() int {
	root := m.cfg.Workspace.RootDir
	if root == "" {
		return 0
	}
	users, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	removed := 0
	tryRemove := func(p string) {
		if !strings.HasSuffix(p, gitops.PartialSuffix) || !isPathWithinRoot(root, p) {
			return
		}
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return
		}
		// 已下載完成、只差改名的暫存目錄：保留以便重試直接續用
		if marker, mErr := os.Stat(gitops.CloneCompleteMarkerPath(p)); mErr == nil && time.Since(marker.ModTime()) < partialResumeRetention {
			slog.Info("kept resumable partial clone directory", "path", p)
			return
		}
		if err := os.RemoveAll(p); err != nil {
			slog.Warn("failed to remove stale partial clone directory", "path", p, "err", err)
			return
		}
		slog.Info("removed stale partial clone directory", "path", p)
		removed++
	}
	for _, u := range users {
		if !u.IsDir() || strings.HasPrefix(u.Name(), ".") {
			continue
		}
		reposDir := filepath.Join(root, u.Name(), "repos")
		level1, err := os.ReadDir(reposDir)
		if err != nil {
			continue
		}
		for _, e1 := range level1 {
			p1 := filepath.Join(reposDir, e1.Name())
			if strings.HasSuffix(e1.Name(), gitops.PartialSuffix) {
				tryRemove(p1)
				continue
			}
			if !e1.IsDir() {
				continue
			}
			level2, err := os.ReadDir(p1)
			if err != nil {
				continue
			}
			for _, e2 := range level2 {
				if strings.HasSuffix(e2.Name(), gitops.PartialSuffix) {
					tryRemove(filepath.Join(p1, e2.Name()))
				}
			}
		}
	}

	// 單機模式：Git 副本改放 vault/repos/<conn>/<slug>，同步清理該處的 *.partial。
	if m.Standalone() {
		reposRoot := m.ReposRoot()
		if conns, rErr := os.ReadDir(reposRoot); rErr == nil {
			for _, c := range conns {
				if !c.IsDir() || strings.HasPrefix(c.Name(), ".") {
					continue
				}
				connDir := filepath.Join(reposRoot, c.Name())
				entries, eErr := os.ReadDir(connDir)
				if eErr != nil {
					continue
				}
				for _, e := range entries {
					if strings.HasSuffix(e.Name(), gitops.PartialSuffix) {
						// 自身仍在 reposRoot 內才允許刪（防穿越）。
						if isPathWithinRoot(reposRoot, filepath.Join(connDir, e.Name())) {
							tryRemoveIn(filepath.Join(connDir, e.Name()), reposRoot, &removed)
						}
					}
				}
			}
		}
	}
	return removed
}

// tryRemoveIn 與 CleanupStalePartials 內的 tryRemove 邏輯相同，但以指定根目錄做邊界檢查。
func tryRemoveIn(p, root string, removed *int) {
	if !strings.HasSuffix(p, gitops.PartialSuffix) || !isPathWithinRoot(root, p) {
		return
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return
	}
	if marker, mErr := os.Stat(gitops.CloneCompleteMarkerPath(p)); mErr == nil && time.Since(marker.ModTime()) < partialResumeRetention {
		slog.Info("kept resumable partial clone directory", "path", p)
		return
	}
	if err := os.RemoveAll(p); err != nil {
		slog.Warn("failed to remove stale partial clone directory", "path", p, "err", err)
		return
	}
	slog.Info("removed stale partial clone directory", "path", p)
	*removed++
}
