package service

import (
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/appdb"
	"github.com/houzin/webnote/internal/gitprovider"
)

// internal 與 public 同級：皆可選用，僅顯示可見性風險提示（不再硬禁止）。
func TestRepoVisibilityWarnings(t *testing.T) {
	internal := gitprovider.RemoteRepo{Visibility: gitprovider.VisibilityInternal}
	public := gitprovider.RemoteRepo{Visibility: gitprovider.VisibilityPublic}
	private := gitprovider.RemoteRepo{Visibility: gitprovider.VisibilityPrivate, Private: true}

	if w := repoVisibilityWarning(internal); !strings.Contains(w, "組織內部") {
		t.Errorf("internal warning missing: %q", w)
	}
	if w := repoVisibilityWarning(public); !strings.Contains(w, "公開") {
		t.Errorf("public warning missing: %q", w)
	}
	if w := repoVisibilityWarning(private); w != "" {
		t.Errorf("private must have no warning: %q", w)
	}
}

// 已 Clone 工作區的可見性：DB is_private=true 一律 private；其餘取遠端查詢快取（internal），未知則為空。
func TestWorkspaceVisibilityCache(t *testing.T) {
	m := &WorkspaceManager{visCache: map[string]string{}}
	ws := appdb.Workspace{ConnectionID: "c1", RepoFullName: "HAOFU/haofutech_webhome"}
	if v := m.workspaceVisibility("u1", ws); v != "" {
		t.Fatalf("unknown visibility should be empty, got %q", v)
	}
	m.rememberVisibility("u1", "c1", "haofu/haofutech_webhome", gitprovider.VisibilityInternal)
	if v := m.workspaceVisibility("u1", ws); v != gitprovider.VisibilityInternal {
		t.Fatalf("expected internal from cache, got %q", v)
	}
	if v := m.workspaceVisibility("u2", ws); v != "" {
		t.Fatalf("cache must be per-user, got %q", v)
	}
	ws.IsPrivate = true
	if v := m.workspaceVisibility("u1", ws); v != gitprovider.VisibilityPrivate {
		t.Fatalf("is_private must win, got %q", v)
	}
}
