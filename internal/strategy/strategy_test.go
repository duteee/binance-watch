package strategy

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func baseCfg() config.StrategyConfig {
	return config.StrategyConfig{
		Enabled: true, PriceChange1mPct: 3, PriceDrop5mPct: 4,
		VolumeSurgeRatio: 5, VolumeSurgeWindowMin: 60,
		SpreadExpandPct: 1.5, CooldownMin: 10,
	}
}

func baseSnap() model.Snapshot {
	return model.Snapshot{Symbol: "TESTUSDT", Price: 100, Change1mPct: 0, Change5mPct: 0, VolumeRatio: 1, SpreadPct: 0.1}
}

func TestDisabledReturnsNil(t *testing.T) {
	cfg := baseCfg()
	cfg.Enabled = false
	s := baseSnap()
	s.Change1mPct = 99
	if got := Evaluate(s, cfg); got != nil {
		t.Fatalf("disabled strategy must not signal, got %+v", got)
	}
}

func TestPriceSurgePriorityOverVolume(t *testing.T) {
	s := baseSnap()
	s.Change1mPct = 3.5
	s.VolumeRatio = 9
	got := Evaluate(s, baseCfg())
	if got == nil || got.Type != model.SignalPriceSurge || got.Side != "LONG" {
		t.Fatalf("expected surge LONG, got %+v", got)
	}
}

func TestVolumeSurgeRequiresPriceUp(t *testing.T) {
	s := baseSnap()
	s.VolumeRatio = 8
	s.Change1mPct = -0.5
	if got := Evaluate(s, baseCfg()); got != nil {
		t.Fatalf("volume surge with falling price must not signal, got %+v", got)
	}
	s.Change1mPct = 0.5
	got := Evaluate(s, baseCfg())
	if got == nil || got.Type != model.SignalVolumeSurge {
		t.Fatalf("expected volume surge, got %+v", got)
	}
}

func TestPriceCrashShort(t *testing.T) {
	s := baseSnap()
	s.Change5mPct = -4.2
	got := Evaluate(s, baseCfg())
	if got == nil || got.Type != model.SignalPriceCrash || got.Side != "SHORT" {
		t.Fatalf("expected crash SHORT, got %+v", got)
	}
}

func TestSpreadSideFollows1m(t *testing.T) {
	s := baseSnap()
	s.SpreadPct = 2.0
	s.Change1mPct = -0.2
	got := Evaluate(s, baseCfg())
	if got == nil || got.Type != model.SignalSpreadBlowout || got.Side != "SHORT" {
		t.Fatalf("expected spread SHORT on falling 1m, got %+v", got)
	}
}

type stubRule struct{}

func (stubRule) Name() model.SignalType { return model.SignalManual }
func (stubRule) Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	return &model.Signal{Symbol: snap.Symbol, Type: model.SignalManual, Side: "LONG", Price: snap.Price}
}

func TestCustomRuleRegistrationOCP(t *testing.T) {
	orig := DefaultRules
	defer func() { DefaultRules = orig }()
	DefaultRules = append([]Rule{stubRule{}}, orig...)
	got := Evaluate(baseSnap(), baseCfg())
	if got == nil || got.Type != model.SignalManual {
		t.Fatalf("custom rule should win when registered first, got %+v", got)
	}
}
