package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func initTestBareRepo(t *testing.T, noteTitle string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "bare.git")
	seed := filepath.Join(tmp, "seed")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	_ = os.MkdirAll(bare, 0o755)
	run(bare, "init", "--bare", "--initial-branch=main")
	run(tmp, "clone", bare, seed)
	run(seed, "checkout", "-B", "main")
	_ = os.WriteFile(filepath.Join(seed, "README.md"), []byte("# "+noteTitle+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(seed, noteTitle+".md"), []byte("---\ntitle: "+noteTitle+"\n---\nhello "+noteTitle+"\n"), 0o644)
	run(seed, "add", "-A")
	run(seed, "-c", "user.name=Seed", "-c", "user.email=seed@local", "commit", "-m", "init")
	run(seed, "push", "-u", "origin", "main")
	return bare
}

func TestMultiTenantOAuthFlowIsolationAndGitSync(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bareA := initTestBareRepo(t, "AliceNote")
	bareB := initTestBareRepo(t, "BobNote")

	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login/oauth/access_token":
			_ = r.ParseForm()
			code := r.Form.Get("code")
			switch code {
			case "code-alice":
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-alice"})
			case "code-bob":
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-bob"})
			case "code-eve":
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-eve"})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case r.URL.Path == "/api/v1/user":
			switch r.Header.Get("Authorization") {
			case "Bearer tok-alice":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1001, "login": "alice", "full_name": "Alice"})
			case "Bearer tok-bob":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1002, "login": "bob", "full_name": "Bob"})
			case "Bearer tok-eve":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1003, "login": "eve", "full_name": "Eve"})
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case r.URL.Path == "/api/v1/user/repos":
			if r.Header.Get("Authorization") == "Bearer tok-alice" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": 1, "full_name": "alice/notes", "name": "notes", "private": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}},
					{"id": 2, "full_name": "alice/public-notes", "name": "public-notes", "private": false, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}},
					{"id": 4, "full_name": "alice/internal-notes", "name": "internal-notes", "private": false, "internal": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 3, "full_name": "bob/notes", "name": "notes", "private": true, "clone_url": bareB, "default_branch": "main", "permissions": map[string]bool{"push": true}},
			})
		case r.URL.Path == "/api/v1/repos/alice/notes":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "alice/notes", "name": "notes", "private": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		case r.URL.Path == "/api/v1/repos/alice/public-notes":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 2, "full_name": "alice/public-notes", "name": "public-notes", "private": false, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		case r.URL.Path == "/api/v1/repos/alice/internal-notes":
			// Gitea 組織內部（limited）儲存庫：private=false 且 internal=true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 4, "full_name": "alice/internal-notes", "name": "internal-notes", "private": false, "internal": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		case r.URL.Path == "/api/v1/repos/bob/notes":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 3, "full_name": "bob/notes", "name": "notes", "private": true, "clone_url": bareB, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockProvider.Close()

	tmp := t.TempDir()
	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()

	cipher, err := crypto.NewTokenCipher("integration-test-encryption-key-32")
	if err != nil {
		t.Fatal(err)
	}

	pwDisabled := false
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir:             filepath.Join(tmp, "users"),
			IdleTTLMinutes:      10,
			AllowPublicRepos:    false,
			MaxRepoSizeMB:       500,
			MaxUserDiskMB:       1024,
			GitTimeoutSeconds:   30,
			MaxConcurrentClones: 2,
		},
		Vault: config.VaultConfig{
			IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"},
		},
		Auth: config.AuthConfig{
			Enabled:              true,
			PasswordLoginEnabled: &pwDisabled,
			JWTSecret:            "handler-test-jwt-secret",
			TokenTTLHours:        24,
			PublicBaseURL:        "https://note.test",
			Providers: []config.OAuthProviderConfig{
				{
					ID:           "company-gitea",
					Type:         "gitea",
					Name:         "Company Gitea",
					BaseURL:      mockProvider.URL,
					InternalURL:  mockProvider.URL,
					ClientID:     "cid",
					ClientSecret: "csec",
					Allow:        config.AllowRule{Users: []string{"alice", "bob"}},
				},
			},
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			TTLMinutes:   15,
		},
	}

	reg, err := gitprovider.NewRegistry(cfg.Auth.Providers)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := service.NewMultiAuthService(cfg, appDB, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second, gitops.WithAllowFileProtocolForTest())
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	defer wsMgr.Close()
	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})

	r := gin.New()
	apiHandler := NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub)
	apiHandler.RegisterRoutes(r)

	// 1. /auth/providers 與停用帳密登入
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "company-gitea") {
		t.Fatalf("providers failed: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"houzin","password":"x"}`)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected password login disabled 403, got %d", w.Code)
	}

	// helper: 執行 OAuth 流程取得 session cookie
	oauthLogin := func(code string) (*http.Cookie, string) {
		lw := httptest.NewRecorder()
		r.ServeHTTP(lw, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/login", nil))
		if lw.Code != http.StatusFound {
			t.Fatalf("oauth login expected 302, got %d", lw.Code)
		}
		loc, _ := url.Parse(lw.Header().Get("Location"))
		state := loc.Query().Get("state")
		var stateCookie *http.Cookie
		for _, ck := range lw.Result().Cookies() {
			if ck.Name == oauthStateCookie {
				stateCookie = ck
			}
		}
		if stateCookie == nil || !stateCookie.Secure {
			t.Fatalf("expected Secure state cookie (https public_base_url), got %+v", stateCookie)
		}

		// 錯誤 state 必須拒絕
		badReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/callback?code="+code+"&state=wrong", nil)
		badReq.AddCookie(stateCookie)
		bw := httptest.NewRecorder()
		r.ServeHTTP(bw, badReq)
		if bw.Code != http.StatusFound || !strings.Contains(bw.Header().Get("Location"), "error=") {
			t.Fatalf("expected bad state redirect with error, got %d %s", bw.Code, bw.Header().Get("Location"))
		}

		cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/callback?code="+code+"&state="+url.QueryEscape(state), nil)
		cbReq.AddCookie(stateCookie)
		cw := httptest.NewRecorder()
		r.ServeHTTP(cw, cbReq)
		for _, ck := range cw.Result().Cookies() {
			if ck.Name == sessionTokenCookie && ck.Value != "" {
				return ck, cw.Header().Get("Location")
			}
		}
		return nil, cw.Header().Get("Location")
	}

	// 非白名單 eve 必須被拒
	if ck, loc := oauthLogin("code-eve"); ck != nil || !strings.Contains(loc, "error=") {
		t.Fatalf("expected non-whitelisted user eve rejected, ck=%v loc=%s", ck, loc)
	}

	aliceCookie, _ := oauthLogin("code-alice")
	bobCookie, _ := oauthLogin("code-bob")
	if aliceCookie == nil || bobCookie == nil {
		t.Fatal("expected alice and bob session cookies")
	}

	doAuthReq := func(ck *http.Cookie, method, path, body string, extraHeaders ...map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(ck)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, eh := range extraHeaders {
			for k, v := range eh {
				req.Header.Set(k, v)
			}
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 未選庫時呼叫筆記 API 應回傳 409 WORKSPACE_NOT_SELECTED
	if rec := doAuthReq(aliceCookie, http.MethodGet, "/api/v1/notes", ""); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 before selecting workspace, got %d %s", rec.Code, rec.Body.String())
	}

	aliceDo := func(method, path, body string) *httptest.ResponseRecorder {
		return doAuthReq(aliceCookie, method, path, body)
	}
	bobDo := func(method, path, body string) *httptest.ResponseRecorder {
		return doAuthReq(bobCookie, method, path, body)
	}

	// 公開儲存庫允許 Clone（前端會先提示內容公開風險），不再由後端拒絕
	selectOK(t, aliceDo, "alice/public-notes")
	selectOK(t, aliceDo, "alice/notes")

	// 組織內部（internal）與公開同級：可 Clone，僅由前端提示可見性風險（不再硬禁止）
	selectOK(t, aliceDo, "alice/internal-notes")
	// 儲存庫清單需把三種可見性分開呈現：internal 與 public 皆帶 visibilityWarning、無 blockedReason
	var visRepos model.WorkspaceReposResponse
	if rec := aliceDo(http.MethodGet, "/api/v1/workspace/repos", ""); rec.Code != http.StatusOK {
		t.Fatalf("list repos failed: %d %s", rec.Code, rec.Body.String())
	} else if err := json.Unmarshal(rec.Body.Bytes(), &visRepos); err != nil {
		t.Fatal(err)
	}
	gotVis := map[string]model.RemoteRepoInfo{}
	for _, it := range visRepos.Items {
		gotVis[it.FullName] = it
	}
	if v := gotVis["alice/notes"]; v.Visibility != "private" || !v.Private || v.BlockedReason != "" || v.VisibilityWarning != "" {
		t.Fatalf("private repo mapping wrong: %+v", v)
	}
	if v := gotVis["alice/public-notes"]; v.Visibility != "public" || v.Private || v.BlockedReason != "" || !strings.Contains(v.VisibilityWarning, "公開") {
		t.Fatalf("public repo must be allowed with visibility warning: %+v", v)
	}
	if v := gotVis["alice/internal-notes"]; v.Visibility != "internal" || v.Private || v.BlockedReason != "" || !strings.Contains(v.VisibilityWarning, "組織內部") {
		t.Fatalf("internal repo must be allowed (no block) with visibility warning: %+v", v)
	}

	// Alice 選擇 alice/notes；Bob 選擇 bob/notes
	selectOK(t, aliceDo, "alice/notes")
	selectOK(t, bobDo, "bob/notes")

	// 2. 各自只能讀到自己的筆記
	aliceNotes := doAuthReq(aliceCookie, http.MethodGet, "/api/v1/notes", "")
	bobNotes := doAuthReq(bobCookie, http.MethodGet, "/api/v1/notes", "")
	if !strings.Contains(aliceNotes.Body.String(), "AliceNote") || strings.Contains(aliceNotes.Body.String(), "BobNote") {
		t.Fatalf("alice saw unexpected notes: %s", aliceNotes.Body.String())
	}
	if !strings.Contains(bobNotes.Body.String(), "BobNote") || strings.Contains(bobNotes.Body.String(), "AliceNote") {
		t.Fatalf("bob saw unexpected notes: %s", bobNotes.Body.String())
	}

	// 3. 每用戶私密區 PIN 設定與跨用戶 Private Token 隔離
	setupAlice := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/auth/private/setup", `{"pin":"1111"}`)
	if setupAlice.Code != http.StatusOK {
		t.Fatalf("alice pin setup failed: %d %s", setupAlice.Code, setupAlice.Body.String())
	}
	var alicePT model.PrivateUnlockResponse
	_ = json.Unmarshal(setupAlice.Body.Bytes(), &alicePT)

	// Alice 建立私密筆記
	if rec := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/notes", `{"notebook":"_private","title":"SecretA","content":"top secret a"}`, map[string]string{"X-Private-Token": alicePT.PrivateToken}); rec.Code != http.StatusCreated {
		t.Fatalf("alice create private note failed: %d %s", rec.Code, rec.Body.String())
	}
	// Bob 先設定自己的 PIN，然後嘗試拿 Alice 的 X-Private-Token 去讀 Bob 的 _private -> 必須拒絕
	_ = doAuthReq(bobCookie, http.MethodPost, "/api/v1/auth/private/setup", `{"pin":"2222"}`)
	if rec := doAuthReq(bobCookie, http.MethodGet, "/api/v1/notes/detail?path=_private/SecretA.md", "", map[string]string{"X-Private-Token": alicePT.PrivateToken}); rec.Code != http.StatusForbidden {
		t.Fatalf("bob using alice private token must be 403 PRIVATE_LOCKED, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. SSE 隔離測試：Alice 的 SSE 事件絕不可推播給 Bob
	srv := httptest.NewServer(r)
	defer srv.Close()

	ctxSSE, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()
	bobReq, _ := http.NewRequestWithContext(ctxSSE, http.MethodGet, srv.URL+"/api/v1/events", nil)
	bobReq.AddCookie(bobCookie)
	bobSSEResp, err := http.DefaultClient.Do(bobReq)
	if err != nil {
		t.Fatal(err)
	}
	defer bobSSEResp.Body.Close()

	bobLines := make(chan string, 10)
	go func() {
		sc := bufio.NewScanner(bobSSEResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				bobLines <- line
			}
		}
	}()
	// 等初始 heartbeat
	<-bobLines

	// 對 Alice 觸發 SSE 廣播，並對 Bob 觸發另一個事件
	aliceClaims, _ := authSvc.VerifySessionToken(aliceCookie.Value)
	bobClaims, _ := authSvc.VerifySessionToken(bobCookie.Value)
	sseHub.BroadcastForUser(aliceClaims.UserID, "note_updated", "alice-secret.md")
	sseHub.BroadcastForUser(bobClaims.UserID, "note_updated", "bob-own.md")

	gotLine := <-bobLines
	if strings.Contains(gotLine, "alice-secret.md") || !strings.Contains(gotLine, "bob-own.md") {
		t.Fatalf("SSE isolation broken! Bob received: %s", gotLine)
	}

	// 5. Alice 手動 Commit + Push 到 bareA
	if rec := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/notes", `{"title":"ManualSync","content":"manual git"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create note failed: %d", rec.Code)
	}
	stRec := doAuthReq(aliceCookie, http.MethodGet, "/api/v1/workspace/status", "")
	if stRec.Code != http.StatusOK || !strings.Contains(stRec.Body.String(), "ManualSync.md") {
		t.Fatalf("expected ManualSync.md in git status, got %d %s", stRec.Code, stRec.Body.String())
	}
	commitRec := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/workspace/commit", `{"message":"add manual sync note"}`)
	if commitRec.Code != http.StatusOK {
		t.Fatalf("commit failed: %d %s", commitRec.Code, commitRec.Body.String())
	}
	pushRec := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/workspace/push", "")
	if pushRec.Code != http.StatusOK {
		t.Fatalf("push failed: %d %s", pushRec.Code, pushRec.Body.String())
	}

	// 6. 斷開連接：刪除 token 且使現有 session 立即失效，但本地工作副本仍在磁碟
	discRec := doAuthReq(aliceCookie, http.MethodPost, "/api/v1/workspace/disconnect", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("disconnect failed: %d %s", discRec.Code, discRec.Body.String())
	}
	if afterDisc := doAuthReq(aliceCookie, http.MethodGet, "/api/v1/notes", ""); afterDisc.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after disconnect, got %d", afterDisc.Code)
	}
	aliceWS, err := appDB.GetWorkspaceByUserID(aliceClaims.UserID)
	if err != nil {
		t.Fatalf("workspace record should stay after disconnect: %v", err)
	}
	aliceRepoPath := filepath.Join(aliceWS.LocalPath, "ManualSync.md")
	if _, err := os.Stat(aliceRepoPath); err != nil {
		t.Fatalf("local working copy should stay intact after disconnect: %v", err)
	}
}

func TestLocalModeRegressionCompatibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	vaultDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(vaultDir, "LocalNote.md"), []byte("---\ntitle: LocalNote\n---\nlocal body\n"), 0o644)

	cfg := config.Config{
		Vault: config.VaultConfig{
			Path:       vaultDir,
			IgnoreDirs: []string{".git", ".trash", "attachments"},
		},
		Index: config.IndexConfig{
			DBPath: filepath.Join(t.TempDir(), "index.db"),
		},
		Auth: config.AuthConfig{
			Enabled:       true,
			Username:      "houzin",
			Password:      "houzin123",
			Admins:        []string{"houzin"},
			JWTSecret:     "local-regression-secret",
			TokenTTLHours: 24,
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			PIN:          "888888",
			TTLMinutes:   15,
		},
	}

	authSvc := service.NewAuthService(cfg)
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, nil, authSvc, gitops.NewClient("", 10*time.Second), sseHub.BroadcastForUser)
	if err := wsMgr.Start(context.Background()); err != nil {
		t.Fatalf("local WorkspaceManager Start failed: %v", err)
	}
	defer wsMgr.Close()

	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})
	r := gin.New()
	NewAPIHandler(authSvc, wsMgr, nil, officeSvc, sseHub).RegisterRoutes(r)

	// 1. Providers 應回傳空 providers 且 passwordLoginEnabled=true
	pw := httptest.NewRecorder()
	r.ServeHTTP(pw, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	if !strings.Contains(pw.Body.String(), `"passwordLoginEnabled":true`) {
		t.Fatalf("unexpected providers response: %s", pw.Body.String())
	}

	// 2. 帳密登入（須為管理員身分）
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"username":"houzin","password":"houzin123"}`)))
	if lw.Code != http.StatusOK {
		t.Fatalf("local login failed: %d %s", lw.Code, lw.Body.String())
	}
	var loginResp model.LoginResponse
	_ = json.Unmarshal(lw.Body.Bytes(), &loginResp)

	// 3. 讀取本地筆記庫
	nw := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notes", nil)
	req.Header.Set("Authorization", "Bearer "+loginResp.Token)
	r.ServeHTTP(nw, req)
	if nw.Code != http.StatusOK || !strings.Contains(nw.Body.String(), "LocalNote") {
		t.Fatalf("local notes list failed: %d %s", nw.Code, nw.Body.String())
	}
}

func TestOAuthFirstLoginAuthCheckAndStaleBearerFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mockGitea := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "code-first-login" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "gitea-tok-123",
				"refresh_token": "gitea-ref-456",
				"expires_in":    3600,
			})
		case "/api/v1/user":
			if r.Header.Get("Authorization") != "Bearer gitea-tok-123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         1,
				"login":      "houzin",
				"full_name":  "",
				"email":      "houzin@example.com",
				"avatar_url": "http://192.168.8.8:30009/avatar/test",
			})
		case "/api/v1/user/repos":
			if r.Header.Get("Authorization") != "Bearer gitea-tok-123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             10,
					"full_name":      "houzin/my-notes",
					"name":           "my-notes",
					"private":        true,
					"clone_url":      "http://192.168.8.8:30009/houzin/my-notes.git",
					"default_branch": "main",
					"permissions":    map[string]bool{"push": true},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockGitea.Close()

	tmp := t.TempDir()
	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()

	cipher, err := crypto.NewTokenCipher("first-login-test-encryption-key-32")
	if err != nil {
		t.Fatal(err)
	}

	pwEnabled := true
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir:             filepath.Join(tmp, "users"),
			IdleTTLMinutes:      10,
			AllowPublicRepos:    false,
			MaxRepoSizeMB:       500,
			MaxUserDiskMB:       1024,
			GitTimeoutSeconds:   30,
			MaxConcurrentClones: 2,
		},
		Vault: config.VaultConfig{
			Path:       tmp,
			IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"},
		},
		Index: config.IndexConfig{
			DBPath: filepath.Join(tmp, "index.db"),
		},
		Auth: config.AuthConfig{
			Enabled:              true,
			PasswordLoginEnabled: &pwEnabled,
			Username:             "houzin",
			Password:             "houzin123",
			JWTSecret:            "first-login-jwt-secret",
			TokenTTLHours:        24,
			PublicBaseURL:        "http://localhost:8080",
			Providers: []config.OAuthProviderConfig{
				{
					ID:           "company-gitea",
					Type:         "gitea",
					Name:         "公司 Gitea",
					BaseURL:      mockGitea.URL,
					InternalURL:  mockGitea.URL,
					ClientID:     "cid",
					ClientSecret: "csec",
					Allow:        config.AllowRule{Any: true},
				},
			},
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			PIN:          "888888",
			TTLMinutes:   15,
		},
	}

	reg, err := gitprovider.NewRegistry(cfg.Auth.Providers)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := service.NewMultiAuthService(cfg, appDB, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second)
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	defer wsMgr.Close()
	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})

	r := gin.New()
	NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub).RegisterRoutes(r)

	// 先模擬先前本機帳密登入留下的 local JWT（須為管理員身分才可本機登入）
	localTok, _, err := authSvc.Login("admin", "admin")
	if err != nil {
		t.Fatalf("local login failed: %v", err)
	}

	// 1. 開始 OAuth 登入（HTTP localhost 下 Cookie 不應設 Secure，且 SameSite=Lax）
	loginRec := httptest.NewRecorder()
	r.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/auth/oauth/company-gitea/login", nil))
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from oauth login, got %d", loginRec.Code)
	}
	loc, err := url.Parse(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("invalid redirect location: %v", err)
	}
	state := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, ck := range loginRec.Result().Cookies() {
		if ck.Name == oauthStateCookie {
			stateCookie = ck
		}
	}
	if stateCookie == nil || stateCookie.Secure || !stateCookie.HttpOnly || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected oauth state cookie for http://localhost: %+v", stateCookie)
	}

	// 2. OAuth Callback 成功：設 webnote_token Cookie 並 302 導回 /
	cbReq := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/auth/oauth/company-gitea/callback?code=code-first-login&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	r.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got %d %s", cbRec.Code, cbRec.Header().Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, ck := range cbRec.Result().Cookies() {
		if ck.Name == sessionTokenCookie && ck.Value != "" {
			sessionCookie = ck
		}
	}
	if sessionCookie == nil || sessionCookie.Secure || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected session cookie for http://localhost: %+v", sessionCookie)
	}

	// 3. 僅帶 OAuth Cookie 呼叫 /auth/check：應回 authenticated=true, mode=oauth, hasWorkspace=false
	checkWith := func(authHeader string) model.AuthCheckResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/auth/check", nil)
		req.AddCookie(sessionCookie)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("auth/check expected 200, got %d %s", rec.Code, rec.Body.String())
		}
		var resp model.AuthCheckResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode auth/check: %v", err)
		}
		return resp
	}

	stClean := checkWith("")
	if !stClean.Authenticated || stClean.Mode != "oauth" || stClean.HasWorkspace || stClean.Login != "houzin" || stClean.Provider == nil || stClean.Provider.ID != "company-gitea" {
		t.Fatalf("unexpected clean auth/check response: %+v", stClean)
	}

	// 4. 同時帶有效 OAuth Cookie 與過期/無效的殘留 Bearer（模擬瀏覽器 localStorage 殘留舊 token）
	stStale := checkWith("Bearer stale.invalid.jwt")
	if !stStale.Authenticated || stStale.Mode != "oauth" || stStale.HasWorkspace {
		t.Fatalf("stale Bearer header should not override valid OAuth session cookie, got: %+v", stStale)
	}

	// 5. 同時帶有效 OAuth Cookie 與舊的 local Bearer：新簽發的 HttpOnly Cookie 應優先
	stOldLocal := checkWith("Bearer " + localTok)
	if !stOldLocal.Authenticated || stOldLocal.Mode != "oauth" || stOldLocal.HasWorkspace {
		t.Fatalf("fresh OAuth cookie should take precedence over old local Bearer token, got: %+v", stOldLocal)
	}

	// 6. 受保護端點 /workspace/repos 同時帶有效 OAuth Cookie 與無效 Bearer 也應成功回傳可寫儲存庫清單
	repoReq := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/workspace/repos", nil)
	repoReq.AddCookie(sessionCookie)
	repoReq.Header.Set("Authorization", "Bearer stale.invalid.jwt")
	repoRec := httptest.NewRecorder()
	r.ServeHTTP(repoRec, repoReq)
	if repoRec.Code != http.StatusOK || !strings.Contains(repoRec.Body.String(), "houzin/my-notes") {
		t.Fatalf("expected 200 repo list with valid OAuth cookie + stale Bearer, got %d %s", repoRec.Code, repoRec.Body.String())
	}
}

func TestWorkspaceSwitchPreservesUncommittedNotes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bareA := initTestBareRepo(t, "RepoANote")
	bareB := initTestBareRepo(t, "RepoBNote")

	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-alice"})
		case "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1001, "login": "alice", "full_name": "Alice"})
		case "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "full_name": "alice/repo-a", "name": "repo-a", "private": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}},
				{"id": 2, "full_name": "alice/repo-b", "name": "repo-b", "private": true, "clone_url": bareB, "default_branch": "main", "permissions": map[string]bool{"push": true}},
			})
		case "/api/v1/repos/alice/repo-a":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "alice/repo-a", "name": "repo-a", "private": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		case "/api/v1/repos/alice/repo-b":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 2, "full_name": "alice/repo-b", "name": "repo-b", "private": true, "clone_url": bareB, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockProvider.Close()

	tmp := t.TempDir()
	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()

	cipher, err := crypto.NewTokenCipher("switch-test-encryption-key-32-bytes")
	if err != nil {
		t.Fatal(err)
	}
	pwDisabled := false
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir:             filepath.Join(tmp, "users"),
			IdleTTLMinutes:      10,
			AllowPublicRepos:    false,
			MaxRepoSizeMB:       500,
			MaxUserDiskMB:       1024,
			GitTimeoutSeconds:   30,
			MaxConcurrentClones: 2,
		},
		Vault: config.VaultConfig{
			IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"},
		},
		Auth: config.AuthConfig{
			Enabled:              true,
			PasswordLoginEnabled: &pwDisabled,
			JWTSecret:            "switch-test-jwt-secret",
			TokenTTLHours:        24,
			PublicBaseURL:        "http://localhost:8080",
			Providers: []config.OAuthProviderConfig{
				{
					ID:           "company-gitea",
					Type:         "gitea",
					Name:         "Company Gitea",
					BaseURL:      mockProvider.URL,
					InternalURL:  mockProvider.URL,
					ClientID:     "cid",
					ClientSecret: "csec",
					Allow:        config.AllowRule{Users: []string{"alice"}},
				},
			},
		},
		PrivateZone: config.PrivateZoneConfig{
			Enabled:      true,
			FolderPrefix: "_private",
			TTLMinutes:   15,
		},
	}

	reg, err := gitprovider.NewRegistry(cfg.Auth.Providers)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := service.NewMultiAuthService(cfg, appDB, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second, gitops.WithAllowFileProtocolForTest())
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	defer wsMgr.Close()
	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})
	r := gin.New()
	NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub).RegisterRoutes(r)

	// OAuth 登入 Alice
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/login", nil))
	loc, _ := url.Parse(lw.Header().Get("Location"))
	state := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, ck := range lw.Result().Cookies() {
		if ck.Name == oauthStateCookie {
			stateCookie = ck
		}
	}
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/callback?code=code-alice&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, cbReq)
	var sessionCookie *http.Cookie
	for _, ck := range cw.Result().Cookies() {
		if ck.Name == sessionTokenCookie && ck.Value != "" {
			sessionCookie = ck
		}
	}
	if sessionCookie == nil {
		t.Fatal("missing session cookie")
	}

	doReq := func(method, targetPath, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, targetPath, strings.NewReader(body))
		req.AddCookie(sessionCookie)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. 選 repo A
	selectOK(t, doReq, "alice/repo-a")

	// 2. 新增筆記（不 commit / push）
	if rec := doReq(http.MethodPost, "/api/v1/notes", `{"title":"UncommittedNoteA","content":"keep me safe"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create note in repo-a failed: %d %s", rec.Code, rec.Body.String())
	}

	// 切換前查詢 /workspace/repos 應回傳目前工作區的未同步變更與已 clone 清單
	reposRec := doReq(http.MethodGet, "/api/v1/workspace/repos", "")
	if reposRec.Code != http.StatusOK {
		t.Fatalf("list repos failed: %d %s", reposRec.Code, reposRec.Body.String())
	}
	var reposResp model.WorkspaceReposResponse
	if err := json.Unmarshal(reposRec.Body.Bytes(), &reposResp); err != nil {
		t.Fatalf("decode WorkspaceReposResponse: %v", err)
	}
	if reposResp.CurrentStatus == nil || !reposResp.CurrentStatus.Dirty || len(reposResp.CurrentStatus.ChangedFiles) == 0 {
		t.Fatalf("expected currentStatus dirty before switch, got %+v", reposResp.CurrentStatus)
	}
	if len(reposResp.ClonedWorkspaces) != 1 || !reposResp.ClonedWorkspaces[0].HasUnsyncedChanges {
		t.Fatalf("expected 1 cloned workspace with unsynced changes, got %+v", reposResp.ClonedWorkspaces)
	}

	// 3. 切換到 repo B（回應應帶有 previousStatus 指出 repo A 有未提交變更）
	selB := selectOK(t, doReq, "alice/repo-b")
	if selB.Reused || selB.PreviousStatus == nil || !selB.PreviousStatus.Dirty {
		t.Fatalf("expected previousStatus dirty when switching from repo-a to repo-b, got %+v", selB)
	}
	listB := doReq(http.MethodGet, "/api/v1/notes", "")
	if !strings.Contains(listB.Body.String(), "RepoBNote") || strings.Contains(listB.Body.String(), "UncommittedNoteA") {
		t.Fatalf("repo-b notes unexpected: %s", listB.Body.String())
	}

	// 模擬在非啟用期間 repo A 磁碟另有一篇未建索引的新筆記，切回時應增量重建 FTS 索引
	aliceClaims, _ := authSvc.VerifySessionToken(sessionCookie.Value)
	wsA, err := appDB.GetWorkspaceByRepo(aliceClaims.UserID, "", "")
	_ = wsA
	_ = err
	allWS, _ := appDB.ListWorkspacesByUserID(aliceClaims.UserID)
	for _, w := range allWS {
		if w.RepoFullName == "alice/repo-a" {
			_ = os.WriteFile(filepath.Join(w.LocalPath, "DiskNoteA.md"), []byte("---\ntitle: DiskNoteA\n---\ndisk sync\n"), 0o644)
		}
	}

	// 4. 切回 repo A（應直接重用既有目錄，不重新 clone）
	selA := selectOK(t, doReq, "alice/repo-a")
	if !selA.Reused {
		t.Fatalf("expected repo-a reused=true when switching back, got %+v", selA)
	}

	// 5. 斷言未 commit 的筆記與內容仍在，增量索引亦納入 DiskNoteA，且不混雜 repo B 筆記
	listA := doReq(http.MethodGet, "/api/v1/notes", "")
	if listA.Code != http.StatusOK || !strings.Contains(listA.Body.String(), "UncommittedNoteA") || !strings.Contains(listA.Body.String(), "DiskNoteA") || !strings.Contains(listA.Body.String(), "RepoANote") || strings.Contains(listA.Body.String(), "RepoBNote") {
		t.Fatalf("expected UncommittedNoteA, DiskNoteA and RepoANote after switching back to repo-a, got %d %s", listA.Code, listA.Body.String())
	}
	detailA := doReq(http.MethodGet, "/api/v1/notes/detail?path=UncommittedNoteA.md", "")
	if detailA.Code != http.StatusOK || !strings.Contains(detailA.Body.String(), "keep me safe") {
		t.Fatalf("expected UncommittedNoteA content intact, got %d %s", detailA.Code, detailA.Body.String())
	}
	stA := doReq(http.MethodGet, "/api/v1/workspace/status", "")
	if stA.Code != http.StatusOK || !strings.Contains(stA.Body.String(), "UncommittedNoteA.md") {
		t.Fatalf("expected UncommittedNoteA.md in git status after switching back, got %d %s", stA.Code, stA.Body.String())
	}
}

