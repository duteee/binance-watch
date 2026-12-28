package market

import (
	"math"
	"slices"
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
	r := radarRules{universe: "spot", rise: 3, spread: 1, window: 60}
	meta := model.SymbolMeta{Symbol: "TESTUSDT"}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Book 2 was applied first while ticker 1 was waiting on the Series lock.
	s.updateRadarLocked(r, meta, now, radarQuote{2, 104, 104.1}, true)
	ev := s.updateRadarLocked(r, meta, now, radarQuote{1, 101, 105}, false)
	if ev == nil || !slices.Equal(ev.Tags, []string{"1m急涨"}) || ev.SpreadPct >= 1 {
		t.Fatalf("older ticker overwrote newer book %+v", ev)
	}
	if s.radar.current(r, now.Add(time.Minute)) != nil {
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
