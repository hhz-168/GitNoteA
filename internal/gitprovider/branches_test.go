package gitprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/config"
)

func findBranch(branches []RemoteBranch, name string) (RemoteBranch, bool) {
	for _, b := range branches {
		if b.Name == name {
			return b, true
		}
	}
	return RemoteBranch{}, false
}

func TestGitHubListBranchesMarksDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/notes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "full_name": "alice/notes", "name": "notes",
				"private": true, "clone_url": "https://github.com/alice/notes.git",
				"default_branch": "main",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/notes/branches":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "dev"}, {"name": "main"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewProvider(config.OAuthProviderConfig{
		ID: "github", Type: "github", Name: "GitHub",
		BaseURL: "https://github.com", InternalURL: srv.URL,
		ClientID: "cid", ClientSecret: "csec", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	branches, err := p.ListBranches(context.Background(), "tok", "alice/notes")
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("expected 2 branches, got %+v", branches)
	}
	main, ok := findBranch(branches, "main")
	if !ok || !main.IsDefault {
		t.Fatalf("expected main marked default, got %+v", branches)
	}
	dev, ok := findBranch(branches, "dev")
	if !ok || dev.IsDefault {
		t.Fatalf("expected dev not default, got %+v", branches)
	}
}

func TestGitLabListBranches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/branches") {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "main", "default": true},
				{"name": "release", "default": false},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	p, err := NewProvider(config.OAuthProviderConfig{
		ID: "gitlab", Type: "gitlab", Name: "GitLab",
		BaseURL: srv.URL, InternalURL: srv.URL,
		ClientID: "cid", ClientSecret: "csec", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	branches, err := p.ListBranches(context.Background(), "tok", "team/notes")
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("expected 2 branches, got %+v", branches)
	}
	main, ok := findBranch(branches, "main")
	if !ok || !main.IsDefault {
		t.Fatalf("expected main marked default, got %+v", branches)
	}
}

func TestGiteaListBranchesMarksDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/alice/notes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "full_name": "alice/notes", "name": "notes",
				"private": true, "clone_url": "http://gitea.local/alice/notes.git",
				"default_branch": "main",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/alice/notes/branches":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "feature"}, {"name": "main"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewProvider(config.OAuthProviderConfig{
		ID: "gitea", Type: "gitea", Name: "Gitea",
		BaseURL: srv.URL, InternalURL: srv.URL,
		ClientID: "cid", ClientSecret: "csec", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	branches, err := p.ListBranches(context.Background(), "tok", "alice/notes")
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("expected 2 branches, got %+v", branches)
	}
	main, ok := findBranch(branches, "main")
	if !ok || !main.IsDefault {
		t.Fatalf("expected main marked default, got %+v", branches)
	}
}
