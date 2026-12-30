package main

import (
	"context"
	"testing"

	"binance-trader/internal/config"
)

func TestRetiredPairProfiles(t *testing.T) {
	cfg := config.Default()
	ctx := context.Background()
	stop, e := startPairs(ctx, "", false, cfg, nil, nil, nil)
	if e != nil || stop == nil {
		t.Fatal(e)
	}
	stop()
	if _, e = startPairs(ctx, "", true, cfg, nil, nil, nil); e == nil {
		t.Fatal("missing profile")
	}
	if _, e = startPairs(ctx, "withdrawn.json", false, cfg, nil, nil, nil); e == nil || e.Error() != "配对模拟任务已移除" {
		t.Fatal("retired paper profile accepted", e)
	}
	cfg.Binance.LiveTrading = true
	if _, e = startPairs(ctx, "old.json", true, cfg, nil, nil, nil); e == nil || e.Error() != "单市场实盘与存量退出不得共用交易进程" {
		t.Fatal("two live channels")
	}
}
