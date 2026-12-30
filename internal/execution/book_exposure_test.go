package execution

import (
	"slices"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestBookExposureManualProtectionOnly(t *testing.T) {
	var c config.Config
	m := &Manager{cfg: func() config.Config { return c }, positions: map[string]*model.Position{
		"BTCUSDT": {},
		"ETHUSDT": {Universe: "futures", StrategyID: "frozen"},
		"OTHER":   {Universe: "spot"},
	}}
	for _, risk := range []config.RiskConfig{{}, {StopLossPct: 1}, {TakeProfitPct: 1}, {TrailingStopPct: 1}} {
		c.Risk = risk
		got := m.BookExposure("futures")
		slices.Sort(got.Positions)
		var wantRisk []string
		if risk != (config.RiskConfig{}) {
			wantRisk = []string{"BTCUSDT"}
		}
		if !slices.Equal(got.Positions, []string{"BTCUSDT", "ETHUSDT"}) || !slices.Equal(got.Risk, wantRisk) {
			t.Fatalf("risk %+v, exposure %+v", risk, got)
		}
	}
}
