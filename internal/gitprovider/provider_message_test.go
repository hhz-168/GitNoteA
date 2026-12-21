package gitprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/config"
)

/*
ProviderMessage 的重點：把「分類用的哨兵」剝掉，只留平台原文。
它是介面上唯一會告訴使用者「到底哪個 scope 不夠」的東西，
剝錯就會退回一句沒有資訊的中文（正是這次要修的 bug）。
*/
func TestProviderMessageStripsSentinel(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"裸 forbidden", ErrForbidden, ""},
		{"裸 unauthorized", ErrUnauthorized, ""},
		{
			"gitea 缺 scope",
			fmt.Errorf("%w: %s", ErrForbidden, "token does not have at least one of required scope(s): write:repository"),
			"token does not have at least one of required scope(s): write:repository",
		},
		{"gitlab 缺 scope", fmt.Errorf("%w: %s", ErrForbidden, "insufficient_scope"), "insufficient_scope"},
		{"repo 已存在不重複哨兵", ErrRepoExists, ""},
		{"非哨兵錯誤照原樣回", errors.New("boom"), "boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProviderMessage(tc.err); got != tc.want {
				t.Fatalf("ProviderMessage() = %q, want %q", got, tc.want)
			}
		})
	}
}

/*
401 也要保留原文：Gitea 對無效 Token 回 `{"message":"token is required"}`，
以前直接丟成裸 ErrUnauthorized，使用者只會看到一句「授權已失效」。
*/
func TestGiteaCreateRepoKeepsAPIErrorMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/user/repos" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": "token does not have at least one of required scope(s): write:repository",
			"url":     "https://gitea.example/api/swagger",
		})
	}))
	defer srv.Close()

	prov := NewGiteaForTest(t, srv.URL)
	_, err := prov.CreateRepo(context.Background(), "tok", CreateRepoRequest{Name: "ss2"})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("want ErrForbidden, got %v", err)
	}
	msg := ProviderMessage(err)
	if !strings.Contains(msg, "write:repository") {
		t.Fatalf("平台原文被丟掉了：%q", msg)
	}
}

func NewGiteaForTest(t *testing.T, baseURL string) Provider {
	t.Helper()
	p, err := NewProvider(config.OAuthProviderConfig{
		ID:      "gitea-test",
		Type:    "gitea",
		Name:    "Gitea",
		BaseURL: baseURL,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p
}
