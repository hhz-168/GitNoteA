package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/model"
)

// requestFn 抽象各測試中的 doReq / doAuthReq（已綁定 cookie）。
type requestFn func(method, path, body string) *httptest.ResponseRecorder

// startSelect 送出 POST /workspace/select，回傳原始回應。
func startSelect(do requestFn, repo string) *httptest.ResponseRecorder {
	return do(http.MethodPost, "/api/v1/workspace/select", `{"repoFullName":"`+repo+`"}`)
}

// waitJob 輪詢 GET /workspace/clone-jobs/:id，直到任務完成或失敗。
func waitJob(t *testing.T, do requestFn, jobID string) model.CloneJobInfo {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		rec := do(http.MethodGet, "/api/v1/workspace/clone-jobs/"+jobID, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("query clone job %s failed: %d %s", jobID, rec.Code, rec.Body.String())
		}
		var job model.CloneJobInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatalf("decode clone job: %v", err)
		}
		if job.Status == model.CloneStatusDone || job.Status == model.CloneStatusFailed {
			return job
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("clone job %s did not finish in time", jobID)
	return model.CloneJobInfo{}
}

// selectAndWait 送出選庫請求（必須回 202），並等待背景任務完成。
// 僅用於「需要實際 clone」的場景；本機重用應改用 selectOK（會接受 200）。
func selectAndWait(t *testing.T, do requestFn, repo string) model.CloneJobInfo {
	t.Helper()
	rec := startSelect(do, repo)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("select %s expected 202, got %d %s", repo, rec.Code, rec.Body.String())
	}
	var resp model.StartCloneJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.JobID == "" {
		t.Fatalf("decode StartCloneJobResponse: %v body=%s", err, rec.Body.String())
	}
	return waitJob(t, do, resp.JobID)
}

// selectOK 選庫並要求成功，回傳工作區摘要。
// 本機可重用副本回 200（同步）；首次 Clone 回 202 後輪詢至完成。
func selectOK(t *testing.T, do requestFn, repo string) model.WorkspaceSummary {
	t.Helper()
	rec := startSelect(do, repo)
	switch rec.Code {
	case http.StatusOK:
		var ws model.WorkspaceSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &ws); err != nil || ws.RepoFullName == "" {
			t.Fatalf("decode WorkspaceSummary for %s: %v body=%s", repo, err, rec.Body.String())
		}
		return ws
	case http.StatusAccepted:
		var resp model.StartCloneJobResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.JobID == "" {
			t.Fatalf("decode StartCloneJobResponse: %v body=%s", err, rec.Body.String())
		}
		job := waitJob(t, do, resp.JobID)
		if job.Status != model.CloneStatusDone || job.Workspace == nil {
			t.Fatalf("select %s failed: status=%s code=%s err=%s", repo, job.Status, job.ErrorCode, job.Error)
		}
		return *job.Workspace
	default:
		t.Fatalf("select %s expected 200 or 202, got %d %s", repo, rec.Code, rec.Body.String())
		return model.WorkspaceSummary{}
	}
}
