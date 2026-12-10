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
	snap, ok := e.Snapshot("TESTUSDT", now, 60, nil)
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
	// 冷启动量比修正后应接近 1，而不是按整窗 60 分钟均摊放大的约 3 倍。
	if snap.VolumeRatio < 0.7 || snap.VolumeRatio > 1.4 {
		t.Fatalf("volumeRatio got %v want ~1", snap.VolumeRatio)
	}
	candles := e.Candles("TESTUSDT", 5)
	if len(candles) != 5 {
		t.Fatalf("candles got %d want 5", len(candles))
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
