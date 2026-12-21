package gitprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/houzin/webnote/internal/config"
)

// Gitea API 的 repo 物件中 private 與 internal 是兩個獨立布爾欄位：
// 組織內部（limited）儲存庫為 private=false, internal=true。程式若只看 private 會把它誤判為 public。
func TestGiteaRepoVisibilityPublicInternalPrivate(t *testing.T) {
	repoObj := func(id int, name string, private, internal bool) map[string]any {
		return map[string]any{
			"id": id, "full_name": "HAOFU/" + name, "name": name,
			"private": private, "internal": internal,
			"clone_url": "http://gitea.browser/HAOFU/" + name + ".git", "default_branch": "main",
			"permissions": map[string]bool{"push": true},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				repoObj(1, "pub", false, false),
				repoObj(2, "haofutech_webhome", false, true), // 組織內部
				repoObj(3, "priv", true, false),
			})
		case "/api/v1/repos/HAOFU/haofutech_webhome":
			_ = json.NewEncoder(w).Encode(repoObj(2, "haofutech_webhome", false, true))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gt, err := NewProvider(config.OAuthProviderConfig{
		ID: "gitea", Type: "gitea", Name: "Gitea",
		BaseURL: "http://gitea.browser", InternalURL: srv.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	repos, err := gt.ListWritableRepos(context.Background(), "tok")
	if err != nil || len(repos) != 3 {
		t.Fatalf("list repos failed: %+v err=%v", repos, err)
	}
	want := map[string]struct {
		vis     string
		private bool
		exposed bool
	}{
		"HAOFU/pub":               {VisibilityPublic, false, true},
		"HAOFU/haofutech_webhome": {VisibilityInternal, false, true},
		"HAOFU/priv":              {VisibilityPrivate, true, false},
	}
	for _, r := range repos {
		w := want[r.FullName]
		if r.Visibility != w.vis || r.Private != w.private || r.EffectiveVisibility() != w.vis || r.IsExposed() != w.exposed {
			t.Errorf("%s: got visibility=%q private=%v exposed=%v, want %+v", r.FullName, r.Visibility, r.Private, r.IsExposed(), w)
		}
	}

	one, err := gt.GetRepo(context.Background(), "tok", "HAOFU/haofutech_webhome")
	if err != nil {
		t.Fatal(err)
	}
	if one.Visibility != VisibilityInternal || one.Private || !one.IsExposed() {
		t.Fatalf("internal repo must be non-private and exposed, got %+v", one)
	}
}

func TestGitLabAndGitHubVisibility(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects":
			p := func(id int, vis string) map[string]any {
				return map[string]any{
					"id": id, "path_with_namespace": "team/" + vis, "name": vis, "visibility": vis,
					"http_url_to_repo": "http://gitlab.internal/team/" + vis + ".git", "default_branch": "main",
				}
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{p(1, "public"), p(2, "internal"), p(3, "private")})
		case "/user/repos":
			g := func(id int, name string, private bool, vis string) map[string]any {
				m := map[string]any{"id": id, "full_name": "o/" + name, "name": name, "private": private, "clone_url": "http://x/o/" + name + ".git"}
				if vis != "" {
					m["visibility"] = vis
				}
				return m
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				g(1, "pub", false, "public"),
				g(2, "ent-internal", true, "internal"), // GitHub Enterprise 的 internal 會同時回傳 private=true
				g(3, "priv", true, "private"),
				g(4, "legacy-private", true, ""),
				g(5, "legacy-public", false, ""),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gl, err := NewProvider(config.OAuthProviderConfig{
		ID: "gl", Type: "gitlab", Name: "GitLab", BaseURL: "http://gitlab.internal", InternalURL: srv.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	repos, err := gl.ListWritableRepos(context.Background(), "tok")
	if err != nil || len(repos) != 3 {
		t.Fatalf("gitlab list failed: %+v err=%v", repos, err)
	}
	wantGL := []string{VisibilityPublic, VisibilityInternal, VisibilityPrivate}
	for i, r := range repos {
		if r.Visibility != wantGL[i] || r.Private != (wantGL[i] == VisibilityPrivate) {
			t.Errorf("gitlab %s: got %q private=%v", r.FullName, r.Visibility, r.Private)
		}
	}

	gh, err := NewProvider(config.OAuthProviderConfig{
		ID: "gh", Type: "github", Name: "GitHub", BaseURL: srv.URL, InternalURL: srv.URL,
		ClientID: "c", ClientSecret: "s", Allow: config.AllowRule{Any: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	ghRepos, err := gh.ListWritableRepos(context.Background(), "tok")
	if err != nil || len(ghRepos) != 5 {
		t.Fatalf("github list failed: %+v err=%v", ghRepos, err)
	}
	wantGH := []string{VisibilityPublic, VisibilityInternal, VisibilityPrivate, VisibilityPrivate, VisibilityPublic}
	for i, r := range ghRepos {
		if r.EffectiveVisibility() != wantGH[i] {
			t.Errorf("github %s: got %q want %q", r.FullName, r.EffectiveVisibility(), wantGH[i])
		}
	}
}

// 未填 Visibility 的 RemoteRepo（舊 mock / 舊程式）依 Private 推導，維持向後相容。
func TestRemoteRepoEffectiveVisibilityFallback(t *testing.T) {
	if v := (RemoteRepo{Private: true}).EffectiveVisibility(); v != VisibilityPrivate {
		t.Errorf("private fallback got %q", v)
	}
	if v := (RemoteRepo{}).EffectiveVisibility(); v != VisibilityPublic {
		t.Errorf("public fallback got %q", v)
	}
	if !(RemoteRepo{Visibility: VisibilityInternal}).IsExposed() {
		t.Error("internal must be exposed")
	}
}
