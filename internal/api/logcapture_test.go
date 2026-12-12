package api

import "testing"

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
