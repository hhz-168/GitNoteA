package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/houzin/webnote/internal/model"
)

// 切換本機筆記庫的背景任務。
//
// 切換是「切回本機 → 搬移 Git 副本（可能跨磁碟、耗時）→ 重建索引」的組合流程；用同步請求
// 會讓前端卡住且無法顯示進度。這裡改成背景任務：立即回傳任務，透過 SSE `vault_switch_progress`
// 推送階段與百分比，前端據此顯示進度並在完成後重載。

// VaultSwitchStage 為切換階段。
type VaultSwitchStage string

const (
	VaultSwitchSwitching VaultSwitchStage = "switching_local" // 切回本機筆記庫
	VaultSwitchMoving    VaultSwitchStage = "moving"          // 搬移 Git 副本
	VaultSwitchIndexing  VaultSwitchStage = "indexing"        // 重建索引
	VaultSwitchDone      VaultSwitchStage = "done"
	VaultSwitchFailed    VaultSwitchStage = "failed"
)

// VaultSwitchJob 為切換任務的可序列化快照。
type VaultSwitchJob struct {
	ID      string           `json:"id"`
	Status  VaultSwitchStage `json:"status"`
	Percent int              `json:"percent"`
	Detail  string           `json:"detail"`
	Done    int              `json:"done"`
	Total   int              `json:"total"`
	Target  string           `json:"target"`
	Error   string           `json:"error,omitempty"`
}

type vaultSwitchJob struct {
	mu       sync.Mutex
	snapshot VaultSwitchJob
}

func (j *vaultSwitchJob) info() VaultSwitchJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snapshot
}

func (j *vaultSwitchJob) update(fn func(*VaultSwitchJob)) VaultSwitchJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn(&j.snapshot)
	return j.snapshot
}

// ErrVaultSwitchBusy 表示已有進行中的切換任務。
var ErrVaultSwitchBusy = errors.New("已有進行中的筆記庫切換，請稍候")

func (m *WorkspaceManager) vaultSwitching() bool {
	m.vaultSwitchMu.Lock()
	defer m.vaultSwitchMu.Unlock()
	if m.vaultSwitchJob == nil {
		return false
	}
	st := m.vaultSwitchJob.info().Status
	return st != VaultSwitchDone && st != VaultSwitchFailed
}

// StartVaultSwitch 啟動背景切換到 target 資料夾，立即回傳任務快照（對應 HTTP 202）。
func (m *WorkspaceManager) StartVaultSwitch(target string) (VaultSwitchJob, error) {
	if !m.Standalone() {
		return VaultSwitchJob{}, ErrLocalVaultNotStandalone
	}
	if samePath(m.LocalVaultPath(), target) {
		return VaultSwitchJob{}, ErrVaultSwitchSamePath
	}

	m.vaultSwitchMu.Lock()
	if m.vaultSwitchJob != nil {
		if m.vaultSwitchJob.info().Status != VaultSwitchDone && m.vaultSwitchJob.info().Status != VaultSwitchFailed {
			snap := m.vaultSwitchJob.info()
			m.vaultSwitchMu.Unlock()
			return snap, ErrVaultSwitchBusy
		}
	}
	job := &vaultSwitchJob{snapshot: VaultSwitchJob{
		ID:      "vswitch_" + time.Now().Format("20060102150405"),
		Status:  VaultSwitchSwitching,
		Percent: 2,
		Detail:  "準備切換",
		Target:  target,
	}}
	m.vaultSwitchJob = job
	m.vaultSwitchMu.Unlock()

	m.publishVaultSwitch(job.info())
	go m.runVaultSwitch(job, target)
	return job.info(), nil
}

// VaultSwitchStatus 回傳目前（或最後一次）切換任務；沒有則 ok=false。
func (m *WorkspaceManager) VaultSwitchStatus() (VaultSwitchJob, bool) {
	m.vaultSwitchMu.Lock()
	job := m.vaultSwitchJob
	m.vaultSwitchMu.Unlock()
	if job == nil {
		return VaultSwitchJob{}, false
	}
	return job.info(), true
}

// ErrVaultSwitchSamePath 表示目標與目前 vault 相同。
var ErrVaultSwitchSamePath = errors.New("目標資料夾與目前相同")

func (m *WorkspaceManager) runVaultSwitch(job *vaultSwitchJob, target string) {
	defer func() {
		if r := recover(); r != nil {
			snap := job.update(func(s *VaultSwitchJob) {
				s.Status = VaultSwitchFailed
				s.Error = "切換過程發生錯誤"
			})
			m.publishVaultSwitch(snap)
		}
	}()

	// 整包搬：把整個舊 vault（本機筆記＋所有 Git 副本）搬到新 vault，再重建索引。
	// 不需要先切回本機筆記庫。
	job.update(func(s *VaultSwitchJob) { s.Status = VaultSwitchMoving; s.Percent = 5; s.Detail = "搬移筆記庫內容" })
	progress := func(done, total int, current string) {
		snap := job.update(func(s *VaultSwitchJob) {
			s.Status = VaultSwitchMoving
			s.Done = done
			s.Total = total
			if current != "" {
				s.Detail = "搬移 " + current
			}
			if total > 0 {
				s.Percent = 10 + int(float64(done)/float64(total)*70) // 10%..80%
			}
		})
		m.publishVaultSwitch(snap)
	}
	indexing := func() {
		snap := job.update(func(s *VaultSwitchJob) { s.Status = VaultSwitchIndexing; s.Percent = 85; s.Detail = "重建索引" })
		m.publishVaultSwitch(snap)
	}
	if _, err := m.SwitchLocalVaultWithProgress(context.Background(), target, progress, indexing); err != nil {
		m.failVaultSwitch(job, err)
		return
	}

	snap := job.update(func(s *VaultSwitchJob) { s.Status = VaultSwitchDone; s.Percent = 100; s.Detail = "完成" })
	m.publishVaultSwitch(snap)
}

func (m *WorkspaceManager) failVaultSwitch(job *vaultSwitchJob, err error) {
	snap := job.update(func(s *VaultSwitchJob) {
		s.Status = VaultSwitchFailed
		s.Error = err.Error()
		s.Detail = err.Error()
	})
	m.publishVaultSwitch(snap)
}

func (m *WorkspaceManager) publishVaultSwitch(snap VaultSwitchJob) {
	if m.ssePublish == nil {
		return
	}
	m.ssePublish("local", model.SSEMessage{Type: "vault_switch_progress", Data: snap})
}
