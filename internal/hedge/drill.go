package hedge

import (
	"context"
	"errors"
	"time"

	"binance-trader/internal/venue"
)

type DrillReport struct {
	Scenario  string          `json:"scenario"`
	State     State           `json:"state"`
	AtFailure *venue.Snapshot `json:"atFailure,omitempty"`
	Final     venue.Snapshot  `json:"final"`
	Submits   int             `json:"submits"`
	Verified  bool            `json:"verified"`
}

func example() Config {
	return Config{Symbols: []string{"TESTUSDT"}, SlippageBps: 10, MinMarginLevel: 1.5, MinLiquidationPct: 10,
		Policy: LedgerPolicy{Equity: 100000, Depth: 5000, Step: .01, MinOrder: 5, DailyLossPct: 1, DrawdownPct: 5}}
}

// Start with a synthetic, fully matched position. No loan or entry order is
// placed, and the initial prices carry no strategy or alpha assumptions.
func setupDrill() (*Book, *paperVenue, EntryRecord) {
	cfg := example()
	c := EntryRecord{TS: 1794614700, Symbol: cfg.Symbols[0], Strategy: "fixture"}
	v := &paperVenue{cfg: cfg, Cash: cfg.Policy.Equity + 1000, Assets: map[string]*wallet{}, Reports: map[string]venue.Result{}}
	b := newBook(cfg, v, nil, "drill")
	b.now = func() time.Time { return time.Unix(c.TS+3, 0) }
	v.now = b.now
	v.Assets[c.Symbol] = &wallet{Spot: 100, Perp: 100, Entry: 100, Long: 10, Principal: 10, Rate: .2, BorrowMS: c.TS * 1000, LastMS: c.TS * 1000}
	b.Positions[c.Symbol] = &Position{Plan: Decision{EntryRecord: c, Qty: 10, Gross: 2000, Notional: 1000},
		MarkGross: 2000, Phase: "OPEN", Loan: 10, Sold: 10, SpotCash: 1000, Perp: 10, PerpEntry: 100, Fees: map[string]float64{}}
	b.Cooldowns[c.Symbol] = c.TS + 3600
	return b, v, c
}

// Drill is intentionally closed over a synthetic wallet. No exchange client,
// stored configuration or live account can be supplied via the request.
func Drill(scenario string) (DrillReport, error) {
	b, v, c := setupDrill()
	ctx := context.Background()
	var out DrillReport
	out.Scenario = scenario
	switch scenario {
	case "normal", "thin-exit":
	case "reject-exit":
		v.fault = venue.PerpSell
		v.behavior = "reject"
	case "partial-perp":
		v.fault = venue.PerpSell
		v.behavior = "partial"
	case "unknown-perp":
		v.fault = venue.PerpSell
		v.behavior = "unknown"
	case "unknown-repay":
		v.fault = venue.Repay
		v.behavior = "unknown"
	case "unknown-buy":
		v.fault = venue.MarginBuy
		v.behavior = "unknown"
	case "reject-buy":
		v.fault = venue.MarginBuy
		v.behavior = "reject"
	default:
		return out, errors.New("未知演练场景")
	}
	if scenario == "thin-exit" {
		v.cfg.Policy.Depth = 445
	}
	err := b.exit(ctx, c.Symbol, "演练存量退出")
	if err != nil && len(b.Positions) > 0 {
		x, _ := v.Inspect(ctx, c.Symbol)
		out.AtFailure = &x
		if b.Pending != nil {
			if err = b.Resolve(ctx, ""); err != nil {
				return out, err
			}
		}
		if err = b.exit(ctx, c.Symbol, "查单后核实剩余风险"); err != nil {
			return out, err
		}
	}
	out.Final, err = v.Inspect(ctx, c.Symbol)
	if err != nil {
		return out, err
	}
	if err = b.mark(out.Final); err != nil {
		return out, err
	}
	out.State = b.State
	out.Submits = len(v.IDs)
	out.Verified = out.Final.PerpQty == 0 && out.Final.Debt == 0 && b.Pending == nil && len(b.Positions) == 0 && len(b.Completed) == 1 && b.Paused
	return out, nil
}
