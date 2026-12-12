package market

import (
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestWindowChangesAndVolumeRatio(t *testing.T) {
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "TESTUSDT", BaseAsset: "TEST", QuoteAsset: "USDT", Status: "TRADING"}})
	base := time.Now().Add(-20 * time.Minute)
	// 每分钟一个点：价格 100→120 线性上升，每点成交量 10。
	for i := 0; i <= 20; i++ {
		e.SeedPoint("TESTUSDT", model.Point{TS: base.Add(time.Duration(i) * time.Minute), Price: float64(100 + i), Vol: 10})
	}
	now := base.Add(20*time.Minute + 30*time.Second)
	snap, ok := e.Snapshot("TESTUSDT", now, 60, nil, 0, nil)
	if !ok {
		t.Fatal("snapshot missing")
	}
	// 15m 前价格 105，最新 120 → +14.2857%；5m 前 115 → +4.3478%。
	if diff := snap.Change15mPct - 14.2857; diff < -0.01 || diff > 0.01 {
		t.Fatalf("change15m got %v want ~14.2857", snap.Change15mPct)
	}
	if diff := snap.Change5mPct - 4.3478; diff < -0.01 || diff > 0.01 {
		t.Fatalf("change5m got %v want ~4.3478", snap.Change5mPct)
	}
	// 数据跨度均摊后量比应接近 1。
	if snap.VolumeRatio < 0.7 || snap.VolumeRatio > 1.4 {
		t.Fatalf("volumeRatio got %v want ~1", snap.VolumeRatio)
	}
	candles := e.Candles("TESTUSDT", 5)
	if len(candles) != 5 {
		t.Fatalf("candles got %d want 5", len(candles))
	}
}

func TestSnapshotCustomScannerWindows(t *testing.T) {
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "TESTUSDT", BaseAsset: "TEST", QuoteAsset: "USDT", Status: "TRADING"}})
	base := time.Now().Add(-20 * time.Minute)
	for i := 0; i <= 20; i++ {
		e.SeedPoint("TESTUSDT", model.Point{TS: base.Add(time.Duration(i) * time.Minute), Price: float64(100 + i), Vol: 10})
	}
	now := base.Add(20*time.Minute + 30*time.Second)
	// 自定义窗口 2m/10m + 波动窗 5m（非默认 1m/5m/15m 与 15m）。
	snap, ok := e.Snapshot("TESTUSDT", now, 60, []time.Duration{2 * time.Minute, 10 * time.Minute}, 5*time.Minute, nil)
	if !ok {
		t.Fatal("snapshot missing")
	}
	if len(snap.Changes) != 2 || snap.Changes[0].WindowSec != 120 || snap.Changes[1].WindowSec != 600 {
		t.Fatalf("changes windows wrong: %+v", snap.Changes)
	}
	if d := snap.Changes[0].Pct - 100*(120.0-118)/118; d < -0.01 || d > 0.01 {
		t.Fatalf("2m change got %v", snap.Changes[0].Pct)
	}
	if d := snap.Changes[1].Pct - 100*(120.0-110)/110; d < -0.01 || d > 0.01 {
		t.Fatalf("10m change got %v", snap.Changes[1].Pct)
	}
	// 未包含 60s 窗口时旧字段不镜像（保持 0），包含时才同步（由默认窗口路径覆盖）。
	if snap.Change1mPct != 0 {
		t.Fatalf("legacy change1m should be 0 without 60s window, got %v", snap.Change1mPct)
	}
	// 5m 波动窗：近窗高 120 低 116（15m 前价格 105 → 窗口首价取 5m 窗内首点 115... 以首点价 116 前后口径宽松断言 >0 且小于 15m 口径）
	if snap.VolatilityPct <= 0 {
		t.Fatalf("volatility must be >0, got %v", snap.VolatilityPct)
	}
	snapDef, _ := e.Snapshot("TESTUSDT", now, 60, nil, 0, nil)
	if snapDef.VolatilityPct <= snap.VolatilityPct {
		t.Fatalf("15m volatility (%v) should exceed 5m (%v)", snapDef.VolatilityPct, snap.VolatilityPct)
	}
	if len(snapDef.Changes) != 3 || snapDef.Change1mPct == 0 {
		t.Fatalf("default windows broken: %+v", snapDef.Changes)
	}
}

func TestSnapshotEmptySeriesNoPanic(t *testing.T) {
	// 回归：新入池币种无点位时 Snapshot 按窗口下标访问空 changes 曾 panic 打崩进程。
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "NEWUSDT", BaseAsset: "NEW", QuoteAsset: "USDT", Status: "TRADING"}})
	snap, ok := e.Snapshot("NEWUSDT", time.Now(), 60, []time.Duration{20 * time.Second, time.Minute}, 5*time.Minute, nil)
	if !ok {
		t.Fatal("snapshot should succeed for empty series")
	}
	if len(snap.Changes) != 2 || snap.Changes[0].WindowSec != 20 || snap.Changes[0].Pct != 0 {
		t.Fatalf("empty-series changes wrong: %+v", snap.Changes)
	}
	all := e.Snapshots(time.Now(), 60, []time.Duration{20 * time.Second}, time.Minute, nil)
	if len(all) != 1 {
		t.Fatalf("Snapshots with empty series = %d, want 1", len(all))
	}
}

