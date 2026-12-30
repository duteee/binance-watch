package market

import (
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestRadarRollingVolumeMatchesSnapshot(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	metas := []model.SymbolMeta{{Symbol: sym}}
	now := time.Now()
	for _, window := range []int{60, 10, 70, 90, 1} {
		cfg := config.ScannerConfig{VolumeSurgeWindowMin: window, AlertVolumeRatio: 3}
		e.SetMonitoredUniverse(metas, "spot", cfg, nil)
		for i := 0; i < 1000; i++ {
			now = now.Add(5 * time.Second)
			if i == 300 {
				e.SeedPoint(sym, model.Point{TS: now.Add(-30 * time.Second), Price: 100, Vol: 123})
			}
			if i == 950 {
				now = now.Add(80 * time.Minute)
			}
			e.OnTick(model.Tick{Symbol: sym, Price: 101, TS: now, VolDelta: float64(i%13) / 10})
			actual := e.seriesOf(sym).radar.reading.VolumeRatio
			wanted := e.seriesOf(sym).VolumeRatio(now, window)
			if math.Abs(actual-wanted) > 1e-8 {
				t.Fatalf("window=%d step=%d volume ratio %v want %v", window, i, actual, wanted)
			}
		}
	}
}

func BenchmarkRadarTick(b *testing.B) {
	for _, mode := range []string{"baseline", "radar"} {
		b.Run(mode, func(b *testing.B) {
			const sym = "BTCUSDT"
			e := NewEngine()
			metas := []model.SymbolMeta{{Symbol: sym}}
			if mode == "radar" {
				sc := config.ScannerConfig{AlertChange1mPct: 3, AlertDrop5mPct: 4, AlertVolumeRatio: 5, AlertSpreadPct: 1.5}
				e.SetMonitoredUniverse(metas, "spot", sc, func(model.RadarEvent) {})
			} else {
				e.SetUniverse(metas)
			}
			start := time.Now().Add(-70 * time.Minute)
			tick := model.Tick{Symbol: sym, Price: 100, VolDelta: 1, TS: start}
			for i := 0; i < 4200; i++ {
				e.OnTick(tick)
				tick.TS = tick.TS.Add(time.Second)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tick.TS = tick.TS.Add(time.Second)
				tick.Price = 100 + float64(i%100)*.01
				e.OnTick(tick)
			}
		})
	}
}

func TestRadarRecordsShortSpikesWithoutSnapshotsOrClients(t *testing.T) {
	e := NewEngine()
	const sym = "TESTUSDT"
	metas := []model.SymbolMeta{{Symbol: sym, TickSize: .01}}
	var events []model.RadarEvent
	record := func(ev model.RadarEvent) { events = append(events, ev) }
	cfg := config.ScannerConfig{AlertChange1mPct: 3, AlertDrop5mPct: 4}
	e.SetMonitoredUniverse(metas, "futures", cfg, record)
	now := time.Now()
	e.SeedPoint(sym, model.Point{TS: now.Add(-6 * time.Minute), Price: 100})
	tick := func(offset int, price float64) {
		e.OnTick(model.Tick{Symbol: sym, TS: now.Add(time.Duration(offset) * time.Millisecond), Price: price})
	}
	tick(0, 103)
	e.SetMonitoredUniverse(metas, "futures", cfg, record)
	tick(20, 104)
	tick(40, 100)
	tick(60, 103)
	tick(80, 96)
	tick(100, 100)
	if len(events) != 3 || events[0].TS != now || events[0].TickSize != .01 ||
		!slices.Equal(events[0].Tags, []string{"1m急涨"}) || events[1].Price != 103 ||
		!slices.Equal(events[2].Tags, []string{"5m急跌"}) || events[2].Universe != "futures" {
		t.Fatalf("missing or duplicate transitions %+v", events)
	}
	if snap, _ := e.Snapshot(sym, now.Add(time.Second), 60, nil, 0, nil); snap.Radar != nil {
		t.Fatalf("cleared spike is still active: %+v", snap.Radar)
	}
}

func TestRadarLateTickerCannotReopenSpreadOrExtendExpiredPrice(t *testing.T) {
	s := NewSeries()
	now := time.Now()
	s.Add(model.Point{TS: now.Add(-2 * time.Minute), Price: 100})
	s.Add(model.Point{TS: now, Price: 104})
	r := newRadarRules("spot", config.ScannerConfig{AlertChange1mPct: 3, AlertSpreadPct: 1})
	meta := model.SymbolMeta{Symbol: "TESTUSDT"}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Book 2 was applied first while ticker 1 was waiting on the Series lock.
	s.updateRadarLocked(r, meta, now, radarQuote{2, 104, 104.1}, true)
	ev := s.updateRadarLocked(r, meta, now, radarQuote{1, 101, 105}, false)
	if ev == nil || !slices.Equal(ev.Tags, []string{"1m急涨"}) || ev.SpreadPct >= 1 {
		t.Fatalf("older ticker overwrote newer book %+v", ev)
	}
	// 旧时间戳不能覆盖价格状态；同一时间戳按行情入口序号排序。
	for _, tc := range []struct {
		ts  time.Time
		seq uint64
	}{{now.Add(-time.Second), 4}, {now, 1}} {
		if ev := s.updateRadarLocked(r, meta, tc.ts, radarQuote{tc.seq, 101, 105}, false); ev != nil ||
			!s.radar.lastPrice.Equal(now) || s.radar.quoteSeq != 2 {
			t.Fatalf("late price changed the current quote: %+v", ev)
		}
	}
	if reading, _ := s.radar.current(now.Add(time.Minute)); reading != nil {
		t.Fatal("expired price alert remained visible")
	}
	ev = s.updateRadarLocked(r, meta, now.Add(2*time.Minute), radarQuote{3, 101, 105}, true)
	if ev == nil || !slices.Equal(ev.Tags, []string{"价差异动"}) || ev.Change1mPct != 0 {
		t.Fatalf("book revived expired price movement %+v", ev)
	}
}

func TestRadarBookAndVolumeTransitionsWithHiddenColumns(t *testing.T) {
	e := NewEngine()
	const sym = "TESTUSDT"
	metas := []model.SymbolMeta{{Symbol: sym}}
	sc := config.ScannerConfig{AlertChange1mPct: 3, AlertVolumeRatio: 3, AlertSpreadPct: 1.5, VolumeSurgeWindowMin: 10}
	var events []model.RadarEvent
	record := func(ev model.RadarEvent) { events = append(events, ev) }
	e.SetMonitoredUniverse(metas, "spot", sc, record)
	now := time.Now()
	e.SeedPoint(sym, model.Point{TS: now.Add(-11 * time.Minute), Price: 100, Vol: 100})
	e.SeedPoint(sym, model.Point{TS: now.Add(-2 * time.Minute), Price: 100, Vol: 1})
	e.SeedPoint(sym, model.Point{TS: now.Add(-time.Second), Price: 104, Vol: 9})
	snapshot := func() model.Snapshot {
		snap, _ := e.Snapshot(sym, now, 10, []time.Duration{15 * time.Minute}, 0, nil)
		return snap
	}
	if snapshot().Radar != nil || len(events) != 0 {
		t.Fatal("seeding or reading history raised a live alarm")
	}
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104})
	snap := snapshot()
	if len(events) != 1 || !slices.Equal(events[0].Tags, []string{"1m急涨", "量价齐升"}) ||
		snap.Radar == nil || snap.Radar.Change1mPct != 4 || snap.Change1mPct != 0 ||
		snap.Radar.VolumeRatio != snap.VolumeRatio || !snap.VolumeAlert {
		t.Fatalf("hidden scanner columns affected alerts %+v / %+v", snap, events)
	}
	e.OnBook(sym, 103, 105)
	e.OnBook(sym, 104, 107)
	e.OnBook(sym, 107, 102)
	e.OnBook(sym, 104, 107)
	if len(events) != 2 || !slices.Equal(events[1].Tags, []string{"价差异动"}) ||
		!slices.Equal(snapshot().Radar.Tags, []string{"1m急涨", "量价齐升", "价差异动"}) {
		t.Fatal("book events should only add the new alert", events)
	}
	e.OnBook(sym, 104, 104.1)
	e.OnBook(sym, 103, 105)
	if len(events) != 3 || len(snapshot().Radar.Tags) != 3 {
		t.Fatal("book alert did not re-arm", events)
	}
	e.SetMonitoredUniverse(metas, "spot", config.ScannerConfig{}, record)
	e.OnTick(model.Tick{Symbol: sym, TS: now.Add(time.Second), Price: 105})
	e.OnBook(sym, 102, 108)
	if s := snapshot(); s.Radar != nil || s.VolumeAlert || len(events) != 3 {
		t.Fatalf("zero thresholds must disable alerts: %+v", s)
	}
	e.SetUniverse(nil)
	e.SetMonitoredUniverse(metas, "futures", sc, record)
	e.OnTick(model.Tick{Symbol: sym, TS: now.Add(time.Second), Price: 150})
	if snapshot().Radar != nil || len(events) != 3 {
		t.Fatal("alerts leaked across market switch")
	}
}

