package trading

import (
	"slices"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestBookExposureIncludesWaitingOrdersAndLocalRisk(t *testing.T) {
	cfg := config.Default()
	cfg.Risk.StopLossPct = 1
	cfg.Risk.MaxSpreadPct = 0
	d := &Desk{cfg: func() config.Config { return cfg }}
	d.s.Open = map[string]holding{
		"held":      {Position: model.Position{Universe: "futures", Symbol: "BTCUSDT"}},
		"strategy":  {Position: model.Position{Universe: "futures", Symbol: "ADAUSDT", StrategyID: "frozen"}},
		"elsewhere": {Position: model.Position{Universe: "spot", Symbol: "XRPUSDT"}},
	}
	d.s.Pending = map[string]intent{
		"waiting":   {Ticket: Ticket{Universe: "futures", Symbol: "SOLUSDT", Type: "STOP_LIMIT"}},
		"reserved":  {Ticket: Ticket{Universe: "futures", Symbol: "ETHUSDT", Type: "LIMIT"}},
		"elsewhere": {Ticket: Ticket{Universe: "spot", Symbol: "BTCUSDT", Type: "MARKET"}},
	}
	got := d.BookExposure("futures")
	slices.Sort(got.Positions)
	slices.Sort(got.Orders)
	if !slices.Equal(got.Positions, []string{"ADAUSDT", "BTCUSDT"}) ||
		!slices.Equal(got.Orders, []string{"ETHUSDT", "SOLUSDT"}) ||
		!slices.Equal(got.Risk, []string{"BTCUSDT", "SOLUSDT"}) {
		t.Fatalf("unexpected protection %+v", got)
	}
}
