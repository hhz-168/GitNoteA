package handler

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// loginLimiter 針對密碼登入（/auth/login）的失敗次數做記憶體限流，防止線上暴力猜密碼。
//
// 分三層計數，任一層達門檻就暫停該層的嘗試：
//   - 同 IP＋同帳號：門檻最低，擋單一來源對單一帳號的猜測；
//   - 同帳號：擋分散 IP 對同一帳號的猜測（門檻較高，降低被惡意輸錯鎖住真正管理員的機會）；
//   - 同 IP：擋單一來源輪流猜多個帳號。
//
// 暫停時間逐次加倍（base → 2×base → …，上限 maxBlock），而不是永久鎖帳號：
// 永久鎖定會讓攻擊者故意輸錯就能把真正的管理員擋在門外。
// 計數只存在記憶體（單實例部署）；重啟即歸零，屬可接受的取捨。
type loginLimiter struct {
	mu      sync.Mutex
	rules   []loginLimitRule
	entries map[string]*loginFailState
	now     func() time.Time
	lastGC  time.Time
}

type loginLimitRule struct {
	prefix    string
	threshold int
}

type loginFailState struct {
	fails        int
	windowStart  time.Time
	strikes      int
	blockedUntil time.Time
	lastSeen     time.Time
}

const (
	loginFailWindow   = 15 * time.Minute
	loginBaseBlock    = time.Minute
	loginMaxBlock     = 30 * time.Minute
	loginStrikeExpiry = time.Hour
)

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		rules: []loginLimitRule{
			{prefix: "ipuser", threshold: 5},
			{prefix: "user", threshold: 20},
			{prefix: "ip", threshold: 30},
		},
		entries: make(map[string]*loginFailState),
		now:     time.Now,
	}
}

func (l *loginLimiter) keys(ip, username string) []string {
	user := strings.ToLower(strings.TrimSpace(username))
	out := make([]string, 0, len(l.rules))
	for _, r := range l.rules {
		switch r.prefix {
		case "ipuser":
			out = append(out, "ipuser:"+ip+"\x00"+user)
		case "user":
			out = append(out, "user:"+user)
		case "ip":
			out = append(out, "ip:"+ip)
		}
	}
	return out
}

// retryAfter 回傳仍需等待的時間；0 表示可以嘗試。
func (l *loginLimiter) retryAfter(ip, username string) time.Duration {
	if l == nil {
		return 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	var wait time.Duration
	for _, k := range l.keys(ip, username) {
		if st, ok := l.entries[k]; ok && st.blockedUntil.After(now) {
			if d := st.blockedUntil.Sub(now); d > wait {
				wait = d
			}
		}
	}
	return wait
}

// recordFailure 記錄一次失敗；若因此觸發暫停，回傳暫停時間（否則 0）。
func (l *loginLimiter) recordFailure(ip, username string) time.Duration {
	if l == nil {
		return 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gcLocked(now)

	var blocked time.Duration
	for i, k := range l.keys(ip, username) {
		st := l.entries[k]
		if st == nil || now.Sub(st.lastSeen) > loginStrikeExpiry {
			st = &loginFailState{windowStart: now}
			l.entries[k] = st
		}
		st.lastSeen = now
		if now.Sub(st.windowStart) > loginFailWindow {
			st.fails = 0
			st.windowStart = now
		}
		st.fails++
		if st.fails < l.rules[i].threshold {
			continue
		}
		d := loginBaseBlock << st.strikes
		if d > loginMaxBlock || d <= 0 {
			d = loginMaxBlock
		}
		st.strikes++
		st.fails = 0
		st.windowStart = now
		st.blockedUntil = now.Add(d)
		if d > blocked {
			blocked = d
		}
	}
	return blocked
}

// recordSuccess 登入成功後清掉與該帳號相關的計數；同 IP 的整體計數保留，
// 避免攻擊者用一組自己的有效帳號反覆登入來洗掉 IP 層的失敗紀錄。
func (l *loginLimiter) recordSuccess(ip, username string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range l.keys(ip, username) {
		if !strings.HasPrefix(k, "ip:") {
			delete(l.entries, k)
		}
	}
}

func (l *loginLimiter) gcLocked(now time.Time) {
	if now.Sub(l.lastGC) < loginFailWindow {
		return
	}
	for k, st := range l.entries {
		if now.Sub(st.lastSeen) > loginStrikeExpiry && !st.blockedUntil.After(now) {
			delete(l.entries, k)
		}
	}
	l.lastGC = now
}

func writeLoginThrottled(c *gin.Context, wait time.Duration) {
	secs := int(math.Ceil(wait.Seconds()))
	if secs < 1 {
		secs = 1
	}
	c.Header("Retry-After", strconv.Itoa(secs))
	c.JSON(http.StatusTooManyRequests, gin.H{
		"error":      fmt.Sprintf("登入失敗次數過多，請於 %d 秒後再試", secs),
		"code":       "TOO_MANY_ATTEMPTS",
		"retryAfter": secs,
	})
}
