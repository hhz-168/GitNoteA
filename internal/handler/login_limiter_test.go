package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newTestLoginLimiter(now *time.Time) *loginLimiter {
	l := newLoginLimiter()
	l.now = func() time.Time { return *now }
	return l
}

func TestLoginLimiterBlocksAfterThresholdAndBacksOff(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newTestLoginLimiter(&now)

	for i := 0; i < 4; i++ {
		if d := l.recordFailure("1.1.1.1", "admin"); d != 0 {
			t.Fatalf("failure %d should not block yet, got %v", i+1, d)
		}
	}
	if d := l.recordFailure("1.1.1.1", "admin"); d != loginBaseBlock {
		t.Fatalf("5th failure should block for %v, got %v", loginBaseBlock, d)
	}
	if w := l.retryAfter("1.1.1.1", "ADMIN "); w <= 0 {
		t.Fatal("username match must be case/space insensitive")
	}
	// 其他 IP 對同帳號尚未達門檻，不受影響
	if w := l.retryAfter("2.2.2.2", "admin"); w != 0 {
		t.Fatalf("other ip should not be blocked, got %v", w)
	}

	now = now.Add(loginBaseBlock + time.Second)
	if w := l.retryAfter("1.1.1.1", "admin"); w != 0 {
		t.Fatalf("block should expire, still waiting %v", w)
	}
	for i := 0; i < 4; i++ {
		l.recordFailure("1.1.1.1", "admin")
	}
	if d := l.recordFailure("1.1.1.1", "admin"); d != 2*loginBaseBlock {
		t.Fatalf("second block should double to %v, got %v", 2*loginBaseBlock, d)
	}
}

func TestLoginLimiterBlockCappedAtMax(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newTestLoginLimiter(&now)
	var last time.Duration
	for round := 0; round < 10; round++ {
		for i := 0; i < 5; i++ {
			if d := l.recordFailure("1.1.1.1", "admin"); d > 0 {
				last = d
			}
		}
		now = now.Add(last + time.Second)
	}
	if last != loginMaxBlock {
		t.Fatalf("block should be capped at %v, got %v", loginMaxBlock, last)
	}
}

func TestLoginLimiterSuccessResetsUserButKeepsIPCount(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newTestLoginLimiter(&now)
	for i := 0; i < 4; i++ {
		l.recordFailure("1.1.1.1", "admin")
	}
	l.recordSuccess("1.1.1.1", "admin")
	for i := 0; i < 4; i++ {
		if d := l.recordFailure("1.1.1.1", "admin"); d != 0 {
			t.Fatalf("counter should restart after success, blocked at failure %d", i+1)
		}
	}
	if _, ok := l.entries["ip:1.1.1.1"]; !ok {
		t.Fatal("ip-level counter must survive a successful login")
	}
}

func TestLoginLimiterDistributedGuessingBlocksUsername(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newTestLoginLimiter(&now)
	var blocked time.Duration
	for i := 0; i < 20; i++ {
		blocked = l.recordFailure("10.0.0."+strconv.Itoa(i), "admin")
	}
	if blocked == 0 {
		t.Fatal("20 failures from distinct IPs should block the username")
	}
	if w := l.retryAfter("10.9.9.9", "admin"); w <= 0 {
		t.Fatal("a fresh IP should still be blocked for that username")
	}
}

func postLogin(r *gin.Engine, user, pass string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.7:5555"
	r.ServeHTTP(w, req)
	return w
}

func TestLoginEndpointThrottlesBruteForce(t *testing.T) {
	r, _, _ := setupAdminProviderTest(t)

	for i := 0; i < 5; i++ {
		if w := postLogin(r, "admin", "wrong-"+strconv.Itoa(i)); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d %s", i+1, w.Code, w.Body.String())
		}
	}
	// 被暫停期間，即使密碼正確也一律拒絕（不做密碼比對）
	w := postLogin(r, "admin", "admin")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 while throttled, got %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "TOO_MANY_ATTEMPTS") {
		t.Fatalf("expected TOO_MANY_ATTEMPTS code, got %s", w.Body.String())
	}
	secs, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || secs <= 0 || secs > int(loginBaseBlock.Seconds()) {
		t.Fatalf("unexpected Retry-After %q", w.Header().Get("Retry-After"))
	}
}

func TestDefaultAdminCredentialsMustBeChangedFirst(t *testing.T) {
	r, _, _ := setupAdminProviderTest(t)
	adminCK := loginCookie(t, r, "admin", "admin")

	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminCK)
		r.ServeHTTP(w, req)
		return w
	}

	if w := do(http.MethodGet, "/api/v1/admin/providers", ""); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "ADMIN_PASSWORD_CHANGE_REQUIRED") {
		t.Fatalf("providers must be locked while default creds in use: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/api/v1/admin/system-settings", ""); w.Code != http.StatusOK {
		t.Fatalf("system settings must stay readable: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, "/api/v1/admin/system-settings", `{"publicBaseUrl":"https://x.example.com"}`); w.Code != http.StatusForbidden {
		t.Fatalf("other settings must not be writable before password change: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, "/api/v1/admin/system-settings", `{"adminUsername":"admin","adminPassword":"admin"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("re-using the default password must be rejected: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, "/api/v1/admin/system-settings", `{"adminUsername":"admin","adminPassword":"brand-new-pass"}`); w.Code != http.StatusOK {
		t.Fatalf("password change: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/api/v1/admin/providers", ""); w.Code != http.StatusOK {
		t.Fatalf("providers should unlock after password change: %d %s", w.Code, w.Body.String())
	}
}

func TestNoteServiceToggleExposedInAdminAndProviders(t *testing.T) {
	r, _, _ := setupAdminProviderTest(t)
	adminCK := loginCookie(t, r, "admin", "admin")

	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminCK)
		r.ServeHTTP(w, req)
		return w
	}
	// 先改掉預設密碼才能寫入其他設定。
	if w := do(http.MethodPut, "/api/v1/admin/system-settings", `{"adminUsername":"admin","adminPassword":"brand-new-pass"}`); w.Code != http.StatusOK {
		t.Fatalf("password change: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, "/api/v1/admin/system-settings", `{"noteServiceEnabled":false}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"noteServiceEnabled":false`) {
		t.Fatalf("disable note service: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/api/v1/admin/system-settings", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"noteServiceEnabled":false`) {
		t.Fatalf("settings should report disabled: %d %s", w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"noteServiceEnabled":false`) {
		t.Fatalf("providers should report disabled: %d %s", w.Code, w.Body.String())
	}
	// 關閉筆記服務後，直接打 OAuth 登入端點會被導回登入頁並帶錯誤訊息。
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/login", nil))
	if w.Code != http.StatusFound || !strings.Contains(w.Header().Get("Location"), "/login?error=") {
		t.Fatalf("oauth login should be rejected: %d %s", w.Code, w.Header().Get("Location"))
	}
}
