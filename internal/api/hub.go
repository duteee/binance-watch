package api

import (
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Hub 前端 WebSocket 广播中枢（actor 模型）：每个连接有独立的写协程与缓冲队列，
// Broadcast 只做非阻塞投递——慢客户端只会丢自己的消息（前端可轮询 REST 补齐），
// 不再像旧实现那样串行写全部连接，一个卡死客户端阻塞全场并挡住 Register/Unregister。
const wsSendBuffer = 64

type wsClient struct {
	conn *websocket.Conn
	view string // 仅在 Hub.mu 下访问，随连接一同释放
	send chan []byte
	done chan struct{}
	once sync.Once
}

// close 幂等关闭客户端（注销与写协程退出都可调用）。
func (c *wsClient) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// deliver 非阻塞投递一帧：队列满即丢弃（慢客户端降级，不反压全局广播）。
func (c *wsClient) deliver(b []byte) {
	select {
	case c.send <- b:
	default:
		slog.Debug("ws client send buffer full, dropping message")
	}
}

func (c *wsClient) sendEvent(event wsEvent) {
	b, err := json.Marshal(event)
	if err == nil {
		c.deliver(b)
	}
}

// writeLoop 本客户端唯一的写协程（gorilla ws 写必须串行）：写失败即注销回收。
func (c *wsClient) writeLoop(h *Hub) {
	defer h.Unregister(c)
	for {
		select {
		case <-c.done:
			return
		case b := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				slog.Debug("ws write failed, unregistering client", "err", err)
				return
			}
		}
	}
}

type Hub struct {
	mu      sync.RWMutex
	clients map[*wsClient]struct{}
}

func NewHub() *Hub { return &Hub{clients: map[*wsClient]struct{}{}} }

// ViewedSymbols only supplies optional display demand. The feed intersects it
// with its own pool. A client cannot add symbols or remove another consumer.
func (s *Server) ViewedSymbols() map[string]bool {
	views := map[string]bool{}
	s.hub.mu.RLock()
	defer s.hub.mu.RUnlock()
	for c := range s.hub.clients {
		if c.view != "" {
			views[c.view] = true
		}
	}
	return views
}

func (h *Hub) recordView(client *wsClient, data []byte) {
	var m struct {
		Type   string `json:"type"`
		Symbol string `json:"symbol"`
	}
	if json.Unmarshal(data, &m) != nil || m.Type != "view" || len(m.Symbol) > 128 {
		return
	}
	h.mu.Lock()
	client.view = m.Symbol
	h.mu.Unlock()
}

func (h *Hub) hasClients() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients) > 0
}

// Register 登记新连接并启动其写协程，返回句柄供定向投递/注销。
func (h *Hub) Register(conn *websocket.Conn) *wsClient {
	c := &wsClient{
		conn: conn,
		send: make(chan []byte, wsSendBuffer),
		done: make(chan struct{}),
	}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	n := len(h.clients)
	h.mu.Unlock()
	slog.Debug("ws client connected", "clients", n)
	go c.writeLoop(h)
	return c
}

// Unregister 注销并关闭连接（与写协程退出路径共用，幂等）。
func (h *Hub) Unregister(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	c.close()
}

// Broadcast 向全部在线连接非阻塞分发同一帧字节（只序列化一次）。
func (h *Hub) Broadcast(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.clients {
		c.deliver(b)
	}
}

type wsEvent struct {
	Type            string `json:"type"`
	Data            any    `json:"data,omitempty"`
	AccountRevision string `json:"accountRevision,omitempty"`
}

func (h *Hub) BroadcastEvent(typ string, data any) {
	h.Broadcast(wsEvent{Type: typ, Data: data})
}

// Bind a market-independent account event to the selector that authorized it.
// A late delivery after a foreground switch must not populate the next tab.
func (h *Hub) BroadcastAccountEvent(revision, typ string, data any) {
	h.Broadcast(wsEvent{Type: typ, Data: data, AccountRevision: revision})
}
