package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
	"github.com/houzin/webnote/internal/service"
)

// cloneEnv 是 clone 背景任務測試用的完整環境：mock Gitea、本機 bare repo 作為遠端、兩位用戶（alice / bob）。
type cloneEnv struct {
	t       *testing.T
	r       *gin.Engine
	srv     *httptest.Server
	wsMgr   *service.WorkspaceManager
	appDB   *appdb.DB
	authSvc *service.AuthService
	sseHub  *SSEHub

	aliceCookie *http.Cookie
	bobCookie   *http.Cookie

	mu       sync.Mutex
	gates    map[string]chan struct{} // repo 全名 -> 閘門；GetRepo 會阻塞到閘門關閉，用來讓任務「停在進行中」
	getCalls map[string]int           // repo 全名 -> GetRepo 呼叫次數（等同實際啟動的任務數）
}

func newCloneEnv(t *testing.T) *cloneEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	bareA := initTestBareRepo(t, "RepoANote")
	bareB := initTestBareRepo(t, "RepoBNote")
	bareBob := initTestBareRepo(t, "BobNote")
	brokenRemote := filepath.Join(t.TempDir(), "no-such-remote.git")

	env := &cloneEnv{t: t, gates: map[string]chan struct{}{}, getCalls: map[string]int{}}

	repoTable := map[string]struct {
		id    int
		clone string
	}{
		"alice/repo-a":      {1, bareA},
		"alice/repo-b":      {2, bareB},
		"alice/broken-repo": {3, brokenRemote},
		"bob/notes":         {4, bareBob},
	}
	repoJSON := func(full string) map[string]any {
		e := repoTable[full]
		return map[string]any{"id": e.id, "full_name": full, "name": filepath.Base(full), "private": true, "clone_url": e.clone, "default_branch": "main", "permissions": map[string]bool{"push": true}}
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := req.URL.Path
		switch {
		case p == "/login/oauth/access_token":
			_ = req.ParseForm()
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-" + strings.TrimPrefix(req.Form.Get("code"), "code-")})
		case p == "/api/v1/user":
			switch req.Header.Get("Authorization") {
			case "Bearer tok-alice":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1001, "login": "alice", "full_name": "Alice"})
			case "Bearer tok-bob":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1002, "login": "bob", "full_name": "Bob"})
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case p == "/api/v1/user/repos":
			var items []map[string]any
			prefix := "alice/"
			if req.Header.Get("Authorization") == "Bearer tok-bob" {
				prefix = "bob/"
			}
			for full := range repoTable {
				if strings.HasPrefix(full, prefix) {
					items = append(items, repoJSON(full))
				}
			}
			_ = json.NewEncoder(w).Encode(items)
		case strings.HasPrefix(p, "/api/v1/repos/"):
			full := strings.TrimPrefix(p, "/api/v1/repos/")
			if _, ok := repoTable[full]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			env.mu.Lock()
			env.getCalls[full]++
			gate := env.gates[full]
			env.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-req.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(repoJSON(full))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mock.Close)

	tmp := t.TempDir()
	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appDB.Close() })
	cipher, err := crypto.NewTokenCipher("clone-jobs-test-encryption-key-32b")
	if err != nil {
		t.Fatal(err)
	}
	pwDisabled := false
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir: filepath.Join(tmp, "users"), IdleTTLMinutes: 10, MaxRepoSizeMB: 500, MaxUserDiskMB: 1024,
			GitTimeoutSeconds: 30, MaxConcurrentClones: 2,
		},
		Vault: config.VaultConfig{IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"}},
		Auth: config.AuthConfig{
			Enabled: true, PasswordLoginEnabled: &pwDisabled, JWTSecret: "clone-jobs-test-jwt-secret",
			TokenTTLHours: 24, PublicBaseURL: "http://localhost:8080",
			Providers: []config.OAuthProviderConfig{{
				ID: "company-gitea", Type: "gitea", Name: "Company Gitea", BaseURL: mock.URL, InternalURL: mock.URL,
				ClientID: "cid", ClientSecret: "csec", Allow: config.AllowRule{Users: []string{"alice", "bob"}},
			}},
		},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private", TTLMinutes: 15},
	}
	reg, err := gitprovider.NewRegistry(cfg.Auth.Providers)
	if err != nil {
		t.Fatal(err)
	}
	env.appDB = appDB
	env.authSvc = service.NewMultiAuthService(cfg, appDB, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second, gitops.WithAllowFileProtocolForTest())
	env.sseHub = NewSSEHub()
	env.wsMgr = service.NewWorkspaceManager(cfg, appDB, env.authSvc, gitClient, env.sseHub.BroadcastForUser)
	env.wsMgr.SetSSEPublisher(env.sseHub.PublishForUser)
	// 清理順序（LIFO）：先放行所有閘門，再關閉 wsMgr（等待任務結束），最後關閉 mock
	t.Cleanup(env.wsMgr.Close)
	t.Cleanup(env.openAllGates)

	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return env.wsMgr.AcquireVault(context.Background(), uid)
	})
	env.r = gin.New()
	NewAPIHandler(env.authSvc, env.wsMgr, appDB, officeSvc, env.sseHub).RegisterRoutes(env.r)
	env.srv = httptest.NewServer(env.r)
	t.Cleanup(env.srv.Close)

	env.aliceCookie = env.login("code-alice")
	env.bobCookie = env.login("code-bob")
	return env
}