func TestReselectSameRepoWithUncommittedChangesAndFailedCloneIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bareA := initTestBareRepo(t, "RepoANote")
	brokenBare := filepath.Join(t.TempDir(), "does-not-exist.git")

	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-alice"})
		case "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1001, "login": "alice", "full_name": "Alice"})
		case "/api/v1/repos/alice/repo-a":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "alice/repo-a", "name": "repo-a", "private": true, "clone_url": bareA, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		case "/api/v1/repos/alice/broken-repo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "full_name": "alice/broken-repo", "name": "broken-repo", "private": true, "clone_url": brokenBare, "default_branch": "main", "permissions": map[string]bool{"push": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockProvider.Close()

	tmp := t.TempDir()
	appDB, err := appdb.Open(filepath.Join(tmp, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()

	cipher, _ := crypto.NewTokenCipher("reselect-test-encryption-key-32-b")
	pwDisabled := false
	cfg := config.Config{
		Workspace: config.WorkspaceConfig{
			RootDir:             filepath.Join(tmp, "users"),
			IdleTTLMinutes:      10,
			MaxRepoSizeMB:       500,
			MaxUserDiskMB:       1024,
			GitTimeoutSeconds:   30,
			MaxConcurrentClones: 2,
		},
		Vault: config.VaultConfig{IgnoreDirs: []string{".obsidian", ".git", ".trash", "attachments"}},
		Auth: config.AuthConfig{
			Enabled:              true,
			PasswordLoginEnabled: &pwDisabled,
			JWTSecret:            "reselect-jwt-secret",
			TokenTTLHours:        24,
			PublicBaseURL:        "http://localhost:8080",
			Providers: []config.OAuthProviderConfig{{
				ID: "company-gitea", Type: "gitea", Name: "Company Gitea",
				BaseURL: mockProvider.URL, InternalURL: mockProvider.URL,
				ClientID: "cid", ClientSecret: "csec",
				Allow: config.AllowRule{Users: []string{"alice"}},
			}},
		},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private", TTLMinutes: 15},
	}

	reg, _ := gitprovider.NewRegistry(cfg.Auth.Providers)
	authSvc := service.NewMultiAuthService(cfg, appDB, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 30*time.Second, gitops.WithAllowFileProtocolForTest())
	sseHub := NewSSEHub()
	wsMgr := service.NewWorkspaceManager(cfg, appDB, authSvc, gitClient, sseHub.BroadcastForUser)
	defer wsMgr.Close()
	officeSvc := service.NewMultiTenantOfficeService(cfg.OnlyOffice, func(uid string) (*service.VaultService, string, func(), error) {
		return wsMgr.AcquireVault(context.Background(), uid)
	})
	r := gin.New()
	NewAPIHandler(authSvc, wsMgr, appDB, officeSvc, sseHub).RegisterRoutes(r)

	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/login", nil))
	loc, _ := url.Parse(lw.Header().Get("Location"))
	state := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, ck := range lw.Result().Cookies() {
		if ck.Name == oauthStateCookie {
			stateCookie = ck
		}
	}
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/company-gitea/callback?code=code-alice&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, cbReq)
	var sessionCookie *http.Cookie
	for _, ck := range cw.Result().Cookies() {
		if ck.Name == sessionTokenCookie && ck.Value != "" {
			sessionCookie = ck
		}
	}

	doReq := func(method, targetPath, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, targetPath, strings.NewReader(body))
		req.AddCookie(sessionCookie)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. 選 repo-a 並建立未提交筆記 + 修改既有筆記
	selectOK(t, doReq, "alice/repo-a")
	if rec := doReq(http.MethodPost, "/api/v1/notes", `{"title":"KeepDraft","content":"do not lose me"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create note failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. 重複選同一個 repo-a：不可重新 clone/reset/clean，未提交變更必須原樣保留
	reSelResp := selectOK(t, doReq, "alice/repo-a")
	if !reSelResp.Reused || reSelResp.Status == nil || !reSelResp.Status.Dirty {
		t.Fatalf("expected reused=true and dirty status kept on reselect, got %+v", reSelResp)
	}
	detail := doReq(http.MethodGet, "/api/v1/notes/detail?path=KeepDraft.md", "")
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), "do not lose me") {
		t.Fatalf("KeepDraft lost after reselecting same repo: %d %s", detail.Code, detail.Body.String())
	}

	// 3. 嘗試切換到 clone 會失敗的 broken-repo：應清理半成品目錄，且絕不影響 repo-a
	if failJob := selectAndWait(t, doReq, "alice/broken-repo"); failJob.Status != model.CloneStatusFailed {
		t.Fatalf("expected broken-repo clone failure, got %+v", failJob)
	}
	claims, _ := authSvc.VerifySessionToken(sessionCookie.Value)
	conn, _ := appDB.GetConnectionByUserID(claims.UserID)
	brokenDir, _ := wsMgr.WorkspaceRepoDir(claims.UserID, conn.ID, "alice/broken-repo")
	if _, statErr := os.Stat(brokenDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected half-cloned broken directory cleaned up, stat err=%v", statErr)
	}

	// 原先的 repo-a 與未提交筆記 KeepDraft.md 必須仍為目前啟用工作區且完整保留
	notesAfter := doReq(http.MethodGet, "/api/v1/notes", "")
	if notesAfter.Code != http.StatusOK || !strings.Contains(notesAfter.Body.String(), "KeepDraft") {
		t.Fatalf("expected repo-a and KeepDraft intact after failed clone, got %d %s", notesAfter.Code, notesAfter.Body.String())
	}
}