func TestRadarCustomWindowsEvidenceAndExpiry(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{
		AlertChange1mPct: 3, AlertDrop5mPct: 4, AlertVolumeRatio: 5, AlertSpreadPct: 1.5,
	})
	sc.Radar.RiseWindowSec, sc.Radar.DropWindowSec = 30, 180
	sc.Radar.VolumeWindowSec, sc.Radar.VolumeBaselineMin, sc.Radar.VolumeMinRisePct = 20, 10, 4
	sc.Radar.RiseCooldownSec, sc.Radar.DropCooldownSec = 10, 20
	sc.Radar.VolumeCooldownSec, sc.Radar.SpreadCooldownSec = 30, 40
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "spot", sc, func(ev model.RadarEvent) {
		events = append(events, ev)
	})
	for _, p := range []model.Point{
		{TS: now.Add(-11 * time.Minute), Price: 100, Vol: 100},
		{TS: now.Add(-5 * time.Minute), Price: 104},
		{TS: now.Add(-3 * time.Minute), Price: 125},
		{TS: now.Add(-time.Minute), Price: 104},
		{TS: now.Add(-30 * time.Second), Price: 100},
		{TS: now.Add(-20 * time.Second), Price: 100},
	} {
		e.SeedPoint(sym, p)
	}
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104, VolDelta: 10, Bid: 103, Ask: 105})
	tags := []string{"30s急涨", "3m急跌", "量价齐升", "价差异动"}
	hits := []model.RadarHit{
		{Rule: "rise", Value: 4, Threshold: 3, WindowSec: 30, CooldownSec: 10},
		{Rule: "drop", Value: 16.8, Threshold: 4, WindowSec: 180, CooldownSec: 20},
		{Rule: "volume", Value: 10, Threshold: 5, WindowSec: 20, BaselineMin: 10, RisePct: 4, MinRisePct: 4, CooldownSec: 30},
		{Rule: "spread", Value: 2.0 / 104 * 100, Threshold: 1.5, CooldownSec: 40},
	}
	if len(events) != 1 || !slices.Equal(events[0].Tags, tags) || !slices.Equal(events[0].Hits, hits) ||
		events[0].Change1mPct != 0 || events[0].Change5mPct != 0 {
		t.Fatalf("wrong evidence or legacy metrics: %+v", events)
	}
	events[0].Hits[0].Threshold = 123
	for _, tc := range []struct {
		age    time.Duration
		tags   []string
		volume bool
	}{
		{0, tags, true},
		{20 * time.Second, []string{"30s急涨", "3m急跌", "价差异动"}, false},
		{30 * time.Second, []string{"3m急跌", "价差异动"}, false},
		{3 * time.Minute, []string{"价差异动"}, false},
	} {
		s, _ := e.Snapshot(sym, now.Add(tc.age), 60, []time.Duration{time.Hour}, 0, nil)
		if s.Radar == nil || !slices.Equal(s.Radar.Tags, tc.tags) || s.VolumeAlert != tc.volume {
			t.Fatalf("wrong live rules at %s: %+v", tc.age, s.Radar)
		}
		if tc.age == 0 && (!slices.Equal(s.Radar.Hits, hits) || s.VolumeRatio != 1 || s.Radar.VolumeRatio != 10) {
			t.Fatalf("shared evidence or volume windows: %+v / %+v", s, s.Radar)
		}
	}
}