func (e *cloneEnv) login(code string) *http.Cookie {
	e.t.Helper()
	lw := httptest.NewRecorder()
	e.r.ServeHTTP(lw, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/login", nil))
	loc, _ := url.Parse(lw.Header().Get("Location"))
	var stateCookie *http.Cookie
	for _, ck := range lw.Result().Cookies() {
		if ck.Name == oauthStateCookie {
			stateCookie = ck
		}
	}
	cb := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/callback?code="+code+"&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	cb.AddCookie(stateCookie)
	cw := httptest.NewRecorder()
	e.r.ServeHTTP(cw, cb)
	for _, ck := range cw.Result().Cookies() {
		if ck.Name == sessionTokenCookie && ck.Value != "" {
			return ck
		}
	}
	e.t.Fatalf("login %s failed: %d %s", code, cw.Code, cw.Header().Get("Location"))
	return nil
}

func (e *cloneEnv) as(ck *http.Cookie) requestFn {
	return func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(ck)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		e.r.ServeHTTP(rec, req)
		return rec
	}
}

// gate 讓指定 repo 的 GetRepo 阻塞，回傳放行函式（可重複呼叫）。
func (e *cloneEnv) gate(repo string) func() {
	ch := make(chan struct{})
	e.mu.Lock()
	e.gates[repo] = ch
	e.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func (e *cloneEnv) openAllGates() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, ch := range e.gates {
		select {
		case <-ch:
		default:
			close(ch)
		}
		delete(e.gates, k)
	}
}

func (e *cloneEnv) calls(repo string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.getCalls[repo]
}

func decodeStart(t *testing.T, rec *httptest.ResponseRecorder) model.StartCloneJobResponse {
	t.Helper()
	var resp model.StartCloneJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode start response: %v body=%s", err, rec.Body.String())
	}
	return resp
}

