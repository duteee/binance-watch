package market

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestRadarUSDMBookIndependentOfLastPrice(t *testing.T) {
	e := NewEngine()
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "futures", config.ScannerConfig{AlertSpreadPct: 2},
		func(ev model.RadarEvent) { events = append(events, ev) })
	e.SeedPoint("A", model.Point{TS: time.Now().Add(-time.Hour), Price: 100})
	e.OnBook("A", 99, 100)
	e.OnBook("A", 129, 134)
	bid, ask := e.BidAsk("A")
	s, _ := e.EventSnapshot("A")
	if len(events) != 1 || bid != 129 || ask != 134 || !s.HasSpread || s.SpreadPct < 3 {
		t.Fatalf("wide quote hidden by stale candle: events=%v book=%v/%v snapshot=%+v", events, bid, ask, s)
	}
}

func TestLatePriceCannotRollBackTradingOrRadar(t *testing.T) {
	e := NewEngine()
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "futures", config.Default().Scanner, nil)
	now := time.Now()
	e.OnTick(model.Tick{Symbol: "A", TS: now, Price: 100, Bid: 99, Ask: 101})
	e.OnTick(model.Tick{Symbol: "A", TS: now.Add(-time.Second), Price: 80, Bid: 79, Ask: 81, VolDelta: 80})
	meta, _ := e.Meta("A")
	s, _ := e.Snapshot("A", now, 60, nil, 0, nil)
	bid, ask := e.BidAsk("A")
	if meta.LastPrice != 100 || s.Price != 100 || e.PointCount("A") != 1 || e.lastTick != now || s.Volume1m != 0 || bid != 99 || ask != 101 {
		t.Fatalf("late price reached trading or scanner: %+v, book=%v/%v", s, bid, ask)
	}
	e.OnTick(model.Tick{Symbol: "A", TS: now.Add(time.Second), Price: 100, Bid: 92})
	if bid, ask := e.BidAsk("A"); bid != 99 || ask != 101 {
		t.Fatalf("synthesised a two-sided book from a partial tick: %v/%v", bid, ask)
	}
}

