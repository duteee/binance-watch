package market

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestSnapshotDistinguishesUnavailableAndFlat(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "A"}})
	snapshot := func(at time.Time) model.Snapshot {
		t.Helper()
		s, ok := e.Snapshot("A", at, 60, []time.Duration{time.Minute, 24 * time.Hour}, time.Minute, nil)
		if !ok || len(s.Changes) != 2 {
			t.Fatalf("missing scanner windows: %+v", s)
		}
		return s
	}
	wire := func(s model.Snapshot) string {
		t.Helper()
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cold := wire(snapshot(now))
	if strings.Count(cold, `"unavailable":true`) != 2 || !strings.Contains(cold, `"volatilityIncomplete":true`) ||
		!strings.Contains(cold, `"hasChange24h":false`) || !strings.Contains(cold, `"hasQuoteVolume24h":false`) {
		t.Fatalf("missing cold-start flags: %s", cold)
	}

	e.SetUniverse([]model.SymbolMeta{{Symbol: "A", HasChange24h: true, HasQuoteVolume24h: true}})
	e.SeedPoint("A", model.Point{TS: now.Add(-30 * time.Second), Price: 100})
	e.SeedPoint("A", model.Point{TS: now, Price: 101})
	partial := snapshot(now)
	if !partial.Changes[0].Unavailable || partial.Changes[1].Unavailable || !partial.VolatilityIncomplete || partial.VolatilityPct != 1 {
		t.Fatalf("partial history must keep the measured range and an independent ticker: %+v", partial)
	}

	e.SeedPoint("A", model.Point{TS: now.Add(-time.Minute), Price: 101})
	flat := snapshot(now)
	data := wire(flat)
	if flat.Changes[0].Pct != 0 || flat.Changes[1].Pct != 0 || strings.Contains(data, "unavailable") ||
		strings.Contains(data, "volatilityIncomplete") || !strings.Contains(data, `"hasChange24h":true`) ||
		!strings.Contains(data, `"hasQuoteVolume24h":true`) {
		t.Fatalf("real zero returns must remain rankable: %s", data)
	}
	if stale := snapshot(now.Add(2 * time.Minute)); !stale.Changes[0].Unavailable || !stale.VolatilityIncomplete {
		t.Fatalf("no observations within the window: %+v", stale)
	}
}

func TestSnapshotLongWindowCoverage(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).Truncate(time.Minute)
	const window = 2 * time.Hour
	for _, tc := range []struct {
		name        string
		skip        int
		unavailable bool
		incomplete  bool
		gapped      bool
	}{
		{"complete", -1, false, false, false},
		{"missing start", 0, true, true, false},
		{"gap in middle", 42, false, false, true},
		{"missing last closed minute", 119, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := NewEngine()
			e.SetUniverse([]model.SymbolMeta{{Symbol: "A", PriceChange24h: 3, QuoteVolume24h: 500}})
			for i := 0; i < 120; i++ {
				if i == tc.skip {
					continue
				}
				c := model.Candle{TS: now.Add(-window + time.Duration(i)*time.Minute).Unix(), Open: 100, High: 110, Low: 90, Close: 100}
				if i >= 118 {
					c.Close = 110
				}
				e.SeedCandle("A", c)
			}
			s, ok := e.Snapshot("A", now, 60, []time.Duration{window, 24 * time.Hour}, window, nil)
			if !ok || s.VolatilityIncomplete != tc.incomplete || s.VolatilityGapped != tc.gapped || s.VolatilityPct != 20 ||
				s.Changes[0].Unavailable != tc.unavailable || (!tc.unavailable && s.Changes[0].Pct != 10) {
				t.Fatalf("wrong coverage or changed indicator values: %+v", s)
			}
			encoded, err := json.Marshal(s)
			if err != nil || strings.Contains(string(encoded), `"volatilityGapped":true`) != tc.gapped {
				t.Fatalf("unexpected gap flag: %s (%v)", encoded, err)
			}
			if !s.HasChange24h || !s.HasQuoteVolume24h || s.Changes[1].Unavailable || s.Changes[1].Pct != 3 {
				t.Fatalf("legacy non-zero metadata must remain available: %+v", s)
			}
		})
	}
}