// a. 同一用戶同時發起兩個不同 repo 的 clone，第二個回 409（含進行中任務 ID 與 repo 名稱）；
// 其他用戶不受影響；重新整理後可由 active 端點與 repos 清單查到進行中任務。
func TestCloneJobSecondDifferentRepoReturns409(t *testing.T) {
	env := newCloneEnv(t)
	alice, bob := env.as(env.aliceCookie), env.as(env.bobCookie)
	release := env.gate("alice/repo-a")

	first := startSelect(alice, "alice/repo-a")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first select expected 202, got %d %s", first.Code, first.Body.String())
	}
	firstResp := decodeStart(t, first)

	second := startSelect(alice, "alice/repo-b")
	if second.Code != http.StatusConflict {
		t.Fatalf("second select of a different repo expected 409, got %d %s", second.Code, second.Body.String())
	}
	var conflict struct {
		Code  string `json:"code"`
		JobID string `json:"jobId"`
		Repo  string `json:"repo"`
	}
	_ = json.Unmarshal(second.Body.Bytes(), &conflict)
	if conflict.Code != "CLONE_IN_PROGRESS" || conflict.JobID != firstResp.JobID || conflict.Repo != "alice/repo-a" {
		t.Fatalf("409 must carry active job id and repo, got %+v (want job %s)", conflict, firstResp.JobID)
	}
	if env.calls("alice/repo-b") != 0 {
		t.Fatal("rejected request must not start any work for repo-b")
	}

	// 刷新後：active 端點與 repos 清單都能看到進行中任務
	var state model.CloneJobsStateResponse
	_ = json.Unmarshal(alice(http.MethodGet, "/api/v1/workspace/clone-jobs/active", "").Body.Bytes(), &state)
	if state.Active == nil || state.Active.ID != firstResp.JobID {
		t.Fatalf("active endpoint should expose running job, got %+v", state)
	}
	var repos model.WorkspaceReposResponse
	_ = json.Unmarshal(alice(http.MethodGet, "/api/v1/workspace/repos", "").Body.Bytes(), &repos)
	if repos.ActiveCloneJob == nil || repos.ActiveCloneJob.ID != firstResp.JobID {
		t.Fatalf("repos list should include activeCloneJob, got %+v", repos.ActiveCloneJob)
	}

	// 另一個用戶不受 alice 的任務影響，且看不到 alice 的任務
	bobJob := selectAndWait(t, bob, "bob/notes")
	if bobJob.Status != model.CloneStatusDone {
		t.Fatalf("bob should be able to clone concurrently, got %+v", bobJob)
	}
	var bobState model.CloneJobsStateResponse
	_ = json.Unmarshal(bob(http.MethodGet, "/api/v1/workspace/clone-jobs/active", "").Body.Bytes(), &bobState)
	if bobState.Active != nil {
		t.Fatalf("bob must not see alice's active job: %+v", bobState.Active)
	}
	if rec := bob(http.MethodGet, "/api/v1/workspace/clone-jobs/"+firstResp.JobID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("bob querying alice's job must be 404, got %d", rec.Code)
	}

	release()
	if job := waitJob(t, alice, firstResp.JobID); job.Status != model.CloneStatusDone {
		t.Fatalf("first job should finish: %+v", job)
	}
	// 任務結束後同用戶即可發起下一個
	if job := selectAndWait(t, alice, "alice/repo-b"); job.Status != model.CloneStatusDone {
		t.Fatalf("repo-b should succeed after first job finished: %+v", job)
	}
}

// b. 同一 repo 重複請求為冪等：回傳同一任務，不建立第二個 clone。
func TestCloneJobSameRepoIsIdempotent(t *testing.T) {
	env := newCloneEnv(t)
	alice := env.as(env.aliceCookie)
	release := env.gate("alice/repo-a")

	r1 := decodeStart(t, startSelect(alice, "alice/repo-a"))
	rec2 := startSelect(alice, "alice/repo-a")
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("duplicate request expected 202, got %d %s", rec2.Code, rec2.Body.String())
	}
	r2 := decodeStart(t, rec2)
	if r1.Existing || !r2.Existing || r1.JobID != r2.JobID {
		t.Fatalf("expected same job id and existing=true on duplicate: %+v vs %+v", r1, r2)
	}

	release()
	job := waitJob(t, alice, r1.JobID)
	if job.Status != model.CloneStatusDone {
		t.Fatalf("job should complete: %+v", job)
	}
	if n := env.calls("alice/repo-a"); n != 1 {
		t.Fatalf("exactly one task must have run, repo lookups = %d", n)
	}
}

