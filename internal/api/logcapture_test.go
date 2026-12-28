package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"testing"
)

func TestLogHubExcludesPrivateEntriesFromSnapshotAndPush(t *testing.T) {
	h := NewLogHub(16)
	ws := NewHub()
	client := &wsClient{send: make(chan []byte, 16)}
	ws.clients[client] = struct{}{}
	h.Subscribe(ws.broadcastLogEntry)
	var stdout bytes.Buffer
	log := slog.New(&captureHandler{
		hub: h, next: slog.NewJSONHandler(&stdout, nil), depth: &atomic.Int32{},
	})

	log.With("account", "account-a").Info("strategy signal", "source", "main", "side", "buy")
	log.Warn("监控提醒", "source", "monitoring", "account", "account-b", "check", "持仓数量", "value", 7)
	log.Info("manual close done", "symbol", "BTCUSDT", "realizedPnlUsdt", 12)
	log.Warn("close all executed from UI", "closed", 2)
	log.With("strategy", "private-strategy").Info("backtest done")
	log.Info("strategy updated", "id", "private-strategy", "enabled", true)
	log.Info("账户管理操作完成", "target", "account-a", "active", "account-b")
	log.Info("signal id sequence seeded from history", "source", "main", "maxId", 42)
	log.Warn("监控提醒", "source", "monitoring", "account", "", "check", "行情延迟毫秒")
	log.Warn("seed klines failed", "source", "market", "symbol", "ETHUSDT")

	entries := h.Snapshot("", "", "", 0)
	if len(entries) != 2 || entries[0].Fields["check"] != "行情延迟毫秒" || entries[1].Source != "market" {
		t.Fatalf("列表只应包含全局监控和行情日志，得到 %+v", entries)
	}
	if len(client.send) != len(entries) {
		t.Fatalf("推送 %d 条，列表 %d 条", len(client.send), len(entries))
	}
	for i, entry := range entries {
		frame := <-client.send
		want, err := json.Marshal(wsEvent{Type: "log", Data: entry})
		if err != nil || !bytes.Equal(frame, want) || entry.Seq != int64(i+1) {
			t.Fatalf("推送与列表不匹配，得到 %s，期望 %s，错误 %v", frame, want, err)
		}
	}
	if bytes.Count(stdout.Bytes(), []byte{'\n'}) != 10 || !bytes.Contains(stdout.Bytes(), []byte("account-a")) ||
		!bytes.Contains(stdout.Bytes(), []byte("realizedPnlUsdt")) {
		t.Fatalf("原始日志应保留账户明细，得到 %s", stdout.String())
	}
}

// TestLogHubSnapshot 验证环形捕获的过滤口径：级别/来源/关键字 + 条数上限尾截。
func TestLogHubSnapshot(t *testing.T) {
	h := NewLogHub(3)
	h.add(LogEntry{TS: "2026-01-01T00:00:00Z", Level: "INFO", Source: "market", Msg: "ws connected", Origin: "backend"})
	h.add(LogEntry{TS: "2026-01-01T00:00:01Z", Level: "ERROR", Source: "market", Msg: "weight budget exceeded", Origin: "backend"})
	h.add(LogEntry{TS: "2026-01-01T00:00:02Z", Level: "WARN", Source: "api", Msg: "slow request", Origin: "backend"})
	h.add(LogEntry{TS: "2026-01-01T00:00:03Z", Level: "INFO", Source: "execution", Msg: "order filled", Origin: "backend"})

	if got := h.Snapshot("", "", "", 0); len(got) != 3 {
		t.Fatalf("cap=3 环形应只剩 3 条, got %d", len(got))
	}
	if got := h.Snapshot("ERROR", "", "", 0); len(got) != 1 || got[0].Source != "market" {
		t.Fatalf("ERROR 过滤应剩 market 的 weight 条, got %+v", got)
	}
	if got := h.Snapshot("", "api", "slow", 0); len(got) != 1 {
		t.Fatalf("来源+关键字过滤应剩 1 条, got %d", len(got))
	}
	if got := h.Snapshot("", "", "", 2); len(got) != 2 || got[1].Msg != "order filled" {
		t.Fatalf("limit 应取尾部 2 条且有序, got %+v", got)
	}
	// seq 单调递增
	all := h.Snapshot("", "", "", 0)
	for i := 1; i < len(all); i++ {
		if all[i].Seq <= all[i-1].Seq {
			t.Fatalf("seq 应单调递增: %d -> %d", all[i-1].Seq, all[i].Seq)
		}
	}
}

func TestSourceFromFile(t *testing.T) {
	cases := map[string]string{
		"D:/x/internal/market/binance.go":        "market",
		"D:/x/internal/api/logcapture.go":        "api",
		"D:/x/cmd/server/main.go":                "main",
		"C:/Users/dev/internal/execution/mgr.go": "execution",
	}
	for in, want := range cases {
		if got := sourceFromFile(in); got != want {
			t.Errorf("sourceFromFile(%q)=%q, want %q", in, got, want)
		}
	}
}
