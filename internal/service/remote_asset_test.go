package service

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/config"
	"github.com/houzin/webnote/pkg/ftsindex"
)

func TestImportRemoteImageStoresPNGAndRejectsPrivateHost(t *testing.T) {
	vaultDir := t.TempDir()
	store, err := ftsindex.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewVaultService(config.Config{
		Vault: config.VaultConfig{Path: vaultDir},
	}, store, nil)

	if _, err := svc.ImportRemoteImage("新美齊/甲.md", "http://127.0.0.1/a.png", false); err == nil {
		t.Fatal("expected loopback image url to be rejected")
	}

	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/page.html") {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><img src=x></html>"))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	allowPrivateRemoteFetch = true
	t.Cleanup(func() { allowPrivateRemoteFetch = false })

	att, err := svc.ImportRemoteImage("新美齊/甲.md", srv.URL+"/東京 飯店.png", false)
	if err != nil {
		t.Fatal(err)
	}
	wantDir := "attachments/" + noteAssetID("新美齊/甲.md") + "/"
	if !strings.HasPrefix(att.RelPath, wantDir) || att.Kind != "image" {
		t.Fatalf("unexpected attachment: %+v", att)
	}
	if strings.Contains(att.Name, " ") {
		t.Fatalf("stored filename should not contain spaces: %s", att.Name)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "新美齊", filepath.FromSlash(att.RelPath))); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportRemoteImage("新美齊/甲.md", srv.URL+"/page.html", false); err == nil {
		t.Fatal("expected non-image response to be rejected")
	}
}