func TestSnapshotChangeBaselineTolerance(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct{ window, tolerance time.Duration }{
		{10 * time.Second, 10 * time.Second},
		{5 * time.Minute, time.Minute},
	} {
		for _, late := range []time.Duration{0, time.Nanosecond} {
			e := NewEngine()
			e.SetUniverse([]model.SymbolMeta{{Symbol: "A"}})
			base := now.Add(-tc.window - tc.tolerance - late)
			e.SeedPoint("A", model.Point{TS: base, Price: 100})
			e.SeedPoint("A", model.Point{TS: now, Price: 110})
			s, _ := e.Snapshot("A", now, 60, []time.Duration{tc.window}, tc.window, nil)
			if c := s.Changes[0]; c.Pct != 10 || c.Unavailable != (late > 0) {
				t.Fatalf("window=%v extra baseline age=%v: %+v", tc.window, late, c)
			}
		}
	}
}

func TestSnapshotVolatilityRequiresDistinctTimelySamples(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const window = 5 * time.Minute
	for _, tc := range []struct {
		name       string
		first      time.Duration
		last       time.Duration
		incomplete bool
	}{
		{"on boundary", time.Minute, window, false},
		{"late first sample", time.Minute + time.Nanosecond, window, true},
		{"same timestamp", time.Minute, time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := NewEngine()
			e.SetUniverse([]model.SymbolMeta{{Symbol: "A"}})
			start := now.Add(-window)
			e.SeedPoint("A", model.Point{TS: start.Add(-time.Second), Price: 90})
			e.SeedPoint("A", model.Point{TS: start.Add(tc.first), Price: 100})
			e.SeedPoint("A", model.Point{TS: start.Add(tc.last), Price: 105})
			s, _ := e.Snapshot("A", now, 60, nil, window, nil)
			if s.VolatilityPct != 5 || s.VolatilityIncomplete != tc.incomplete || s.VolatilityGapped {
				t.Fatalf("unexpected sampled range: %+v", s)
			}
		})
	}
}

func TestSnapshotLongWindowOneStaleBar(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).Truncate(time.Minute)
	const window = 2 * time.Hour
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "A"}})
	e.SeedCandle("A", model.Candle{TS: now.Add(-window).Unix(), Open: 100, High: 110, Low: 90, Close: 100})
	s, _ := e.Snapshot("A", now, 60, []time.Duration{window}, window, nil)
	if !s.Changes[0].Unavailable || !s.VolatilityIncomplete || s.VolatilityGapped || s.VolatilityPct != 20 {
		t.Fatalf("a single baseline candle cannot also supply the latest price: %+v", s)
	}
}

func TestSnapshotDayRangeGapAndStaleTail(t *testing.T) {
	const window = 24 * time.Hour
	now := time.Unix(1_700_000_000, 0)
	e := NewEngine()
	e.SetUniverse([]model.SymbolMeta{{Symbol: "A", HasChange24h: true}})
	// 回填与实时流之间缺一分钟，末根是最近已收盘的分钟线。
	for i := 1440; i >= 1; i-- {
		if i == 2 {
			continue
		}
		at := now.Truncate(time.Minute).Add(-time.Duration(i) * time.Minute)
		e.SeedCandle("A", model.Candle{TS: at.Unix(), Open: 100, High: 105, Low: 95, Close: 100})
	}
	s, _ := e.Snapshot("A", now, 60, []time.Duration{window}, window, nil)
	if s.VolatilityIncomplete || !s.VolatilityGapped || s.VolatilityPct != 10 || s.Changes[0].Unavailable {
		t.Fatalf("gapped range must not hide the 24h ticker: %+v", s)
	}
	stale, _ := e.Snapshot("A", now.Add(time.Minute), 60, []time.Duration{window}, window, nil)
	if !stale.VolatilityIncomplete || stale.VolatilityGapped || stale.VolatilityPct != 10 {
		t.Fatalf("a missing tail must take precedence over a gap: %+v", stale)
	}
}
