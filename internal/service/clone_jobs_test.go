package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/internal/crypto"
	"github.com/houzin/webnote/internal/gitops"
	"github.com/houzin/webnote/internal/gitprovider"
	"github.com/houzin/webnote/internal/model"
)

// e. 服務啟動清理殘留 .partial；清理不影響正式目錄，也不碰 repos/ 之外或非目錄項目。
func TestCleanupStalePartialsOnlyRemovesPartialDirs(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "users")

	write := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	formal := filepath.Join(root, "usr_a", "repos", "conn1", "alice__notes--aaaa")
	partial := formal + ".partial"
	partialTop := filepath.Join(root, "usr_a", "repos", "orphan.partial")
	partialB := filepath.Join(root, "usr_b", "repos", "conn2", "bob__x--bbbb.partial")
	formalB := filepath.Join(root, "usr_b", "repos", "conn2", "bob__keep--cccc")
	outsideRepos := filepath.Join(root, "usr_a", "other", "weird.partial") // 不在 repos/ 之下
	legacyBackup := filepath.Join(root, ".legacy-backup-1", "usr_a", "x.partial")
	fileNamedPartial := filepath.Join(root, "usr_a", "repos", "conn1", "file.partial") // 是檔案而非目錄
	similarName := filepath.Join(root, "usr_a", "repos", "conn1", "partial-notes")     // 名稱不是以 .partial 結尾

	write(filepath.Join(formal, "note.md"), "formal content")
	write(filepath.Join(formal, ".git", "HEAD"), "ref: refs/heads/main")
	write(filepath.Join(partial, "half.bin"), "half")
	write(filepath.Join(partialTop, "half.bin"), "half")
	write(filepath.Join(partialB, "half.bin"), "half")
	write(filepath.Join(formalB, "keep.md"), "keep")
	write(filepath.Join(outsideRepos, "x"), "x")
	write(filepath.Join(legacyBackup, "x"), "x")
	write(fileNamedPartial, "i am a file")
	write(filepath.Join(similarName, "n.md"), "n")

	mgr := NewWorkspaceManager(config.Config{Workspace: config.WorkspaceConfig{RootDir: root}}, nil, nil, nil, nil)
	defer mgr.Close()

	if n := mgr.CleanupStalePartials(); n != 3 {
		t.Fatalf("expected 3 partial dirs removed, got %d", n)
	}
	for _, p := range []string{partial, partialTop, partialB} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should have been removed, stat err=%v", p, err)
		}
	}
	for _, p := range []string{
		filepath.Join(formal, "note.md"), filepath.Join(formal, ".git", "HEAD"),
		filepath.Join(formalB, "keep.md"), filepath.Join(outsideRepos, "x"),
		filepath.Join(legacyBackup, "x"), fileNamedPartial, filepath.Join(similarName, "n.md"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must be preserved, stat err=%v", p, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(formal, "note.md")); string(raw) != "formal content" {
		t.Fatalf("formal directory content changed: %q", raw)
	}

	// 冪等：再次執行沒有東西可清
	if n := mgr.CleanupStalePartials(); n != 0 {
		t.Fatalf("second cleanup should remove nothing, got %d", n)
	}
}

