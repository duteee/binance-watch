package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"
)

// 系统日志审查：把可在全部账户间共享的结构化日志捕获成 LogEntry 环形缓冲，两个出口：
//   - GET /api/logs 拉取快照（页面打开抽屉时回填）
//   - WS 事件 "log" 实时推送（前端 Footer 计数与抽屉 live tail）
// 原 JSON stdout 输出保持不变（部署侧采集不受影响），捕获只是旁路镜像。
// 来源自动归类：按调用文件路径映射 internal/<包> -> 包名，显式 source 属性优先。

// LogEntry 一条结构化日志（前后端统一契约，字段对齐 frontend/src/lib/types.ts）。
type LogEntry struct {
	Seq    int64          `json:"seq"`
	TS     string         `json:"ts"`
	Level  string         `json:"level"`
	Source string         `json:"source"`
	Msg    string         `json:"msg"`
	Fields map[string]any `json:"fields,omitempty"`
	Loc    string         `json:"loc,omitempty"`
	Origin string         `json:"origin"`
}

type LogHub struct {
	mu      sync.RWMutex
	entries []LogEntry
	cap     int
	seq     int64
	subs    []func(LogEntry)
}

func NewLogHub(capacity int) *LogHub {
	if capacity <= 0 {
		capacity = 1000
	}
	return &LogHub{entries: make([]LogEntry, 0, capacity), cap: capacity}
}

var defaultLogHub = NewLogHub(1000)

// DefaultLogHub 进程级单例日志中枢（组合根经 InstallLogCapture 装配）。
func DefaultLogHub() *LogHub { return defaultLogHub }

// Subscribe 注册新条目回调（仅 Server 装配时订阅一次做 WS 广播）。
func (h *LogHub) Subscribe(fn func(LogEntry)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs = append(h.subs, fn)
}

// 日志抽屉和 WS 广播都没有账户版本，切换后也会回放历史。账户日志只保留在
// 原始日志中。行情监控明确使用空 account，仍向所有页面报告告警和恢复。
func (e LogEntry) accountScoped() bool {
	if id, ok := e.Fields["account"]; ok && id != "" {
		return true
	}
	// 手工交易、策略、回测和账户管理的旧调用点没有记录 account。
	if e.Source == "api" {
		for _, key := range []string{"symbol", "closed", "strategy", "id", "from", "target"} {
			if _, ok := e.Fields[key]; ok {
				return true
			}
		}
	}
	_, seeded := e.Fields["maxId"]
	return e.Source == "main" && seeded
}

func (h *LogHub) add(e LogEntry) {
	if e.accountScoped() {
		return
	}
	h.mu.Lock()
	h.seq++
	e.Seq = h.seq
	h.entries = append(h.entries, e)
	if len(h.entries) > h.cap {
		h.entries = append([]LogEntry(nil), h.entries[len(h.entries)-h.cap:]...)
	}
	subs := make([]func(LogEntry), len(h.subs))
	copy(subs, h.subs)
	h.mu.Unlock()
	for _, fn := range subs {
		fn(e)
	}
}

// Snapshot 按级别/来源/关键字过滤后返回时间顺序的尾部 limit 条（limit<=0 取全部）。
func (h *LogHub) Snapshot(level, source, q string, limit int) []LogEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]LogEntry, 0, len(h.entries))
	level = strings.ToUpper(strings.TrimSpace(level))
	q = strings.ToLower(strings.TrimSpace(q))
	for _, e := range h.entries {
		if level != "" && e.Level != level {
			continue
		}
		if source != "" && e.Source != source {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Msg+" "+e.Source), q) && !strings.Contains(strings.ToLower(fmt.Sprint(e.Fields)), q) {
			continue
		}
		out = append(out, e)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// sourceFromFile 按调用文件推导来源模块（internal/<包>/... -> 包名；cmd/server -> main）。
func sourceFromFile(file string) string {
	p := filepath.ToSlash(file)
	if strings.Contains(p, "cmd/server") {
		return "main"
	}
	if i := strings.Index(p, "/internal/"); i >= 0 {
		rest := p[i+len("/internal/"):]
		if j := strings.Index(rest, "/"); j > 0 {
			return rest[:j]
		}
		return strings.TrimSuffix(rest, ".go")
	}
	return "app"
}