func TestRadarBookMidCannotTriggerVolumeFromSeed(t *testing.T) {
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertVolumeRatio: 5})
	for _, universe := range []string{"options", "spot"} {
		e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, universe, sc, nil)
		e.SeedPoint("A", model.Point{TS: now.Add(-10 * time.Minute), Price: 100})
		e.SeedPoint("A", model.Point{TS: now.Add(-20 * time.Second), Price: 100, Vol: 100})
		e.OnTick(model.Tick{Symbol: "A", TS: now, Price: 105})
		s, _ := e.Snapshot("A", now, 60, nil, 0, nil)
		if s.Radar == nil || s.Radar.Hits[0].Rule != "rise" || s.VolumeAlert != (universe == "spot") {
			t.Fatalf("%s: alerts inconsistent with market feed: %+v", universe, s.Radar)
		}
	}
}

func TestRadarVolumeNeedsPriceRiseAndLiveData(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertVolumeRatio: 3})
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "spot", sc, nil)
	e.SeedPoint(sym, model.Point{TS: now.Add(-10 * time.Minute), Price: 100})
	e.SeedPoint(sym, model.Point{TS: now.Add(-time.Second), Price: 110, Vol: 10})
	check := func(want bool) {
		t.Helper()
		s, _ := e.Snapshot(sym, now, 60, nil, 0, nil)
		if s.VolumeRatio < 3 || s.VolumeAlert != want || (s.Radar != nil) != want {
			t.Fatalf("want volume alert=%v, got %+v / %+v", want, s, s.Radar)
		}
	}
	tick := func(price float64) {
		now = now.Add(time.Second)
		e.OnTick(model.Tick{Symbol: sym, Price: price, TS: now})
	}
	check(false) // 回填不点亮
	tick(99)
	check(false)
	tick(100)
	check(false)
	tick(101)
	check(true)
	sc.Radar.VolumeMinRisePct = 2
	e.UpdateRadar(sc)
	check(false)
	tick(101)
	check(false)
	tick(102)
	check(true)
	sc.Radar.VolumeBaselineMin = 2
	e.UpdateRadar(sc)
	tick(102)
	check(false)
}

