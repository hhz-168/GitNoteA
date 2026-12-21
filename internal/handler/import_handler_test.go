package handler

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/service"
)

func TestImportUploadChunks(t *testing.T) {
	store := newImportUploadStore()
	data := bytes.Repeat([]byte("0123456789"), 100) // 1000 bytes
	u, err := store.create("alice", "nsx", "a.nsx", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.cancel(u.id, "alice") })

	if _, err := store.get(u.id, "bob"); !errors.Is(err, errImportUploadNotFound) {
		t.Fatalf("other user must not see the upload, got %v", err)
	}
	if got, err := u.writeChunk(0, bytes.NewReader(data[:400])); err != nil || got != 400 {
		t.Fatalf("first chunk: got=%d err=%v", got, err)
	}
	// 回應遺失後整段重送：重疊部分略過，不會重複寫入。
	if got, err := u.writeChunk(0, bytes.NewReader(data[:600])); err != nil || got != 600 {
		t.Fatalf("overlapping retry: got=%d err=%v", got, err)
	}
	if _, err := u.writeChunk(900, bytes.NewReader(data[900:])); !errors.Is(err, errImportOffsetMismatch) {
		t.Fatalf("gap must be rejected, got %v", err)
	}
	if _, err := store.take(u.id, "alice"); !errors.Is(err, errImportUploadPartial) {
		t.Fatalf("incomplete upload must not be taken, got %v", err)
	}
	if got, err := u.writeChunk(600, bytes.NewReader(append(append([]byte{}, data[600:]...), 'X'))); !errors.Is(err, errImportUploadOverflow) || got != 1000 {
		t.Fatalf("overflow: got=%d err=%v", got, err)
	}

	done, err := store.take(u.id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(done.path)
	written, err := os.ReadFile(done.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, data) {
		t.Fatal("reassembled file differs from the source")
	}
}

func TestImportUploadPerUserLimit(t *testing.T) {
	store := newImportUploadStore()
	for i := 0; i < importUploadsPerUser; i++ {
		u, err := store.create("alice", "enex", "a.enex", 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.cancel(u.id, "alice") })
	}
	if _, err := store.create("alice", "enex", "a.enex", 10); !errors.Is(err, errImportUploadBusy) {
		t.Fatalf("expected busy, got %v", err)
	}
}