func attrValue(a slog.Attr) any {
	v := a.Value.Resolve().Any()
	switch t := v.(type) {
	case error:
		return t.Error()
	case time.Time:
		return t.Format(time.RFC3339Nano)
	case time.Duration:
		return t.String()
	default:
		return v
	}
}

// captureHandler 旁路捕获：先转换字段进 Hub，再委托原 JSON Handler 落盘 stdout。
// depth 防递归：广播投递失败分支可能再打日志，嵌套超过 2 层只落盘不再捕获。
type captureHandler struct {
	next  slog.Handler
	hub   *LogHub
	attrs []slog.Attr
	depth *atomic.Int32
}

// Enabled 恒 true：DEBUG 也要进捕获供抽屉审查，但委托底层时仍按其 LevelInfo 过滤，
// 所以 stdout 落盘行为与原实现完全一致（捕获只是旁路镜像）。
func (h *captureHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *captureHandler) Handle(ctx context.Context, r slog.Record) error {
	d := h.depth.Add(1)
	defer h.depth.Add(-1)
	if d <= 2 {
		source := "app"
		locFile, locLine := "", 0
		if r.PC != 0 {
			fr, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
			locFile, locLine = fr.File, fr.Line
			source = sourceFromFile(locFile)
		}
		fields := map[string]any{}
		collect := func(a slog.Attr) {
			a.Value = a.Value.Resolve()
			if a.Key == "source" && a.Value.Kind() == slog.KindString {
				source = a.Value.String()
				return
			}
			if a.Key == "" {
				return
			}
			fields[a.Key] = attrValue(a)
		}
		for _, a := range h.attrs {
			collect(a)
		}
		r.Attrs(func(a slog.Attr) bool {
			collect(a)
			return true
		})
		e := LogEntry{
			TS: r.Time.Format(time.RFC3339Nano), Level: levelName(r.Level),
			Source: source, Msg: r.Message, Origin: "backend",
		}
		if len(fields) > 0 {
			e.Fields = fields
		}
		if locFile != "" {
			e.Loc = fmt.Sprintf("%s:%d", filepath.Base(locFile), locLine)
		}
		h.hub.add(e)
	}
	return h.next.Handle(ctx, r)
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := append([]slog.Attr(nil), h.attrs...)
	cp = append(cp, attrs...)
	return &captureHandler{next: h.next.WithAttrs(attrs), hub: h.hub, attrs: cp, depth: h.depth}
}

func (h *captureHandler) WithGroup(_ string) slog.Handler { return h }

// InstallLogCapture 安装捕获 Handler 为默认 logger（组合根在启动最早期调用，幂等）。
// 底层仍是 JSON->stdout（LevelInfo，与原行为一致），捕获为旁路镜像，不影响落盘。
func InstallLogCapture() *LogHub {
	installLogOnce.Do(func() {
		base := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			Level:     slog.LevelInfo,
			AddSource: true,
		})
		slog.SetDefault(slog.New(&captureHandler{
			next: base, hub: defaultLogHub, depth: &atomic.Int32{},
		}))
	})
	return defaultLogHub
}

var installLogOnce sync.Once

// broadcastLogEntry 把条目推给全部 WS 客户端：同包直投递，队列满即丢弃且不打日志
// （避免「投递失败打日志 -> 捕获 -> 再投递」的递归）。
func (h *Hub) broadcastLogEntry(e LogEntry) {
	b, err := json.Marshal(wsEvent{Type: "log", Data: e})
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.clients {
		select {
		case c.send <- b:
		default:
		}
	}
}

// handleLogs 系统日志快照：?level=ERROR&source=market&q=kw&limit=300（前端抽屉打开时回填）。
func (s *Server) handleLogs(c echo.Context) error {
	limit := 300
	if v := c.QueryParam("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	return c.JSON(200, DefaultLogHub().Snapshot(c.QueryParam("level"), c.QueryParam("source"), c.QueryParam("q"), limit))
}
