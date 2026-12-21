package gitprovider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizePATBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "github", in: "https://github.com", want: "https://github.com"},
		{name: "trailing slash", in: "https://github.com/", want: "https://github.com"},
		{name: "on-prem with port", in: "http://192.168.8.8:30009/", want: "http://192.168.8.8:30009"},
		{name: "path prefix", in: "https://example.com/git/", want: "https://example.com/git"},
		{name: "uppercase host", in: "HTTPS://GitHub.COM", want: "https://github.com"},
		{name: "empty", in: "   ", wantErr: true},
		{name: "no scheme", in: "github.com", wantErr: true},
		{name: "ftp scheme", in: "ftp://github.com", wantErr: true},
		{name: "embedded credentials", in: "https://user:pass@github.com", wantErr: true},
		{name: "query string", in: "https://github.com?token=abc", wantErr: true},
		{name: "fragment", in: "https://github.com#x", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizePATBaseURL(tc.in)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidPATBaseURL) {
					t.Fatalf("expected ErrInvalidPATBaseURL, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPATProviderIDStable(t *testing.T) {
	a := PATProviderID("gitea", "http://192.168.8.8:30009")
	b := PATProviderID("gitea", "http://192.168.8.8:30009/")
	if a != b {
		t.Fatalf("trailing slash must not change provider id: %q vs %q", a, b)
	}
	if !IsPATProviderID(a) {
		t.Fatalf("expected PAT provider id prefix, got %q", a)
	}
	if IsPATProviderID("gitea") {
		t.Fatalf("oauth provider id must not be treated as PAT")
	}
	if other := PATProviderID("github", "https://github.com"); other == a {
		t.Fatalf("different provider/host must produce different ids")
	}
}

func TestNewPATProviderRejectsUnsupportedType(t *testing.T) {
	if _, err := NewPATProvider("bitbucket", "https://bitbucket.org"); !errors.Is(err, ErrUnsupportedPATProvider) {
		t.Fatalf("expected ErrUnsupportedPATProvider, got %v", err)
	}
	if _, err := NewPATProvider("gitea", "not-a-url"); !errors.Is(err, ErrInvalidPATBaseURL) {
		t.Fatalf("expected ErrInvalidPATBaseURL, got %v", err)
	}
}

func TestNewPATProviderTalksToGiteaAPI(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       7,
				"login":    "bob",
				"full_name": "Bob Lin",
				"email":    "bob@example.com",
			})
		case "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":             11,
					"full_name":      "bob/notes",
					"name":           "notes",
					"private":        true,
					"clone_url":      srvURL(r) + "/bob/notes.git",
					"default_branch": "main",
					"permissions":    map[string]bool{"push": true},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prov, err := NewPATProvider("gitea", srv.URL)
	if err != nil {
		t.Fatalf("NewPATProvider: %v", err)
	}
	if prov.ID() != PATProviderID("gitea", srv.URL) {
		t.Fatalf("unexpected id: %q", prov.ID())
	}
	u, err := prov.GetUser(context.Background(), "pat-token")
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if u.Login != "bob" || u.RemoteID != "7" {
		t.Fatalf("unexpected user: %+v", u)
	}
	if gotAuth != "Bearer pat-token" {
		t.Fatalf("token must be sent as bearer, got %q", gotAuth)
	}
	repos, err := prov.ListWritableRepos(context.Background(), "pat-token")
	if err != nil {
		t.Fatalf("ListWritableRepos: %v", err)
	}
	if len(repos) != 1 || repos[0].FullName != "bob/notes" {
		t.Fatalf("unexpected repos: %+v", repos)
	}
	if prov.GitAuthUsername("bob") != "bob" {
		t.Fatalf("gitea must use login as git username")
	}
}

func TestPATProviderAuthUsernameRules(t *testing.T) {
	cases := []struct {
		providerType string
		baseURL      string
		login        string
		wantUser     string
	}{
		{"github", "https://github.com", "bob", "x-access-token"},
		{"gitlab", "https://gitlab.com", "bob", "oauth2"},
		{"gitea", "http://127.0.0.1:33000", "bob", "bob"},
	}
	for _, tc := range cases {
		prov, err := NewPATProvider(tc.providerType, tc.baseURL)
		if err != nil {
			t.Fatalf("%s: NewPATProvider: %v", tc.providerType, err)
		}
		if prov.Type() != tc.providerType {
			t.Fatalf("%s: unexpected type %q", tc.providerType, prov.Type())
		}
		if got := prov.GitAuthUsername(tc.login); got != tc.wantUser {
			t.Fatalf("%s: git auth username = %q, want %q", tc.providerType, got, tc.wantUser)
		}
		if !IsPATProviderID(prov.ID()) {
			t.Fatalf("%s: unexpected provider id %q", tc.providerType, prov.ID())
		}
	}
}

func srvURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func TestPATProviderMapsUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"unauthorized"}`))
	}))
	defer srv.Close()

	prov, err := NewPATProvider("github", srv.URL)
	if err != nil {
		t.Fatalf("NewPATProvider: %v", err)
	}
	_, err = prov.GetUser(context.Background(), "bad-token")
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	if strings.Contains(err.Error(), "bad-token") {
		t.Fatalf("error must not contain token: %v", err)
	}
}
