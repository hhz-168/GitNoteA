package gitprovider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/config"
)

func TestGitHubProviderFlowWithMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "gh-code" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "gho_12345",
				"token_type":   "bearer",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			if r.Header.Get("Authorization") != "Bearer gho_12345" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         42,
				"login":      "alice",
				"name":       "Alice Chen",
				"avatar_url": "https://avatars/alice.png",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             1,
					"full_name":      "alice/notes",
					"name":           "notes",
					"private":        true,
					"clone_url":      "https://github.com/alice/notes.git",
					"default_branch": "main",
					"size":           1024,
					"permissions":    map[string]bool{"push": true},
				},
				{
					"id":          2,
					"full_name":   "org/readonly",
					"name":        "readonly",
					"private":     false,
					"clone_url":   "https://github.com/org/readonly.git",
					"permissions": map[string]bool{"push": false},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/user/repos":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["private"] != true || body["auto_init"] != false {
				t.Fatalf("expected private repo without README auto init, got %+v", body)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             3,
				"full_name":      "alice/" + body["name"].(string),
				"name":           body["name"],
				"private":        true,
				"clone_url":      "https://github.com/alice/" + body["name"].(string) + ".git",
				"default_branch": "main",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewProvider(config.OAuthProviderConfig{
		ID:           "github",
		Type:         "github",
		Name:         "GitHub",
		BaseURL:      "https://github.com",
		InternalURL:  srv.URL,
		ClientID:     "cid",
		ClientSecret: "csec",
		Allow:        config.AllowRule{Users: []string{"alice"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	authURL := p.AuthorizeURL("st-1", "https://note.company.com/api/v1/auth/oauth/github/callback")
	if !strings.HasPrefix(authURL, "https://github.com/login/oauth/authorize?") || !strings.Contains(authURL, "scope=read%3Auser+repo") {
		t.Fatalf("unexpected authorize url: %s", authURL)
	}

	tok, err := p.ExchangeCode(context.Background(), "gh-code", "https://note.company.com/cb")
	if err != nil || tok.AccessToken != "gho_12345" {
		t.Fatalf("ExchangeCode failed: %+v, err=%v", tok, err)
	}
	if _, err := p.RefreshToken(context.Background(), "x"); !errors.Is(err, ErrRefreshUnsupported) {
		t.Fatalf("expected ErrRefreshUnsupported for GitHub, got %v", err)
	}

	user, err := p.GetUser(context.Background(), tok.AccessToken)
	if err != nil || user.RemoteID != "42" || user.Login != "alice" {
		t.Fatalf("GetUser failed: %+v, err=%v", user, err)
	}

	repos, err := p.ListWritableRepos(context.Background(), tok.AccessToken)
	if err != nil || len(repos) != 1 || repos[0].FullName != "alice/notes" {
		t.Fatalf("expected 1 writable repo, got %+v, err=%v", repos, err)
	}

	created, err := p.CreateRepo(context.Background(), tok.AccessToken, CreateRepoRequest{Name: "my-vault"})
	if err != nil || created.FullName != "alice/my-vault" || !created.Private {
		t.Fatalf("CreateRepo failed: %+v, err=%v", created, err)
	}
}

func TestGitLabAndGiteaProvidersAndRefresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") == "refresh_token" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "gl_acc_2",
					"refresh_token": "gl_ref_2",
					"expires_in":    7200,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "gl_acc_1",
				"refresh_token": "gl_ref_1",
				"expires_in":    7200,
			})
		case r.URL.Path == "/api/v4/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       99,
				"username": "bob",
				"name":     "Bob",
			})
		case r.URL.Path == "/api/v4/projects" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":                  5,
					"path_with_namespace": "team/sub/notes",
					"name":                "notes",
					"visibility":          "private",
					"http_url_to_repo":    "http://gitlab.internal/team/sub/notes.git",
					"default_branch":      "main",
					"statistics":          map[string]int64{"repository_size": 20480},
				},
			})
		case r.URL.Path == "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "gt_acc_1",
				"refresh_token": "gt_ref_1",
				"expires_in":    3600,
			})
		case r.URL.Path == "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        7,
				"login":     "carol",
				"full_name": "Carol",
			})
		case r.URL.Path == "/api/v1/user/repos" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             8,
					"full_name":      "carol/vault",
					"name":           "vault",
					"private":        true,
					"clone_url":      "http://gitea.browser/carol/vault.git",
					"default_branch": "main",
					"permissions":    map[string]bool{"push": true},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gl, err := NewProvider(config.OAuthProviderConfig{
		ID:           "gitlab",
		Type:         "gitlab",
		Name:         "GitLab",
		BaseURL:      "http://gitlab.internal",
		InternalURL:  srv.URL,
		ClientID:     "glc",
		ClientSecret: "gls",
		Allow:        config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := gl.ExchangeCode(context.Background(), "c", "http://localhost/cb")
	if err != nil || tok.AccessToken != "gl_acc_1" {
		t.Fatalf("gitlab exchange failed: %+v, err=%v", tok, err)
	}
	refTok, err := gl.RefreshToken(context.Background(), tok.RefreshToken)
	if err != nil || refTok.AccessToken != "gl_acc_2" || refTok.RefreshToken != "gl_ref_2" {
		t.Fatalf("gitlab refresh failed: %+v, err=%v", refTok, err)
	}
	repos, err := gl.ListWritableRepos(context.Background(), refTok.AccessToken)
	if err != nil || len(repos) != 1 || repos[0].FullName != "team/sub/notes" || !repos[0].Private {
		t.Fatalf("gitlab repos failed: %+v, err=%v", repos, err)
	}

	gt, err := NewProvider(config.OAuthProviderConfig{
		ID:           "gitea",
		Type:         "gitea",
		Name:         "Gitea",
		BaseURL:      "http://gitea.browser",
		InternalURL:  srv.URL,
		ClientID:     "gtc",
		ClientSecret: "gts",
		Allow:        config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := gt.RewriteCloneURL("http://gitea.browser/carol/vault.git"); got != srv.URL+"/carol/vault.git" {
		t.Fatalf("RewriteCloneURL failed: %s", got)
	}
	u, err := gt.GetUser(context.Background(), "gt_acc_1")
	if err != nil || u.RemoteID != "7" || u.Login != "carol" {
		t.Fatalf("gitea GetUser failed: %+v, err=%v", u, err)
	}
}

func TestValidateRepoFullName(t *testing.T) {
	valid := []string{"alice/notes", "group/sub/project-1.2", "org/my_repo"}
	for _, v := range valid {
		if err := ValidateRepoFullName(v); err != nil {
			t.Errorf("expected %q valid, got %v", v, err)
		}
	}
	invalid := []string{"", "single", "../escape/repo", "alice/../bob", "alice/.git", "a/b c", "/a/b", "a/b/", "a\\b"}
	for _, iv := range invalid {
		if err := ValidateRepoFullName(iv); err == nil {
			t.Errorf("expected %q invalid", iv)
		}
	}
}
