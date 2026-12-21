package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/houzin/webnote/internal/model"
)

// SSEHub 管理依用戶隔離的即時通知連線，確保事件絕不跨用戶推播。
type SSEHub struct {
	mu      sync.RWMutex
	clients map[string]map[chan model.SSEMessage]struct{}
}

func NewSSEHub() *SSEHub {
	return &SSEHub{
		clients: make(map[string]map[chan model.SSEMessage]struct{}),
	}
}

func (h *SSEHub) Broadcast(eventType, relPath string) {
	h.BroadcastForUser("local", eventType, relPath)
}

func (h *SSEHub) BroadcastForUser(userID, eventType, relPath string) {
	if userID == "" {
		userID = "local"
	}
	msg := model.SSEMessage{
		Type:      eventType,
		Path:      relPath,
		Timestamp: time.Now().Format(time.RFC3339),
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	userClients := h.clients[userID]
	for ch := range userClients {
		select {
		case ch <- msg:
		default:
		}
	}
}

// PublishForUser 只推送給指定用戶的 SSE 連線（含結構化 Data，例如 clone 任務快照），絕不跨用戶。
// 高頻的 clone_progress 在連線緩衝滿時直接丟棄；其他事件（clone_done / clone_failed）會短暫等待以降低遺失機率
// （前端另有輪詢 clone-jobs/active 作為保底）。
func (h *SSEHub) PublishForUser(userID string, msg model.SSEMessage) {
	if userID == "" {
		userID = "local"
	}
	if msg.Timestamp == "" {
		msg.Timestamp = time.Now().Format(time.RFC3339)
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.clients[userID] {
		select {
		case ch <- msg:
			continue
		default:
		}
		if msg.Type == "clone_progress" {
			continue
		}
		select {
		case ch <- msg:
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (h *SSEHub) ServeGin(c *gin.Context) {
	userID := c.GetString("userID")
	if userID == "" {
		userID = "local"
	}

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan model.SSEMessage, 16)
	h.mu.Lock()
	if h.clients[userID] == nil {
		h.clients[userID] = make(map[chan model.SSEMessage]struct{})
	}
	h.clients[userID][ch] = struct{}{}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if userMap := h.clients[userID]; userMap != nil {
			delete(userMap, ch)
			if len(userMap) == 0 {
				delete(h.clients, userID)
			}
		}
		h.mu.Unlock()
		close(ch)
	}()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	sendSSE(c.Writer, model.SSEMessage{
		Type:      "heartbeat",
		Timestamp: time.Now().Format(time.RFC3339),
	})
	c.Writer.Flush()

	clientGone := c.Request.Context().Done()
	for {
		select {
		case <-clientGone:
			return
		case msg := <-ch:
			sendSSE(c.Writer, msg)
			c.Writer.Flush()
		case <-ticker.C:
			sendSSE(c.Writer, model.SSEMessage{
				Type:      "heartbeat",
				Timestamp: time.Now().Format(time.RFC3339),
			})
			c.Writer.Flush()
		}
	}
}

func sendSSE(w io.Writer, msg model.SSEMessage) {
	b, _ := json.Marshal(msg)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
}
