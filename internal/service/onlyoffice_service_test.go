package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/pkg/ftsindex"
)

const testOfficeSecret = "test-onlyoffice-secret"

const (
	testNote = "保險/我的保險.md"
	testFile = "attachments/plan.docx"
)

func newOfficeTestEnv(t *testing.T, internalURL string, enabled bool) (*OfficeService, string) {
	t.Helper()
	vaultDir := t.TempDir()
	noteDir := filepath.Join(vaultDir, "保險")
	if err := os.MkdirAll(filepath.Join(noteDir, "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noteDir, "我的保險.md"), []byte("---\ntitle: 我的保險\n---\n\n內文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noteDir, "attachments", "plan.docx"), []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	vault := NewVaultService(config.Config{Vault: config.VaultConfig{Path: vaultDir}}, store, nil)
	svc := NewOfficeService(config.OnlyOfficeConfig{
		Enabled:     enabled,
		PublicURL:   "http://localhost:8081",
		InternalURL: internalURL,
		BackendURL:  "http://webnote:8080",
		JWTSecret:   testOfficeSecret,
	}, vault)
	return svc, vaultDir
}

func signDSBody(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testOfficeSecret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func callbackRef(t *testing.T, svc *OfficeService) string {
	t.Helper()
	ref, err := svc.signRef(officeAudCallback, "local", "local", testNote, testFile, "", false, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func documentKeyOf(t *testing.T, cfg map[string]any) string {
	t.Helper()
	doc, ok := cfg["document"].(map[string]any)
	if !ok {
		t.Fatalf("config 缺少 document: %#v", cfg)
	}
	key, _ := doc["key"].(string)
	return key
}

func TestOfficeRefIsBoundAndAudienceChecked(t *testing.T) {
	svc, _ := newOfficeTestEnv(t, "http://localhost:8081", true)

	ref, err := svc.signRef(officeAudDownload, "local", "local", testNote, testFile, "", false, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := svc.verifyRef(ref, officeAudDownload)
	if err != nil || claims.notePath != testNote || claims.fileRel != testFile || claims.userID != "local" {
		t.Fatalf("verifyRef 結果不正確: claims=%+v err=%v", claims, err)
	}

	if _, err := svc.verifyRef(ref, officeAudCallback); !errors.Is(err, ErrOfficeToken) {
		t.Fatalf("預期 aud 不符被拒絕，實際 err=%v", err)
	}
	if _, err := svc.verifyRef(ref+"x", officeAudDownload); !errors.Is(err, ErrOfficeToken) {
		t.Fatalf("預期竄改 token 被拒絕，實際 err=%v", err)
	}
}

func TestOfficeMultiTenantRefIsolation(t *testing.T) {
	vaultDirA := t.TempDir()
	vaultDirB := t.TempDir()
	for _, dir := range []string{vaultDirA, vaultDirB} {
		_ = os.MkdirAll(filepath.Join(dir, "保險", "attachments"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "保險", "我的保險.md"), []byte("---\ntitle: 我的保險\n---\n"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(vaultDirA, "保險", "attachments", "plan.docx"), []byte("USER-A-DOC"), 0o644)
	_ = os.WriteFile(filepath.Join(vaultDirB, "保險", "attachments", "plan.docx"), []byte("USER-B-DOC"), 0o644)

	storeA, _ := ftsindex.Open(":memory:")
	storeB, _ := ftsindex.Open(":memory:")
	t.Cleanup(func() { _ = storeA.Close(); _ = storeB.Close() })

	vA := NewVaultService(config.Config{Vault: config.VaultConfig{Path: vaultDirA}}, storeA, nil)
	vB := NewVaultService(config.Config{Vault: config.VaultConfig{Path: vaultDirB}}, storeB, nil)

	svc := NewMultiTenantOfficeService(config.OnlyOfficeConfig{
		Enabled:     true,
		PublicURL:   "http://localhost:8081",
		InternalURL: "http://localhost:8081",
		BackendURL:  "http://webnote:8080",
		JWTSecret:   testOfficeSecret,
	}, func(userID string) (*VaultService, string, func(), error) {
		switch userID {
		case "userA":
			return vA, "wsA", func() {}, nil
		case "userB":
			return vB, "wsB", func() {}, nil
		default:
			return nil, "", func() {}, ErrOfficeToken
		}
	})

	resA, err := svc.EditorConfigForUser("userA", testNote, testFile, false, "edit", "alice")
	if err != nil {
		t.Fatal(err)
	}
	resB, err := svc.EditorConfigForUser("userB", testNote, testFile, false, "edit", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if documentKeyOf(t, resA.Config) == documentKeyOf(t, resB.Config) {
		t.Fatal("different users must not share ONLYOFFICE document key")
	}
	if key := documentKeyOf(t, resA.Config); !strings.HasPrefix(key, "gitnote-") {
		t.Fatalf("document key 應帶 gitnote- 前綴（共用 onlyoffice-lite 時全域唯一），實際 %q", key)
	}

	dlURLA := resA.Config["document"].(map[string]any)["url"].(string)
	refA := dlURLA[strings.Index(dlURLA, "ref=")+len("ref="):]
	dlPath, err := svc.DownloadPath(refA)
	if err != nil || !strings.HasPrefix(dlPath, vaultDirA) {
		t.Fatalf("expected userA ref to resolve strictly inside vaultA, got %q err=%v", dlPath, err)
	}

	// 跨 workspace 偽造或過期 workspaceID 必須被拒
	badWSRef, _ := svc.signRef(officeAudDownload, "userA", "wsB", testNote, testFile, "", false, time.Hour)
	if _, err := svc.DownloadPath(badWSRef); !errors.Is(err, ErrOfficeToken) {
		t.Fatalf("expected mismatched workspace id rejected, got %v", err)
	}
}

func TestOfficeEditorConfigSignedAndEditable(t *testing.T) {
	svc, _ := newOfficeTestEnv(t, "http://localhost:8081", true)

	res, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin")
	if err != nil {
		t.Fatalf("EditorConfig 失敗: %v", err)
	}
	if !res.CanEdit || res.FileType != "docx" || res.DocumentServerURL != "http://localhost:8081" {
		t.Fatalf("回應內容不正確: %+v", res)
	}
	token, _ := res.Config["token"].(string)
	if token == "" {
		t.Fatal("config 必須帶有簽章 token")
	}
	if _, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return []byte(testOfficeSecret), nil }); err != nil {
		t.Fatalf("config token 簽章驗證失敗: %v", err)
	}

	doc := res.Config["document"].(map[string]any)
	dlURL, _ := doc["url"].(string)
	ref := dlURL[strings.Index(dlURL, "ref=")+len("ref="):]
	claims, err := svc.verifyRef(ref, officeAudDownload)
	if err != nil || claims.notePath != testNote || claims.fileRel != testFile {
		t.Fatalf("下載網址應綁定筆記與附件: claims=%+v err=%v", claims, err)
	}

	editorCfg := res.Config["editorConfig"].(map[string]any)
	if editorCfg["mode"] != "edit" {
		t.Fatalf("預期 mode=edit，實際 %v", editorCfg["mode"])
	}
	if cb, _ := editorCfg["callbackUrl"].(string); !strings.HasPrefix(cb, "http://webnote:8080/api/v1/office/callback?ref=") {
		t.Fatalf("callbackUrl 不正確: %s", cb)
	}
}

func TestOfficeEditorConfigViewOnlyFormats(t *testing.T) {
	svc, vaultDir := newOfficeTestEnv(t, "http://localhost:8081", true)

	res, err := svc.EditorConfig(testNote, testFile, false, "view", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	if res.CanEdit || res.Config["editorConfig"].(map[string]any)["mode"] != "view" {
		t.Fatalf("view 模式不應可編輯: %+v", res)
	}

	legacy := filepath.Join(vaultDir, "保險", "attachments", "old.doc")
	if err := os.WriteFile(legacy, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = svc.EditorConfig(testNote, "attachments/old.doc", false, "edit", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	if res.CanEdit {
		t.Fatal(".doc 不應允許編輯")
	}

	pdf := filepath.Join(vaultDir, "保險", "attachments", "a.pdf")
	_ = os.WriteFile(pdf, []byte("%PDF"), 0o644)
	if _, err := svc.EditorConfig(testNote, "attachments/a.pdf", false, "edit", "houzin"); !errors.Is(err, ErrOfficeUnsupported) {
		t.Fatalf("預期 ErrOfficeUnsupported，實際 %v", err)
	}
}

func TestOfficeDisabledAndMissingSecret(t *testing.T) {
	svc, _ := newOfficeTestEnv(t, "http://localhost:8081", false)
	if _, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin"); !errors.Is(err, ErrOfficeDisabled) {
		t.Fatalf("停用時應回傳 ErrOfficeDisabled，實際 %v", err)
	}

	noSecret := NewOfficeService(config.OnlyOfficeConfig{Enabled: true}, nil)
	if noSecret.Enabled() {
		t.Fatal("缺少 jwt_secret 時應停用")
	}
}

func TestOfficeCallbackSavesEditedDocument(t *testing.T) {
	const edited = "EDITED-CONTENT"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(edited))
	}))
	defer srv.Close()

	svc, vaultDir := newOfficeTestEnv(t, srv.URL, true)
	res, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	key := documentKeyOf(t, res.Config)

	body := signDSBody(t, jwt.MapClaims{"key": key, "status": 2, "url": srv.URL + "/cache/files/result.docx"})
	if err := svc.HandleCallback(callbackRef(t, svc), body, ""); err != nil {
		t.Fatalf("callback 應成功: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(vaultDir, "保險", "attachments", "plan.docx"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != edited {
		t.Fatalf("附件內容未更新，實際 %q", got)
	}
}

func TestOfficeForceSaveThenCloseKeepsSessionAndOverwrites(t *testing.T) {
	version := "V1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(version))
	}))
	defer srv.Close()

	svc, vaultDir := newOfficeTestEnv(t, srv.URL, true)
	res, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	key := documentKeyOf(t, res.Config)
	ref := callbackRef(t, svc)

	version = "V2"
	if err := svc.HandleCallback(ref, signDSBody(t, jwt.MapClaims{"key": key, "status": 6, "url": srv.URL + "/a"}), ""); err != nil {
		t.Fatal(err)
	}
	version = "V3"
	if err := svc.HandleCallback(ref, signDSBody(t, jwt.MapClaims{"key": key, "status": 2, "url": srv.URL + "/b"}), ""); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(filepath.Join(vaultDir, "保險", "attachments", "plan.docx"))
	if string(got) != "V3" {
		t.Fatalf("預期最終內容 V3，實際 %q", got)
	}
	entries, _ := os.ReadDir(filepath.Join(vaultDir, "保險", "attachments"))
	for _, e := range entries {
		if strings.Contains(e.Name(), "衝突") {
			t.Fatalf("不應產生衝突副本，實際有 %s", e.Name())
		}
	}
}

func TestOfficeCallbackConflictCreatesCopyWhenFileChangedExternally(t *testing.T) {
	const edited = "FROM-EDITOR"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(edited))
	}))
	defer srv.Close()

	svc, vaultDir := newOfficeTestEnv(t, srv.URL, true)
	res, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	key := documentKeyOf(t, res.Config)

	attPath := filepath.Join(vaultDir, "保險", "attachments", "plan.docx")
	if err := os.WriteFile(attPath, []byte("FROM-SYNC-LONGER-CONTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(attPath, future, future)

	body := signDSBody(t, jwt.MapClaims{"key": key, "status": 2, "url": srv.URL + "/c"})
	if err := svc.HandleCallback(callbackRef(t, svc), body, ""); err != nil {
		t.Fatalf("衝突情況仍應回傳成功（另存副本）: %v", err)
	}

	orig, _ := os.ReadFile(attPath)
	if string(orig) != "FROM-SYNC-LONGER-CONTENT" {
		t.Fatalf("原檔不應被覆蓋，實際 %q", orig)
	}
	entries, _ := os.ReadDir(filepath.Join(vaultDir, "保險", "attachments"))
	found := false
	for _, e := range entries {
		if strings.Contains(e.Name(), "衝突") {
			found = true
			data, _ := os.ReadFile(filepath.Join(vaultDir, "保險", "attachments", e.Name()))
			if string(data) != edited {
				t.Fatalf("衝突副本內容不正確: %q", data)
			}
		}
	}
	if !found {
		t.Fatal("預期產生衝突副本")
	}
}

// onlyoffice-lite 的回呼 JWT 為平鋪 claims（沒有官方 Document Server 的 payload 包裝），
// 且同時放在 body.token 與 Authorization: Bearer。
func TestOfficeLiteFlatBearerCallbackSavesEditedDocument(t *testing.T) {
	const edited = "LITE-EDITED-CONTENT"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(edited))
	}))
	defer srv.Close()

	svc, vaultDir := newOfficeTestEnv(t, srv.URL, true)
	res, err := svc.EditorConfig(testNote, testFile, false, "edit", "houzin")
	if err != nil {
		t.Fatal(err)
	}
	key := documentKeyOf(t, res.Config)
	bearer := signDSBody(t, jwt.MapClaims{"key": key, "status": 6, "url": srv.URL + "/cache/files/result.docx"})
	if err := svc.HandleCallback(callbackRef(t, svc), "", "Bearer "+bearer); err != nil {
		t.Fatalf("只有 flat Bearer 的 callback 應成功: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(vaultDir, "保險", "attachments", "plan.docx"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != edited {
		t.Fatalf("附件內容未更新，實際 %q", got)
	}
}

func TestOfficeCallbackRejectsForgedBody(t *testing.T) {
	svc, _ := newOfficeTestEnv(t, "http://localhost:8081", true)

	forged, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"status": 2, "url": "http://evil/x"}).
		SignedString([]byte("wrong-secret"))
	err := svc.HandleCallback(callbackRef(t, svc), forged, "")
	if !errors.Is(err, ErrOfficeToken) {
		t.Fatalf("偽造的 callback 應被拒絕，實際 err=%v", err)
	}

	if err := svc.HandleCallback(callbackRef(t, svc), "", ""); !errors.Is(err, ErrOfficeToken) {
		t.Fatalf("缺少 JWT 應被拒絕，實際 err=%v", err)
	}
}

func TestClassifyAssetKindOffice(t *testing.T) {
	for _, name := range []string{"a.docx", "b.XLSX", "c.pptx", "d.doc", "e.xls", "f.ppt"} {
		if got := classifyAssetKind(name); got != "office" {
			t.Errorf("%s 應為 office，實際 %s", name, got)
		}
	}
	if got := classifyAssetKind("g.pdf"); got != "pdf" {
		t.Errorf("pdf 分類不應受影響，實際 %s", got)
	}
}