func TestRadarUpdateKeepsUnchangedRulesAndWaitsForFreshQuotes(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertSpreadPct: 1})
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "spot", sc, func(ev model.RadarEvent) {
		events = append(events, ev)
	})
	e.SeedPoint(sym, model.Point{TS: now.Add(-2 * time.Minute), Price: 100})
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104, Bid: 103, Ask: 105})
	e.MarkTriggered(sym, "strategy", now.Add(time.Minute))
	check := func(n int, tags ...string) {
		t.Helper()
		s, ok := e.Snapshot(sym, now, 60, nil, 0, nil)
		var got []string
		if s.Radar != nil {
			got = s.Radar.Tags
		}
		if !ok || !s.InCooldown || s.SignalType != "strategy" || s.Price != 104 ||
			len(events) != n || !slices.Equal(got, tags) {
			t.Fatalf("want %d events, %v active, got %+v / %+v / %+v", n, tags, events, s, s.Radar)
		}
	}
	check(1, "1m急涨", "价差异动")
	sc.AlertChange1mPct = 2
	e.UpdateRadar(sc)
	check(1, "价差异动")
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104, Bid: 103, Ask: 105})
	check(2, "1m急涨", "价差异动")
	if !slices.Equal(events[1].Tags, []string{"1m急涨"}) || len(events[1].Hits) != 1 || events[1].Hits[0].Threshold != 2 {
		t.Fatalf("unrelated rule re-recorded or wrong evidence: %+v", events[1])
	}
	sc.Radar.SpreadEnabled = false
	e.UpdateRadar(sc)
	check(2, "1m急涨")
	sc.Radar.SpreadEnabled = true
	e.UpdateRadar(sc)
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104})
	check(2, "1m急涨")
	e.OnBook(sym, 103, 105)
	check(3, "1m急涨", "价差异动")
	before := e.radar.rules
	sc.Radar.Enabled = false
	e.UpdateRadar(sc)
	check(3)
	sc.Radar.Enabled = true
	e.UpdateRadar(sc)
	check(3)
	// 同一配置关开后，原先在等待序列锁的行情不能倒灌。
	s := e.seriesOf(sym)
	s.mu.Lock()
	late := s.updateRadarLocked(before, model.SymbolMeta{Symbol: sym}, now, radarQuote{99, 103, 105}, false)
	s.mu.Unlock()
	if late != nil {
		t.Fatalf("stale settings produced an event: %+v", late)
	}
	check(3)
	e.OnBook(sym, 103, 105)
	check(4, "价差异动")
	e.OnTick(model.Tick{Symbol: sym, TS: now, Price: 104})
	check(5, "1m急涨", "价差异动")
}