func TestResolveImportTarget(t *testing.T) {
	vault := t.TempDir()
	if out, rel, err := resolveImportTarget(vault, ""); err != nil || out != vault || rel != "" {
		t.Fatalf("empty target: out=%q rel=%q err=%v", out, rel, err)
	}
	if _, rel, err := resolveImportTarget(vault, `Synology 匯入/2026`); err != nil || rel != "Synology 匯入/2026" {
		t.Fatalf("nested target: rel=%q err=%v", rel, err)
	}
	for _, bad := range []string{
		"..", "../x", `..\x`, "a/../../x", "/etc", `C:\Windows`, `\\server\share`,
		".git", "attachments", "foo.", "bad/COM1", "aux.txt", "a /b",
	} {
		if _, _, err := resolveImportTarget(vault, bad); err == nil {
			t.Errorf("target %q must be rejected", bad)
		}
	}
	existing := filepath.Join(vault, "舊資料")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existing, "a.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveImportTarget(vault, "舊資料"); !errors.Is(err, errImportTargetExists) {
		t.Fatalf("non-empty folder must be rejected, got %v", err)
	}
	// 目標路徑是檔案而不是資料夾：一樣視為已存在。
	if err := os.WriteFile(filepath.Join(vault, "檔案"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveImportTarget(vault, "檔案"); !errors.Is(err, errImportTargetExists) {
		t.Fatalf("file target must be rejected as existing, got %v", err)
	}
	// symlink 指向外部不可被當成空目錄放行。
	outside := t.TempDir()
	link := filepath.Join(vault, "連結")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	if _, _, err := resolveImportTarget(vault, "連結"); err == nil {
		t.Error("symlink target must be rejected")
	}
}

func TestImportUploadTakeCancelRace(t *testing.T) {
	store := newImportUploadStore()
	data := []byte("hello")
	u, err := store.create("alice", "enex", "a.enex", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.writeChunk(0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	taken, err := store.take(u.id, "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(taken.path)

	// 模擬 cancel 在 take 取走之後才拿到鎖：不可刪掉轉換中的檔案。
	store.cancel(u.id, "alice")
	if _, err := os.Stat(taken.path); err != nil {
		t.Fatalf("taken file must survive stale cancel: %v", err)
	}
	taken.mu.Lock()
	taken.discard()
	taken.mu.Unlock()
	if _, err := os.Stat(taken.path); err != nil {
		t.Fatalf("taken file must survive discard: %v", err)
	}

	// 已被 cancel 丟棄的工作：之後的 take 與 writeChunk 都要回「不存在」。
	u2, err := store.create("alice", "enex", "b.enex", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	store.cancel(u2.id, "alice")
	if _, err := store.take(u2.id, "alice"); !errors.Is(err, errImportUploadNotFound) {
		t.Fatalf("cancelled upload take: got %v", err)
	}
	u3, err := store.create("alice", "enex", "c.enex", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	// 模擬 cancel 已取得 u3、鎖到 u3.mu 並丟棄，但 map 尚未刪除時 take 進來。
	u3.mu.Lock()
	u3.discard()
	u3.mu.Unlock()
	if _, err := store.take(u3.id, "alice"); !errors.Is(err, errImportUploadNotFound) {
		t.Fatalf("discarded upload take: got %v", err)
	}
	if _, err := u3.writeChunk(0, bytes.NewReader(data)); !errors.Is(err, errImportUploadNotFound) {
		t.Fatalf("discarded upload write: got %v", err)
	}
}

func TestImportShellOriginAllowed(t *testing.T) {
	allowed := []string{"", "tauri://localhost", "http://localhost:5173", "http://127.0.0.1:4567", "https://tauri.localhost"}
	for _, origin := range allowed {
		if !importShellOriginAllowed(origin) {
			t.Errorf("origin %q should be allowed", origin)
		}
	}
	rejected := []string{"https://evil.example", "http://localhost.evil.example", "file://", "http://192.168.1.10:5173"}
	for _, origin := range rejected {
		if importShellOriginAllowed(origin) {
			t.Errorf("origin %q should be rejected", origin)
		}
	}
}

func importHandlerContext(headers map[string]string) *gin.Context {
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodGet, "/api/import/limits", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	return c
}

func TestImportMaxBytesNativeExemption(t *testing.T) {
	defaultMax := int64(service.DefaultImportMaxMB) << 20
	standalone := &APIHandler{wsMgr: &service.WorkspaceManager{}}

	if got := standalone.importMaxBytes(importHandlerContext(map[string]string{
		importShellHeader: "native",
	})); got != 0 {
		t.Errorf("native shell on standalone should be unlimited, got %d", got)
	}
	if got := standalone.importMaxBytes(importHandlerContext(map[string]string{
		importShellHeader: "native",
		"Origin":          "http://localhost:5173",
	})); got != 0 {
		t.Errorf("native shell with localhost origin should be unlimited, got %d", got)
	}
	if got := standalone.importMaxBytes(importHandlerContext(map[string]string{
		importShellHeader: "native",
		"Origin":          "https://evil.example",
	})); got != defaultMax {
		t.Errorf("remote origin must not be exempt, got %d want %d", got, defaultMax)
	}
	if got := standalone.importMaxBytes(importHandlerContext(nil)); got != defaultMax {
		t.Errorf("browser request must keep the limit, got %d want %d", got, defaultMax)
	}
	// web 部署（非單機）即使帶標頭也不豁免。
	web := &APIHandler{wsMgr: nil}
	if got := web.importMaxBytes(importHandlerContext(map[string]string{
		importShellHeader: "native",
	})); got != defaultMax {
		t.Errorf("web deployment must ignore the header, got %d want %d", got, defaultMax)
	}
}

func TestCommitImportStaging(t *testing.T) {
	vault := t.TempDir()
	staging, err := createImportStaging(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staging)
	write := func(rel, body string) {
		t.Helper()
		abs := filepath.Join(staging, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("out/工作筆記/筆記.md", "note")
	write("attachments/n0123456789/a.png", "png")

	outDir := filepath.Join(vault, "匯入 2026")
	if err := commitImportStaging(staging, outDir, vault); err != nil {
		t.Fatalf("commit subfolder: %v", err)
	}
	for rel, want := range map[string]string{
		"匯入 2026/工作筆記/筆記.md":            "note",
		"attachments/n0123456789/a.png": "png",
	} {
		got, err := os.ReadFile(filepath.Join(vault, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("committed %s: got %q err=%v", rel, got, err)
		}
	}

	// outDir 為 vault 根目錄：把子項搬進根目錄。
	staging2, err := createImportStaging(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staging2)
	write2 := func(rel, body string) {
		t.Helper()
		abs := filepath.Join(staging2, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write2("out/Todos.md", "todos")
	write2("attachments/n1111111111/b.pdf", "pdf")
	if err := commitImportStaging(staging2, vault, vault); err != nil {
		t.Fatalf("commit to vault root: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(vault, "Todos.md")); err != nil || string(got) != "todos" {
		t.Errorf("root commit missing Todos.md: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(vault, "attachments", "n1111111111", "b.pdf")); err != nil {
		t.Errorf("root commit missing attachment: %v", err)
	}
	// 根目錄已存在同名項目時要回報衝突而不是覆蓋。
	staging3, err := createImportStaging(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staging3)
	if err := os.MkdirAll(filepath.Join(staging3, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging3, "out", "Todos.md"), []byte("dup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := commitImportStaging(staging3, vault, vault); !errors.Is(err, errImportTargetExists) {
		t.Fatalf("collision must fail, got %v", err)
	}
}
