package market

import (
	"math"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestOptionTradeQuantityUsesFreshBookNotTradeOrSampledPrice(t *testing.T) {
	const sym = "BTC-270326-110000-C"
	sc := config.NormalizeScanner(config.ScannerConfig{AlertVolumeRatio: 4})
	sc.Radar.VolumeBaselineMin, sc.Radar.VolumeMinRisePct = 10, 5
	e := NewEngine()
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "options", sc, func(ev model.RadarEvent) {
		events = append(events, ev)
	})
	base := time.Now().Truncate(time.Minute)
	e.SeedPoint(sym, model.Point{TS: base.Add(-11 * time.Minute), Price: 100})
	e.SeedPoint(sym, model.Point{TS: base.Add(-3 * time.Minute), Price: 100, Vol: 2})
	tick := time.Now().Add(-time.Second)
	e.OnTick(model.Tick{TS: tick, Symbol: sym, Price: 100})
	e.OnBook(sym, 104, 106) // 未到采样时刻，雷达也要看到中间价 105
	now := time.Now()
	trade := OptionTrade{Symbol: sym, TS: now, ID: 10, Price: 99, Qty: 2}
	e.onOptionTrade(trade, now)
	e.onOptionTrade(trade, now)
	if len(events) != 1 || events[0].Price != 105 || events[0].Hits[0].Value != 5 || events[0].Hits[0].RisePct != 5 {
		t.Fatalf("wrong price, duplicate trade or missed volume: %+v", events)
	}
	for _, bad := range []OptionTrade{
		{Symbol: sym, ID: 11, TS: now.Add(-16 * time.Second), Qty: 100},
		{Symbol: sym, ID: 11, TS: now.Add(3 * time.Second), Qty: 100},
		{Symbol: sym, ID: 11, TS: now, Qty: math.NaN()},
		{Symbol: sym, ID: 11, TS: now, Qty: math.Inf(1)},
		{Symbol: sym, ID: 11, TS: now, Qty: -2},
		{Symbol: sym, ID: 0, TS: now, Qty: 100},
		{Symbol: "OTHER", ID: 11, TS: now, Qty: 100},
	} {
		e.onOptionTrade(bad, now)
	}
	snap, _ := e.Snapshot(sym, now, 10, nil, 0, nil)
	if snap.Volume1m != 2 || snap.VolumeRatio != 5 || !snap.VolumeAlert || snap.Price != 100 ||
		snap.Radar.ReferencePrice != 105 || e.PointCount(sym) != 3 || e.lastTick != tick {
		t.Fatalf("volume or ticker state contaminated: %+v", snap)
	}
	stale, _ := e.Snapshot(sym, now.Add(16*time.Second), 10, nil, 0, nil)
	if stale.VolumeAlert || stale.Radar != nil {
		t.Fatal("old option midpoint still active")
	}
	e.InvalidateBook(sym)
	e.OnTick(model.Tick{TS: now, Symbol: sym, Price: 110}) // REST 最新价不代替盘口
	trade.ID++
	e.onOptionTrade(trade, now)
	snap, _ = e.Snapshot(sym, now, 10, nil, 0, nil)
	if snap.VolumeAlert || snap.Volume1m != 4 || snap.HasSpread || len(events) != 1 {
		t.Fatalf("trade combined with withdrawn quote: %+v", snap)
	}
	e.OnBook(sym, 104, 106)
	if len(events) != 2 || events[1].Hits[0].Rule != "volume" {
		t.Fatal("an incoming quote did not evaluate volume already received")
	}
}