func TestRadarCooldownIsPerRuleSymbolAndMarket(t *testing.T) {
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertSpreadPct: 1})
	sc.Radar.RiseCooldownSec, sc.Radar.SpreadCooldownSec = 10, 4
	metas := []model.SymbolMeta{{Symbol: "A"}, {Symbol: "B"}}
	var events []model.RadarEvent
	install := func(universe string) {
		e.SetMonitoredUniverse(metas, universe, sc, func(ev model.RadarEvent) { events = append(events, ev) })
		for _, m := range metas {
			e.SeedPoint(m.Symbol, model.Point{TS: now.Add(-time.Minute), Price: 100})
		}
	}
	tick := func(sym string, sec int, trigger bool) {
		t.Helper()
		ts := now.Add(time.Duration(sec) * time.Second)
		tick := model.Tick{Symbol: sym, TS: ts, Price: 100, Bid: 100, Ask: 100}
		if trigger {
			tick.Price, tick.Bid, tick.Ask = 104, 103, 105
		}
		e.OnTick(tick)
		s, _ := e.Snapshot(sym, ts, 60, nil, 0, nil)
		if trigger && (s.Radar == nil || len(s.Radar.Hits) != 2) || !trigger && s.Radar != nil {
			t.Fatalf("cooldown affected live status at %d: %+v", sec, s.Radar)
		}
	}
	install("spot")
	tick("A", 0, true)
	tick("A", 1, false)
	tick("A", 2, true) // 两项均在冷却中，仍显示实时，不记历史
	tick("B", 2, true)
	tick("A", 3, false)
	tick("A", 4, true) // 价差已到冷却边界
	sc.Radar.SpreadCooldownSec = 1
	e.UpdateRadar(sc)
	tick("A", 10, true) // 持续命中，过期也不补记
	if len(events) != 3 || events[1].Symbol != "B" || !slices.Equal(events[2].Tags, []string{"价差异动"}) ||
		len(events[2].Hits) != 1 || events[2].Hits[0].CooldownSec != 4 {
		t.Fatalf("cooldown did not filter independent entries: %+v", events)
	}
	tick("A", 11, false)
	tick("A", 12, true)
	install("futures")
	tick("A", 13, true)
	if len(events) != 5 || len(events[3].Hits) != 2 || events[4].Universe != "futures" || len(events[4].Hits) != 2 {
		t.Fatalf("wrong re-entry or leaked cooldown: %+v", events)
	}
}

func TestRadarConcurrentReloadKeepsUnchangedRules(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertDrop5mPct: 4, AlertSpreadPct: 1})
	var recorded atomic.Int32
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "spot", sc, func(ev model.RadarEvent) {
		recorded.Add(int32(len(ev.Hits)))
	})
	e.SeedPoint(sym, model.Point{TS: now.Add(-time.Minute), Price: 100})
	var wg sync.WaitGroup
	for _, action := range []func(int){
		func(i int) {
			e.OnTick(model.Tick{Symbol: sym, Price: 104, TS: now.Add(time.Duration(i) * time.Millisecond)})
		},
		func(int) { e.OnBook(sym, 103, 105) },
		func(int) { e.Snapshot(sym, now, 60, nil, 0, nil) },
		func(i int) {
			sc.AlertDrop5mPct = float64(4 + i%2)
			e.UpdateRadar(sc)
		},
	} {
		wg.Go(func() {
			for i := range 300 {
				action(i)
			}
		})
	}
	wg.Wait()
	e.OnTick(model.Tick{Symbol: sym, Price: 104, TS: now.Add(time.Second), Bid: 103, Ask: 105})
	if recorded.Load() != 2 {
		t.Fatalf("persistent rise and spread recorded %d times", recorded.Load())
	}
}

