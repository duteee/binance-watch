package api

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/gorilla/websocket"
)

// Hub 前端 WebSocket 广播中枢。
type Hub struct {
	mu      sync.RWMutex
	clients map[*websocket.Conn]*sync.Mutex
}

func NewHub() *Hub { return &Hub{clients: map[*websocket.Conn]*sync.Mutex{}} }

func (h *Hub) Register(c *websocket.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clients[c] = &sync.Mutex{}
	slog.Debug("ws client connected", "clients", len(h.clients))
}

func (h *Hub) Unregister(c *websocket.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	_ = c.Close()
}

func (h *Hub) Broadcast(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c, wm := range h.clients {
		wm.Lock()
		_ = c.SetWriteDeadline(deadlineNowPlus())
		if err := c.WriteMessage(websocket.TextMessage, b); err != nil {
			// 写失败的连接在读循环中回收，这里只记录
			slog.Debug("ws broadcast write failed", "err", err)
		}
		wm.Unlock()
	}
}

type wsEvent struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

func (h *Hub) BroadcastEvent(typ string, data any) {
	h.Broadcast(wsEvent{Type: typ, Data: data})
}
