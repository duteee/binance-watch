package market

import (
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestRadarDecimalBoundaries(t *testing.T) {
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertVolumeRatio: 2})
	sc.Radar.VolumeMinRisePct = 3
	e := NewEngine()
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "spot", sc, func(v model.RadarEvent) {
		events = append(events, v)
	})
	now := time.Now()
	e.SeedPoint("A", model.Point{TS: now.Add(-10 * time.Minute), Price: .100})
	e.OnTick(model.Tick{Symbol: "A", TS: now, Price: .10299999999, VolDelta: 10})
	if len(events) > 0 {
		t.Fatal("price below threshold must not fire")
	}
	e.OnTick(model.Tick{Symbol: "A", TS: now.Add(time.Second), Price: .103, VolDelta: 10})
	if len(events) != 1 || len(events[0].Hits) != 2 || events[0].Hits[0].Value != 3 || events[0].Hits[1].RisePct != 3 {
		t.Fatalf("exact decimal boundary lost: %+v", events)
	}
}

func TestRadarShortPeriodWaitsForRealTimeCoverage(t *testing.T) {
	sc := config.NormalizeScanner(config.ScannerConfig{AlertChange1mPct: 3, AlertVolumeRatio: 2})
	sc.Radar.RiseWindowSec, sc.Radar.VolumeWindowSec = 10, 10
	e := NewEngine()
	var events []model.RadarEvent
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "A"}}, "spot", sc, func(v model.RadarEvent) {
		events = append(events, v)
	})
	end := time.Now().Truncate(time.Minute)
	e.SeedPoint("A", model.Point{TS: end.Add(-10 * time.Minute), Price: 100})
	e.SeedPoint("A", model.Point{TS: end.Add(-time.Minute), Price: 100})
	e.SeedPoint("A", model.Point{TS: end, Price: 105})
	e.OnTick(model.Tick{Symbol: "A", TS: end.Add(5 * time.Second), Price: 105, VolDelta: 10})
	if len(events) != 0 {
		t.Fatalf("minute close mistaken for 10s baseline: %+v", events)
	}
	e.OnTick(model.Tick{Symbol: "A", TS: end.Add(15 * time.Second), Price: 110, VolDelta: 10})
	if len(events) != 1 || len(events[0].Hits) != 2 {
		t.Fatalf("short-window hit missing after warm-up: %+v", events)
	}
}