func TestRadarReloadStillRecordsPendingSpikeOnUnchangedRules(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	meta := model.SymbolMeta{Symbol: sym}
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertDrop5mPct: 4, AlertSpreadPct: 1})
	e.SetMonitoredUniverse([]model.SymbolMeta{meta}, "spot", sc, nil)
	e.SeedPoint(sym, model.Point{TS: now.Add(-5 * time.Minute), Price: 120})
	e.SeedPoint(sym, model.Point{TS: now.Add(-time.Minute), Price: 100})
	// ticker 与 book 已取得旧配置，等待序列锁时仅调整了急跌阈值。
	pending := e.radar.rules
	sc.AlertDrop5mPct = 5
	e.UpdateRadar(sc)
	s := e.seriesOf(sym)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addLocked(model.Point{TS: now, Price: 104})
	tick := s.updateRadarLocked(pending, meta, now, radarQuote{seq: 1}, false)
	book := s.updateRadarLocked(pending, meta, now, radarQuote{2, 103, 105}, true)
	if tick == nil || !slices.Equal(tick.Tags, []string{"1m急涨"}) ||
		book == nil || !slices.Equal(book.Tags, []string{"价差异动"}) {
		t.Fatalf("lost pending spike or evaluated modified rule with old data: %+v / %+v", tick, book)
	}
	// 唯一一笔急涨和宽价差均已回落；急跌必须由新配置下的首笔 ticker 触发。
	s.addLocked(model.Point{TS: now.Add(time.Second), Price: 100})
	next := s.updateRadarLocked(e.radar.rules, meta, now.Add(time.Second), radarQuote{3, 100, 100}, false)
	if next == nil || !slices.Equal(next.Tags, []string{"5m急跌"}) || next.Hits[0].Threshold != 5 {
		t.Fatalf("new data did not use updated condition: %+v", next)
	}
}

func TestRadarCooldownSurvivesPoolAndMarketChanges(t *testing.T) {
	const sym = "TESTUSDT"
	e := NewEngine()
	now := time.Now()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertSpreadPct: 1})
	sc.Radar.SpreadCooldownSec = 10
	var events []model.RadarEvent
	enter := func(market string, sec int, count int) {
		t.Helper()
		ts := now.Add(time.Duration(sec) * time.Second)
		e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, market, sc, func(ev model.RadarEvent) {
			events = append(events, ev)
		})
		if snap, ok := e.Snapshot(sym, ts, 60, nil, 0, nil); !ok || snap.Radar != nil || snap.Price != 0 || snap.HasSpread {
			t.Fatalf("stale market data on reentry: %+v", snap)
		}
		e.OnTick(model.Tick{Symbol: sym, TS: ts, Price: 100, Bid: 99, Ask: 101})
		snap, _ := e.Snapshot(sym, ts, 60, nil, 0, nil)
		if snap.Radar == nil || len(events) != count {
			t.Fatalf("%s at %ds: live %+v, history %+v", market, sec, snap.Radar, events)
		}
	}
	enter("spot", 0, 1)
	e.SetUniverse(nil)
	enter("spot", 1, 1)
	enter("futures", 2, 2)
	enter("spot", 3, 2)
	e.SetUniverse(nil)
	enter("spot", 10, 3)
	e.SetUniverse(nil)
	e.pruneRadarHistoryLocked(time.Now().Add(24 * time.Hour))
	if len(e.radarHistory) != 0 {
		t.Fatal("expired cooldowns were retained")
	}
}