// c. 模擬 HTTP 請求端中斷（取消請求 context，連線關閉）後，clone 任務仍然完成。
func TestCloneJobSurvivesRequestContextCancel(t *testing.T) {
	env := newCloneEnv(t)
	release := env.gate("alice/repo-a")

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, env.srv.URL+"/api/v1/workspace/select", strings.NewReader(`{"repoFullName":"alice/repo-a"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(env.aliceCookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	var start model.StartCloneJobResponse
	_ = json.NewDecoder(resp.Body).Decode(&start)
	_ = resp.Body.Close()
	// 瀏覽器關閉 / 刷新：取消請求並關閉連線，同時任務仍卡在閘門上
	cancel()
	http.DefaultClient.CloseIdleConnections()
	time.Sleep(100 * time.Millisecond)

	alice := env.as(env.aliceCookie)
	var state model.CloneJobsStateResponse
	_ = json.Unmarshal(alice(http.MethodGet, "/api/v1/workspace/clone-jobs/active", "").Body.Bytes(), &state)
	if state.Active == nil || state.Active.ID != start.JobID {
		t.Fatalf("job must still be running after request canceled, got %+v", state)
	}

	release()
	job := waitJob(t, alice, start.JobID)
	if job.Status != model.CloneStatusDone || job.Workspace == nil {
		t.Fatalf("job must complete despite canceled request: %+v", job)
	}
	if rec := alice(http.MethodGet, "/api/v1/notes", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "RepoANote") {
		t.Fatalf("workspace should be usable after job: %d %s", rec.Code, rec.Body.String())
	}
}

// 本機已有可重用副本：POST /workspace/select 應同步 200（非長時間 pending 的 202 job）。
// 首次 Clone 仍走 202 + 背景任務。
func TestSelectReusableLocalReturns200Sync(t *testing.T) {
	env := newCloneEnv(t)
	alice := env.as(env.aliceCookie)

	// 首次：必須 202 異步 clone
	first := startSelect(alice, "alice/repo-a")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first clone expected 202, got %d %s", first.Code, first.Body.String())
	}
	firstJob := decodeStart(t, first)
	done := waitJob(t, alice, firstJob.JobID)
	if done.Status != model.CloneStatusDone || done.Workspace == nil {
		t.Fatalf("first clone should succeed: %+v", done)
	}
	if n := env.calls("alice/repo-a"); n != 1 {
		t.Fatalf("first clone should hit GetRepo once, got %d", n)
	}

	// 再選另一庫（首次仍 202）
	selectOK(t, alice, "alice/repo-b")

	beforeReuseCalls := env.calls("alice/repo-a")
	// 切回已 clone 的 repo-a：應同步 200 + reused，且不再打遠端 GetRepo
	rec := startSelect(alice, "alice/repo-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("reuse local expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var ws model.WorkspaceSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &ws); err != nil {
		t.Fatalf("decode WorkspaceSummary: %v", err)
	}
	if !ws.Reused || ws.RepoFullName != "alice/repo-a" {
		t.Fatalf("expected reused workspace alice/repo-a, got %+v", ws)
	}
	if env.calls("alice/repo-a") != beforeReuseCalls {
		t.Fatalf("reuse path must not call GetRepo again, before=%d after=%d", beforeReuseCalls, env.calls("alice/repo-a"))
	}
	// 不應留下進行中的 clone job
	var state model.CloneJobsStateResponse
	_ = json.Unmarshal(alice(http.MethodGet, "/api/v1/workspace/clone-jobs/active", "").Body.Bytes(), &state)
	if state.Active != nil {
		t.Fatalf("reuse path must not leave active clone job, got %+v", state.Active)
	}
}

// d. clone 失敗時只刪 .partial；既有工作副本（含未提交內容）保留且不變。
func TestCloneJobFailureKeepsExistingWorkingCopy(t *testing.T) {
	env := newCloneEnv(t)
	alice := env.as(env.aliceCookie)

	selectOK(t, alice, "alice/repo-a")
	claims, _ := env.authSvc.VerifySessionToken(env.aliceCookie.Value)
	conn, _ := env.appDB.GetConnectionByUserID(claims.UserID)
	repoADir, err := env.wsMgr.WorkspaceRepoDir(claims.UserID, conn.ID, "alice/repo-a")
	if err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(repoADir, "Precious.md")
	if err := os.WriteFile(precious, []byte("uncommitted work"), 0o644); err != nil {
		t.Fatal(err)
	}

	job := selectAndWait(t, alice, "alice/broken-repo")
	if job.Status != model.CloneStatusFailed || job.Error == "" {
		t.Fatalf("expected broken-repo to fail, got %+v", job)
	}
	if strings.Contains(job.Error, "tok-alice") {
		t.Fatalf("error message must not contain token: %s", job.Error)
	}

	brokenDir, _ := env.wsMgr.WorkspaceRepoDir(claims.UserID, conn.ID, "alice/broken-repo")
	for _, p := range []string{brokenDir, brokenDir + ".partial"} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("%s must not exist after failed clone, stat err=%v", p, statErr)
		}
	}
	raw, readErr := os.ReadFile(precious)
	if readErr != nil || string(raw) != "uncommitted work" {
		t.Fatalf("existing working copy must remain unchanged, got %q err=%v", raw, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(repoADir, "README.md")); statErr != nil {
		t.Fatalf("existing working copy files must remain: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Dir(repoADir))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".partial") {
			t.Fatalf("leftover partial directory: %s", e.Name())
		}
	}
	// repo-a 仍是目前啟用工作區
	if rec := alice(http.MethodGet, "/api/v1/notes", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "RepoANote") {
		t.Fatalf("active workspace should still be repo-a: %d %s", rec.Code, rec.Body.String())
	}
}

// g. SSE 事件按用戶隔離：用戶 A 的 clone 事件絕不推給用戶 B；A 自己能收到 clone_progress 與 clone_done。
func TestCloneJobSSEEventsAreIsolatedPerUser(t *testing.T) {
	env := newCloneEnv(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	openSSE := func(ck *http.Cookie) <-chan string {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, env.srv.URL+"/api/v1/events", nil)
		req.AddCookie(ck)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		lines := make(chan string, 64)
		go func() {
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				if line := sc.Text(); strings.HasPrefix(line, "data: ") {
					lines <- line
				}
			}
		}()
		select {
		case <-lines: // 初始 heartbeat
		case <-time.After(5 * time.Second):
			t.Fatal("no initial SSE heartbeat")
		}
		return lines
	}
	aliceSSE := openSSE(env.aliceCookie)
	bobSSE := openSSE(env.bobCookie)

	release := env.gate("alice/repo-a")
	start := decodeStart(t, startSelect(env.as(env.aliceCookie), "alice/repo-a"))
	release()

	sawProgress, sawDone := false, false
	deadline := time.After(15 * time.Second)
	for !sawDone {
		select {
		case line := <-aliceSSE:
			var msg model.SSEMessage
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &msg); err != nil {
				t.Fatalf("bad SSE payload: %v (%s)", err, line)
			}
			switch msg.Type {
			case "clone_progress":
				sawProgress = true
			case "clone_done":
				sawDone = true
				if !strings.Contains(line, start.JobID) || !strings.Contains(line, "alice/repo-a") {
					t.Fatalf("clone_done payload should carry job id and repo: %s", line)
				}
			case "clone_failed":
				t.Fatalf("unexpected clone_failed: %s", line)
			}
		case <-deadline:
			t.Fatalf("alice did not receive clone_done (progress seen=%v)", sawProgress)
		}
	}
	if !sawProgress {
		t.Fatal("alice should receive at least one clone_progress event")
	}

	// Bob 在同一時間內不得收到任何 clone 事件，也不得出現 alice 的資訊
	time.Sleep(300 * time.Millisecond)
	for {
		select {
		case line := <-bobSSE:
			if strings.Contains(line, "clone_") || strings.Contains(line, "alice") || strings.Contains(line, start.JobID) {
				t.Fatalf("SSE isolation broken, bob received: %s", line)
			}
		default:
			return
		}
	}
}