func TestOptionFallbackKeepsExitPriceWithoutRestoringBookOrRadar(t *testing.T) {
	const sym = optionHistorySymbol
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"symbol":%q,"lastPrice":"80","bidPrice":"70","askPrice":"81"}]`, sym)
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.APIBase = "options", srv.URL
	e := NewEngine()
	var count int
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "options", cfg.Scanner, func(ev model.RadarEvent) { count++ })
	e.SeedPoint(sym, model.Point{TS: time.Now().Add(-10 * time.Minute), Price: 100})
	e.InvalidateBook(sym)
	NewBinanceFeed(cfg).PollPricesOnce(t.Context(), nil, e.OnTick)
	price, _ := e.Price(sym)
	s, _ := e.EventSnapshot(sym)
	if price != 80 || s.HasSpread || count != 0 {
		t.Fatalf("fallback quote reached radar or spread guard: price=%v hasSpread=%v events=%d", price, s.HasSpread, count)
	}
	e.OnTick(model.Tick{Symbol: sym, TS: time.Now().Add(61 * time.Second), Price: 100})
	if count != 0 {
		t.Fatalf("fallback trade used as a midpoint baseline: %d events", count)
	}
}

func TestOptionRatioUsesRecoveredVolumeSpan(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, _ := newRecoveryTest()
	e.SetUniverse(nil)
	e.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	now := time.Now()
	job := w.next(now)
	p := optionPatch{trades: []OptionTrade{recoveryTrade(1, now.Add(-65*time.Minute), 1), recoveryTrade(2, now, 1)}}
	if err := e.completeOptionJob(job, p, nil, now); err != nil {
		t.Fatal(err)
	}
	e.OnTick(model.Tick{TS: now, Symbol: sym, Price: 100})
	s, _ := e.Snapshot(sym, now, 60, nil, 0, nil)
	if s.VolumeRatio != 60 || s.Volume1m != 1 {
		t.Fatalf("first price shrank recovered volume history: ratio=%v qty=%v", s.VolumeRatio, s.Volume1m)
	}
}

func TestRadarExpiredLargeTradeRearmsWithoutSnapshot(t *testing.T) {
	for _, snap := range []bool{false, true} {
		t.Run(fmt.Sprint("snapshot_", snap), func(t *testing.T) {
			const sym = optionHistorySymbol
			e, w, count := newRecoveryTest()
			job := w.next(time.Now())
			if err := e.completeOptionJob(job, optionPatch{}, nil, time.Now()); err != nil {
				t.Fatal(err)
			}
			e.OnBook(sym, 104, 106)
			now := time.Now()
			s := e.seriesOf(sym)
			s.options.add(recoveryTrade(1, now.Add(-3*time.Minute), 100))
			s.options.add(recoveryTrade(2, now.Add(-58*time.Second), 100))
			e.onOptionTrade(recoveryTrade(3, now.Add(-10*time.Second), 1), now)
			if count.Load() != 1 {
				t.Fatal("first alert not fired")
			}
			if snap {
				row, _ := e.Snapshot(sym, now.Add(3*time.Second), 10, nil, 0, nil)
				if row.VolumeAlert || row.Radar != nil || row.VolumeRatio > 1 {
					t.Fatalf("expired trade still active %+v", row)
				}
			}
			e.onOptionTrade(recoveryTrade(4, now.Add(4*time.Second), 200), now.Add(4*time.Second))
			if count.Load() != 2 {
				t.Fatalf("another crossing dropped, events=%d", count.Load())
			}
		})
	}
}

func TestRadarWarmAfterShortWindowGap(t *testing.T) {
	const sym = "A"
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3})
	sc.Radar.RiseWindowSec = 10
	e := NewEngine()
	count := 0
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "futures", sc, func(model.RadarEvent) { count++ })
	base := time.Now()
	e.OnTick(model.Tick{Symbol: sym, TS: base, Price: 100})
	e.OnTick(model.Tick{Symbol: sym, TS: base.Add(2 * time.Minute), Price: 125})
	if count != 0 {
		t.Fatal("old price treated as current 10-second baseline after outage")
	}
	e.OnTick(model.Tick{Symbol: sym, TS: base.Add(130 * time.Second), Price: 131})
	if count != 1 {
		t.Fatal("fresh 10-second window unavailable")
	}
}

func TestRadarDoesNotAttributeLongOutageToOneMinute(t *testing.T) {
	e := NewEngine()
	count := 0
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "futures",
		config.ScannerConfig{AlertChange1mPct: 3}, func(model.RadarEvent) { count++ })
	now := time.Now()
	e.OnTick(model.Tick{Symbol: "A", TS: now, Price: 100})
	e.OnTick(model.Tick{Symbol: "A", TS: now.Add(10 * time.Minute), Price: 120})
	if count != 0 {
		t.Fatal("ten-minute gap generated a one-minute alert")
	}
	e.OnTick(model.Tick{Symbol: "A", TS: now.Add(11 * time.Minute), Price: 125})
	if count != 1 {
		t.Fatal("fresh one-minute rise was lost")
	}
}

func TestRadarExpiredTickerVolumeRearmsOnNextTrade(t *testing.T) {
	const sym = "A"
	e := NewEngine()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertVolumeRatio: 4})
	sc.Radar.VolumeBaselineMin = 10
	count := 0
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "spot", sc, func(model.RadarEvent) { count++ })
	now := time.Now()
	e.SeedPoint(sym, model.Point{TS: now.Add(-11 * time.Minute), Price: 100})
	e.SeedPoint(sym, model.Point{TS: now.Add(-3 * time.Minute), Price: 100, Vol: 100})
	e.OnTick(model.Tick{Symbol: sym, TS: now.Add(-58 * time.Second), Price: 105, VolDelta: 100})
	e.OnTick(model.Tick{Symbol: sym, TS: now.Add(-10 * time.Second), Price: 105, VolDelta: 1})
	if count != 1 {
		t.Fatalf("first crossing: %d", count)
	}
	row, _ := e.Snapshot(sym, now.Add(3*time.Second), 10, nil, 0, nil)
	if row.VolumeAlert || row.VolumeRatio >= 4 {
		t.Errorf("stale ticker volume alert: %+v", row)
	}
	e.OnTick(model.Tick{Symbol: sym, TS: now.Add(4 * time.Second), Price: 115, VolDelta: 200})
	if count != 2 {
		t.Errorf("new crossing missed: %d", count)
	}
}

func TestOptionLongTableBaselineCannotReadRecycledBuckets(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, _ := newRecoveryTest()
	now := time.Now()
	if err := e.completeOptionJob(w.next(now), optionPatch{}, nil, now); err != nil {
		t.Fatal(err)
	}
	e.seriesOf(sym).options.add(recoveryTrade(1, now.Add(-90*time.Minute), 500))
	e.onOptionTrade(recoveryTrade(2, now, 1), now)
	want, _ := e.Snapshot(sym, now, 70, nil, 0, nil)
	got, _ := e.Snapshot(sym, now, 120, nil, 0, nil)
	if got.VolumeRatio != want.VolumeRatio || got.VolumeRatio <= 0 {
		t.Fatalf("window > 70 min includes stale trades: got %v want %v", got.VolumeRatio, want.VolumeRatio)
	}
}
