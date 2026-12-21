package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// shareSearchLimiter 針對公開分享（/s/:token）的搜尋端點做簡單的記憶體限流。
//
// 公開分享的 token 本身即是唯一憑證，若無限流，任何人都能拿一個公開連結
// 當成全文檢索 API 反覆查詢，藉此探測分享範圍內的內容。這裡用「固定視窗 +
// 只保留最近 max 次」的滑動計數，key 取 token 的雜湊，避免在記憶體中存放明文 token。
type shareSearchLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
	lastGC time.Time
}

func newShareSearchLimiter(max int, window time.Duration) *shareSearchLimiter {
	if max <= 0 {
		max = 30
	}
	if window <= 0 {
		window = time.Minute
	}
	return &shareSearchLimiter{
		max:    max,
		window: window,
		hits:   make(map[string][]time.Time),
		lastGC: time.Now(),
	}
}

func shareSearchLimiterKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:16])
}

// allow 回報此次請求是否放行；放行時同時記錄時間戳。
func (l *shareSearchLimiter) allow(key string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	// 偶發清理：避免過期 key 無限累積
	if now.Sub(l.lastGC) > l.window {
		for k, stamps := range l.hits {
			alive := stamps[:0]
			for _, t := range stamps {
				if t.After(cutoff) {
					alive = append(alive, t)
				}
			}
			if len(alive) == 0 {
				delete(l.hits, k)
			} else {
				l.hits[k] = alive
			}
		}
		l.lastGC = now
	}

	stamps := l.hits[key]
	kept := stamps[:0]
	for _, t := range stamps {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}
