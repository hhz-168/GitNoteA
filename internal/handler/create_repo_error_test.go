package handler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/houzin/webnote/internal/gitprovider"
)

/*
使用者回報：用 Gitea 建庫失敗時，訊息寫著「請改用具備建立權限的 Token（GitLab 需 api）」。
平台名稱寫死、又看不到真正的原因，照著修等於亂猜。這裡鎖住兩件事：
 1. 平台原文要出現在 error 與 detail（前端直接顯示 detail）。
 2. error 不可以再提到特定平台（"GitLab"）。
*/
func TestCreateRepoDeniedPayloadKeepsProviderDetail(t *testing.T) {
	err := fmt.Errorf("%w: %s", gitprovider.ErrForbidden,
		"token does not have at least one of required scope(s): write:repository")
	p := createRepoDeniedPayload(err)

	detail, _ := p["detail"].(string)
	if !strings.Contains(detail, "write:repository") {
		t.Fatalf("detail 少了平台原文：%q", detail)
	}
	msg, _ := p["error"].(string)
	if !strings.Contains(msg, "write:repository") {
		t.Fatalf("error 少了平台原文：%q", msg)
	}
	if strings.Contains(msg, "GitLab") {
		t.Fatalf("訊息不該寫死平台名稱：%q", msg)
	}
	if p["code"] != "FORBIDDEN" {
		t.Fatalf("code = %v, want FORBIDDEN", p["code"])
	}
}

func TestCreateRepoDeniedPayloadWithoutDetail(t *testing.T) {
	p := createRepoDeniedPayload(gitprovider.ErrUnauthorized)
	if p["detail"] != "" {
		t.Fatalf("裸哨兵不該有 detail：%v", p["detail"])
	}
	msg, _ := p["error"].(string)
	if msg == "" || strings.Contains(msg, "GitLab") {
		t.Fatalf("error = %q", msg)
	}
}