func TestSnapshotLongWindows(t *testing.T) {
	e := NewEngine()
	// PriceChange24h=7.7 供 86400 窗口取数（交易所 ticker 口径）。
	e.SetUniverse([]model.SymbolMeta{{Symbol: "TESTUSDT", BaseAsset: "TEST", QuoteAsset: "USDT", Status: "TRADING", PriceChange24h: 7.7}})
	base := time.Unix(1700000000, 0)
	// 回填 12 小时 1m K 线：close = 100 + i*0.1（i 为分钟序号）。
	for i := 0; i <= 720; i++ {
		px := 100 + float64(i)*0.1
		e.SeedCandle("TESTUSDT", model.Candle{
			TS:   base.Add(time.Duration(i) * time.Minute).Unix(),
			Open: px, High: px, Low: px, Close: px, Vol: 10,
		})
	}
	now := base.Add(721 * time.Minute)
	snap, ok := e.Snapshot("TESTUSDT", now, 60, []time.Duration{2 * time.Hour, 24 * time.Hour}, 2*time.Hour, nil)
	if !ok {
		t.Fatal("snapshot missing")
	}
	if len(snap.Changes) != 2 {
		t.Fatalf("changes = %+v", snap.Changes)
	}
	// 2h 窗：现价取末桶 close(720)=172，基期为 now-2h 时刻不晚于的桶（601 分桶 160.1）。
	want2h := (172.0 - 160.1) / 160.1 * 100
	if d := snap.Changes[0].Pct - want2h; d < -0.01 || d > 0.01 {
		t.Fatalf("2h pct got %v want %v", snap.Changes[0].Pct, want2h)
	}
	if snap.Changes[1].WindowSec != 86400 || snap.Changes[1].Pct != 7.7 {
		t.Fatalf("24h window should come from ticker meta, got %+v", snap.Changes[1])
	}
	if snap.VolatilityWindowSec != 7200 {
		t.Fatalf("volatilityWindowSec = %d, want 7200", snap.VolatilityWindowSec)
	}
}

func TestNonPoolTickIgnoredAfterUniverseSet(t *testing.T) {
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "INUSDT", BaseAsset: "IN", QuoteAsset: "USDT", Status: "TRADING"}})
	e.OnTick(model.Tick{Symbol: "OUTUSDT", Price: 5, TS: time.Now()})
	for _, m := range e.Metas() {
		if m.Symbol == "OUTUSDT" {
			t.Fatal("out-of-pool symbol must not enter metas")
		}
	}
	if e.PointCount("OUTUSDT") != 0 {
		t.Fatal("out-of-pool symbol must not create series points")
	}
}

func TestCandlesPrefersBarRingOver70MinSeries(t *testing.T) {
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", BaseAsset: "BTC", QuoteAsset: "USDT", Status: "TRADING"}})
	base := time.Now().Add(-200 * time.Minute).Truncate(time.Minute)
	for i := 0; i < 200; i++ {
		px := 50000 + float64(i)
		e.SeedCandle("BTCUSDT", model.Candle{
			TS: base.Add(time.Duration(i) * time.Minute).Unix(),
			Open: px, High: px, Low: px, Close: px, Vol: 5,
		})
	}
	candles := e.Candles("BTCUSDT", 200)
	if len(candles) != 200 {
		t.Fatalf("want 200 1m candles from barRing, got %d", len(candles))
	}
}

func TestSetUniverseCleansStaleSymbolState(t *testing.T) {
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{
		{Symbol: "KEEPUSDT", Status: "TRADING"},
		{Symbol: "DROPUSDT", Status: "TRADING"},
	})
	e.OnTick(model.Tick{Symbol: "DROPUSDT", Price: 10, Bid: 9.9, Ask: 10.1, TS: time.Now()})
	e.MarkTriggered("DROPUSDT", "急涨", time.Now().Add(time.Minute))

	e.SetUniverse([]model.SymbolMeta{{Symbol: "KEEPUSDT", Status: "TRADING"}})
	bid, ask := e.BidAsk("DROPUSDT")
	if bid != 0 || ask != 0 {
		t.Fatalf("expected DROPUSDT bid/ask cleared, got %v/%v", bid, ask)
	}
	if inCd, _ := e.InCooldown("DROPUSDT", time.Now()); inCd {
		t.Fatal("expected DROPUSDT cooldown cleared")
	}
}