// 啟動清理會保留「已下載完成、只差改名」的 .partial（重試可直接續用），
// 但超過保留期或標記缺失的仍會清除。
func TestCleanupKeepsResumablePartialWithinRetention(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "users")

	resumable := filepath.Join(root, "usr_a", "repos", "conn1", "alice__notes--aaaa.partial")
	stale := filepath.Join(root, "usr_a", "repos", "conn1", "bob__old--bbbb.partial")
	for _, p := range []string{resumable, stale} {
		if err := os.MkdirAll(filepath.Join(p, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, ".git", "HEAD"), []byte("ref: refs/heads/main"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(gitops.CloneCompleteMarkerPath(resumable), []byte("https://gitea.local/Side/RoomBooking.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitops.CloneCompleteMarkerPath(stale), []byte("https://gitea.local/Side/Old.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 把 stale 的標記時間調到保留期之外
	old := time.Now().Add(-partialResumeRetention - time.Hour)
	if err := os.Chtimes(gitops.CloneCompleteMarkerPath(stale), old, old); err != nil {
		t.Fatal(err)
	}

	mgr := NewWorkspaceManager(config.Config{Workspace: config.WorkspaceConfig{RootDir: root}}, nil, nil, nil, nil)
	defer mgr.Close()

	if n := mgr.CleanupStalePartials(); n != 1 {
		t.Fatalf("expected only the expired partial to be removed, got %d", n)
	}
	if _, err := os.Stat(resumable); err != nil {
		t.Fatalf("resumable .partial must be kept, stat err=%v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expired .partial should be removed, stat err=%v", err)
	}
}

// 啟動流程（Start）會呼叫清理。
func TestStartCleansStalePartials(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "users")
	vault := filepath.Join(tmp, "vault")
	_ = os.MkdirAll(vault, 0o755)
	stale := filepath.Join(root, "usr_a", "repos", "c", "r--1.partial")
	_ = os.MkdirAll(stale, 0o755)
	_ = os.WriteFile(filepath.Join(stale, "x"), []byte("x"), 0o644)

	cfg := config.Config{
		Workspace: config.WorkspaceConfig{RootDir: root, IdleTTLMinutes: 1},
		Vault:     config.VaultConfig{Path: vault},
		Index:     config.IndexConfig{DBPath: filepath.Join(tmp, "index.db")},
	}
	mgr := NewWorkspaceManager(cfg, nil, nil, gitops.NewClient("", time.Second), nil)
	defer mgr.Close()
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale .partial should be cleaned at Start, stat err=%v", err)
	}
}

func TestOverallClonePercentIsMonotonicAcrossPhases(t *testing.T) {
	// 遠端準備階段只佔前段（0~8），但仍應有回饋，不能讓使用者一直看到 0%
	if got, ok := overallClonePercent("Counting objects", 50); !ok || got <= 0 || got > 8 {
		t.Fatalf("remote preparation phase should report early progress, got %d (ok=%v)", got, ok)
	}
	prev := -1
	for _, step := range []struct {
		phase string
		pct   int
	}{
		{"Enumerating objects", 0}, {"Enumerating objects", 100},
		{"Counting objects", 0}, {"Counting objects", 100},
		{"Compressing objects", 0}, {"Compressing objects", 100},
		{"Receiving objects", 0}, {"Receiving objects", 50}, {"Receiving objects", 100},
		{"Resolving deltas", 0}, {"Resolving deltas", 100},
		{"Updating files", 0}, {"Updating files", 100},
	} {
		got, ok := overallClonePercent(step.phase, step.pct)
		if !ok || got < prev || got > 99 {
			t.Fatalf("%s %d%% -> %d (prev %d, ok=%v)", step.phase, step.pct, got, prev, ok)
		}
		prev = got
	}
}

func TestClonePhaseLabelCoversRemotePhases(t *testing.T) {
	// go-git 對 HTTP 遠端只會回報這三個階段；沒有中文標籤就會顯示英文原字串
	for _, phase := range []string{"Enumerating objects", "Counting objects", "Compressing objects", "Receiving objects"} {
		if label := clonePhaseLabel(phase); label == phase {
			t.Errorf("phase %q has no localized label", phase)
		}
	}
}

func TestStartCloneJobValidatesInput(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Config{Workspace: config.WorkspaceConfig{RootDir: filepath.Join(tmp, "users")}}
	mgr := NewWorkspaceManager(cfg, nil, nil, gitops.NewClient("", time.Second), nil)
	defer mgr.Close()
	if mgr.GitAvailable() {
		if _, _, err := mgr.StartCloneJob("usr_ok", "../evil", ""); err == nil {
			t.Fatal("expected invalid repo name rejected")
		}
		if _, _, err := mgr.StartCloneJob("../bad", "alice/notes", ""); err == nil {
			t.Fatal("expected invalid user id rejected")
		}
	}
	if st := mgr.CloneJobsState("usr_ok"); st.Active != nil || st.Last != nil {
		t.Fatalf("no jobs expected, got %+v", st)
	}
	_ = model.CloneStatusDone
}

// TrySelectReusableLocal：有本機副本時同步成功且不打遠端；無副本時 ok=false（應改走 StartCloneJob）。
func TestTrySelectReusableLocalSyncVsMiss(t *testing.T) {
	var getCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/repos/") {
			getCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "offline"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mock.URL, InternalURL: mock.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5, MaxConcurrentClones: 2},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok-offline")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mock.URL,
		RemoteUserID: "9", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repoA := filepath.Join(wsRoot, u.ID, "notes-a")
	initLocalGitRepo(t, repoA)
	if _, err := db.UpsertWorkspace(appdb.Workspace{
		UserID: u.ID, ConnectionID: conn.ID, RepoFullName: "alice/notes-a",
		CloneURL: mock.URL + "/alice/notes-a.git", Branch: "main", IsPrivate: true, LocalPath: repoA,
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ws, ok, err := mgr.TrySelectReusableLocal(ctx, u.ID, "alice/notes-a")
	if err != nil || !ok || ws == nil || !ws.Reused {
		t.Fatalf("expected sync reuse, ok=%v ws=%+v err=%v", ok, ws, err)
	}
	if getCalls.Load() != 0 {
		t.Fatalf("reuse must not call GetRepo, got %d", getCalls.Load())
	}
	if st := mgr.CloneJobsState(u.ID); st.Active != nil {
		t.Fatalf("reuse must not create pending job, got %+v", st.Active)
	}

	missWS, missOK, missErr := mgr.TrySelectReusableLocal(ctx, u.ID, "alice/never-cloned")
	if missErr != nil || missOK || missWS != nil {
		t.Fatalf("miss should return ok=false without error, got ok=%v ws=%+v err=%v", missOK, missWS, missErr)
	}
}

// TestRapidTrySelectReusableLocalDoesNotHang：快速連續切換已 clone 庫不得永久卡住；
// 背景 SyncIndex 應可被後續切庫取消／取代。
func TestRapidTrySelectReusableLocalDoesNotHang(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer mock.Close()

	tmp := t.TempDir()
	wsRoot := filepath.Join(tmp, "users")
	db, err := appdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, _ := crypto.NewTokenCipher("test-key-at-least-16-bytes-long!")
	reg, err := gitprovider.NewRegistry([]config.OAuthProviderConfig{{
		ID: "company-gitea", Type: "gitea", Name: "Gitea",
		BaseURL: mock.URL, InternalURL: mock.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Workspace:   config.WorkspaceConfig{RootDir: wsRoot, IdleTTLMinutes: 5, MaxConcurrentClones: 2},
		PrivateZone: config.PrivateZoneConfig{Enabled: true, FolderPrefix: "_private"},
	}
	auth := NewMultiAuthService(cfg, db, cipher, reg)
	gitClient := gitops.NewClient(filepath.Join(tmp, "hooks"), 10*time.Second)
	mgr := NewWorkspaceManager(cfg, db, auth, gitClient, nil)
	defer mgr.Close()

	encTok, _ := cipher.Encrypt("tok")
	u, conn, err := db.UpsertOAuthUserAndConnection(appdb.UpsertOAuthParams{
		ProviderID: "company-gitea", ProviderType: "gitea", Host: mock.URL,
		RemoteUserID: "11", Login: "alice", EncAccessToken: encTok,
	})
	if err != nil {
		t.Fatal(err)
	}

	repos := []string{"alice/notes-a", "alice/notes-b", "alice/notes-c"}
	for _, full := range repos {
		slug := strings.ReplaceAll(full, "/", "__")
		dir := filepath.Join(wsRoot, u.ID, "repos", conn.ID, slug)
		initLocalGitRepo(t, dir)
		// 多寫幾篇筆記，讓 SyncIndex 有一點工作量（方便觀察可取消）
		for i := 0; i < 40; i++ {
			name := filepath.Join(dir, fmt.Sprintf("note-%02d.md", i))
			_ = os.WriteFile(name, []byte("# n\nbody "+full+"\n"), 0o644)
		}
		if _, err := db.UpsertWorkspace(appdb.Workspace{
			UserID: u.ID, ConnectionID: conn.ID, RepoFullName: full,
			CloneURL: mock.URL + "/" + full + ".git", Branch: "main", IsPrivate: true, LocalPath: dir,
		}); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		var last string
		for i := 0; i < 12; i++ {
			full := repos[i%len(repos)]
			ws, ok, err := mgr.TrySelectReusableLocal(ctx, u.ID, full)
			if err != nil {
				done <- err
				return
			}
			if !ok || ws == nil || !ws.Reused {
				done <- errRapidSelectMiss
				return
			}
			last = full
		}
		if last == "" {
			done <- errRapidSelectMiss
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("rapid select failed: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("rapid TrySelectReusableLocal hung (>20s) — SyncIndex/git lock likely deadlocked")
	}

	if mgr.indexSyncStarts.Load() < 1 {
		t.Fatalf("expected at least one background SyncIndex start, got %d", mgr.indexSyncStarts.Load())
	}
	// 連切應有機會取消舊 Sync（若全部極快完成也可能為 0，但 stop 後不應卡住）
	stopDone := make(chan struct{})
	go func() {
		mgr.stopUserIndexSync(u.ID)
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("stopUserIndexSync hung — SyncIndex not cancellable")
	}
}

// TestUserIndexSyncCanBeReplaced：新的背景 SyncIndex 會取消並等待舊任務結束。
func TestUserIndexSyncCanBeReplaced(t *testing.T) {
	mgr := NewWorkspaceManager(config.Config{}, nil, nil, nil, nil)
	defer mgr.Close()

	userID := "usr_sync_replace"
	started1 := make(chan struct{})
	release1Called := make(chan struct{})

	ctx1, cancel1 := context.WithCancel(context.Background())
	job1 := &userIndexSync{cancel: cancel1, done: make(chan struct{})}
	mgr.indexSyncMu.Lock()
	mgr.indexSync[userID] = job1
	mgr.indexSyncMu.Unlock()

	go func() {
		defer close(job1.done)
		close(started1)
		<-ctx1.Done()
		time.Sleep(20 * time.Millisecond)
		close(release1Called)
	}()
	<-started1

	// 模擬第二次 start：應取消 job1 並等其 done
	replaced := make(chan struct{})
	go func() {
		mgr.stopUserIndexSync(userID)
		close(replaced)
	}()

	select {
	case <-replaced:
	case <-time.After(3 * time.Second):
		t.Fatal("stopUserIndexSync did not finish — old SyncIndex not cancelled")
	}
	select {
	case <-release1Called:
	case <-time.After(time.Second):
		t.Fatal("old sync cleanup did not run after cancel")
	}
	if mgr.indexSyncCancels.Load() < 1 {
		t.Fatalf("expected cancel counter >= 1, got %d", mgr.indexSyncCancels.Load())
	}
}

var errRapidSelectMiss = &rapidSelectMissError{}

type rapidSelectMissError struct{}

func (e *rapidSelectMissError) Error() string { return "TrySelectReusableLocal returned ok=false unexpectedly" }