func TestOptionVolumeAcrossMinuteAndReconnect(t *testing.T) {
	e := NewEngine()
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}, {Symbol: "B"}}, "options", config.Default().Scanner, nil)
	end := time.Now().Truncate(time.Minute)
	// 交易所比本地快 0.5 秒。按实际交易分钟去重，不跨分钟重复加回填量。
	e.onOptionTrade(OptionTrade{Symbol: "A", ID: 2, Qty: 2, TS: end.Add(200 * time.Millisecond)}, end.Add(-300*time.Millisecond))
	e.onOptionTrade(OptionTrade{Symbol: "A", ID: 1, Qty: 3, TS: end.Add(-time.Second)}, end.Add(time.Second))
	e.onOptionTrade(OptionTrade{Symbol: "B", ID: 2, Qty: 4, TS: end}, end)
	e.SeedPoint("A", model.Point{TS: end.Add(-10 * time.Minute), Price: 100})
	e.SeedPoint("A", model.Point{TS: end, Price: 100, Vol: 3})
	for range 2 {
		e.SeedPoint("A", model.Point{TS: end.Add(time.Minute), Price: 101, Vol: 2})
	}
	v := e.seriesOf("A")
	if v.VolumeSince(end.Add(time.Second), time.Minute) != 5 ||
		v.VolumeSince(end.Add(60*time.Second), time.Minute) != 2 ||
		v.VolumeSince(end.Add(61*time.Second), time.Minute) != 0 ||
		v.VolumeSince(end.Add(61*time.Second), 10*time.Minute) != 5 ||
		e.seriesOf("B").VolumeSince(end.Add(time.Second), time.Minute) != 4 {
		t.Fatal("per-contract volume, late trades or seed overlap incorrect")
	}
}

func TestOptionVolumeConcurrentReplayAndRuleUpdates(t *testing.T) {
	e := NewEngine()
	sc := config.Default().Scanner
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "options", sc, nil)
	now := time.Now()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for id := 1; id <= 80; id++ {
				e.onOptionTrade(OptionTrade{Symbol: "A", ID: int64(id), TS: now, Qty: 1}, now)
			}
		})
	}
	for range 20 {
		sc.Radar.VolumeEnabled = !sc.Radar.VolumeEnabled
		e.UpdateRadar(sc)
		e.Snapshot("A", now, 60, nil, 0, nil)
	}
	wg.Wait()
	if got := e.seriesOf("A").VolumeSince(now, time.Minute); got != 80 {
		t.Fatalf("duplicate deliveries after reconnect: %v", got)
	}
}

func TestUSDMMissingPriceAndBookInvalidation(t *testing.T) {
	e := NewEngine()
	var events []model.RadarEvent
	sc := config.NormalizeScanner(config.ScannerConfig{AlertSpreadPct: 1})
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "futures", sc, func(ev model.RadarEvent) { events = append(events, ev) })
	e.OnBook("A", 99, 101)
	now := time.Now()
	snap, _ := e.Snapshot("A", now, 60, nil, 0, nil)
	if len(events) != 1 || events[0].Price != 100 || !snap.HasSpread || snap.SpreadPct != 2 || snap.Radar == nil ||
		snap.Radar.ReferencePrice != 100 || e.PointCount("A") != 0 || !e.lastTick.IsZero() {
		t.Fatalf("first quote must work before the ticker without seeding a trade: %+v", snap)
	}
	expired, _ := e.Snapshot("A", now.Add(time.Minute), 60, nil, 0, nil)
	if expired.HasSpread || expired.Radar != nil {
		t.Fatal("stale spread shown")
	}
	e.InvalidateBook("A")
	e.OnTick(model.Tick{Symbol: "A", Price: 100, TS: now})
	snap, _ = e.Snapshot("A", now, 60, nil, 0, nil)
	signal, _ := e.EventSnapshot("A")
	if bid, ask := e.BidAsk("A"); bid != 0 || ask != 0 || snap.Radar != nil || signal.HasSpread || snap.HasSpread {
		t.Fatal("withdrawn quote leaked to market or strategy")
	}
	e.OnBook("A", 99, 101)
	if len(events) != 1 {
		t.Fatal("reconnect repeated the same wide spread")
	}
	e.OnBook("A", 100, 100)
	e.OnBook("A", 99, 101)
	if len(events) != 2 {
		t.Fatal("a new wide spread did not fire")
	}
}
