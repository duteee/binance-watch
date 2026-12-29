package strategyx

import (
	"reflect"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

const fillAt = (portfolioStart + 60) * 1000

func TestReplayExecutionBookFills(t *testing.T) {
	d := semanticsStrategy()
	d.Exits.OnSignalExpr = "idx==1"
	candles := map[string][]model.Candle{"A": portfolioBars(100, 100, 100)}
	l2 := []BookSnapshot{
		{Symbol: "A", TimeMS: fillAt - 500, Bids: []BookLevel{{99, 10}}, Asks: []BookLevel{{101, 1}, {103, 2}}},
		{Symbol: "A", TimeMS: fillAt + 1, Bids: []BookLevel{{1, 5}}, Asks: []BookLevel{{2, 1000}}},
		{Symbol: "A", TimeMS: fillAt + 60000, Bids: []BookLevel{{110, 1}, {109, 2}}},
	}
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, Execution: &ReplayExecution{OrderBooks: l2}}
	p := PortfolioOptions{Allocation: "strategy"}
	r := portfolioRun(t, d, candles, opts, p)
	if r.PartialFills != 1 || r.UnfilledOrders != 0 || len(r.Trades) != 1 || r.OpenAtEnd {
		t.Fatalf("fills %+v", r)
	}
	nearPortfolio(t, "depth", r.Allocations[0].Allocated, 307)
	nearPortfolio(t, "ask VWAP", r.Trades[0].EntryPrice, 307./3)
	nearPortfolio(t, "bid VWAP", r.Trades[0].ExitPrice, 328./3)
	nearPortfolio(t, "net", r.FinalEquity, 1021)
	if again := portfolioRun(t, d, candles, opts, p); !reflect.DeepEqual(r, again) {
		t.Fatal("order book consumed across runs")
	}
	opts.Execution.MaxBookAgeMS = 499
	r = portfolioRun(t, d, candles, opts, p)
	if len(r.Trades) != 0 || r.UnfilledOrders != 1 || r.FinalEquity != 1000 {
		t.Fatalf("stale or future depth used %+v", r)
	}
}

func TestReplayExecutionVolumeKnownAtFill(t *testing.T) {
	d := semanticsStrategy()
	d.Exits.OnSignalExpr = "idx==1"
	bars := portfolioBars(100, 100, 120)
	bars[0].Vol, bars[1].Vol, bars[2].Vol = 6, 2, 9000
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, Execution: &ReplayExecution{ParticipationPct: 50}}
	r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
	if len(r.Trades) != 1 || r.PartialFills != 2 || r.UnclosedPositions != 1 || !r.OpenAtEnd {
		t.Fatalf("unexpected fills %+v", r)
	}
	nearPortfolio(t, "entry", r.Allocations[0].Allocated, 300)
	nearPortfolio(t, "sold qty", r.Trades[0].Qty, 1)
	nearPortfolio(t, "residual marked", r.FinalEquity, 1040)
	bars[0].Vol = 0
	r = portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
	if r.UnfilledOrders != 1 || r.FinalEquity != 1000 {
		t.Fatalf("zero quantity filled %+v", r)
	}
}

func TestReplayExecutionReversalSharesDepth(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.EntryRules = append(d.EntryRules, EntryRule{ID: "opposite", Side: SideShort, WhenExpr: "idx == 1"})
	bars := portfolioBars(100, 100, 100)
	x := &ReplayExecution{OrderBooks: []BookSnapshot{
		{Symbol: "A", TimeMS: fillAt, Asks: []BookLevel{{100, 10}}},
		{Symbol: "A", TimeMS: fillAt + 60000, Bids: []BookLevel{{100, 12}}},
	}}
	r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, BacktestOptions{Execution: x, Capital: 1000, FeeRate: -1}, PortfolioOptions{})
	if len(r.Trades) != 1 || r.Trades[0].ExitReason != ReasonReverse || r.PartialFills != 1 || len(r.Allocations) != 2 {
		t.Fatalf("unexpected reversal %+v", r)
	}
	nearPortfolio(t, "reverse uses remaining depth", r.Allocations[1].Allocated, 200)
	x.OrderBooks[1].Bids[0].Qty = 8
	r = portfolioRun(t, d, map[string][]model.Candle{"A": bars}, BacktestOptions{Execution: x, Capital: 1000, FeeRate: -1}, PortfolioOptions{})
	if r.Trades[0].Qty != 8 || r.Allocations[1].Allocated != 0 || r.UnclosedPositions != 1 {
		t.Fatalf("reversed while still holding %+v", r)
	}
}

func TestReplayExecutionFundingAndIsolatedLiquidation(t *testing.T) {
	for _, margin := range []*ReplayMargin{nil, {Leverage: 5, MaintenancePct: 1}} {
		for _, side := range []string{SideLong, SideShort} {
			d := semanticsStrategy()
			d.EntryRules[0].Side = side
			bars := portfolioBars(100, 100, 100)
			x := &ReplayExecution{Margin: margin, Funding: []FundingSettlement{
				{Symbol: "A", TimeMS: fillAt, MarkPrice: 100, RatePct: 20},
				{Symbol: "A", TimeMS: fillAt + 10, MarkPrice: 100, RatePct: 1},
				{Symbol: "A", TimeMS: fillAt + 20, MarkPrice: 100, RatePct: 1},
			}}
			r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, BacktestOptions{Capital: 1000, FeeRate: -1, Execution: x}, PortfolioOptions{Allocation: "strategy"})
			want := -20.
			if side == SideShort {
				want = 20
			}
			nearPortfolio(t, "funding", r.TotalFunding, want)
			nearPortfolio(t, "trade funding", r.Trades[0].Funding, want)
			nearPortfolio(t, "equity", r.FinalEquity, 1000+want)
			nearPortfolio(t, "settled before close", r.EquityCurve[1].Equity, 1000+want)
		}
	}
	d := semanticsStrategy()
	x := &ReplayExecution{Margin: &ReplayMargin{Leverage: 10, MaintenancePct: 1, LiquidationFeePct: .25}}
	opts := BacktestOptions{Capital: 500, FeeRate: -1, Execution: x, EventReplay: &EventReplay{Mode: "events", Events: []MarketEvent{
		{Type: "mark", Symbol: "A", TimeMS: fillAt + 123, Price: 90.5},
		{Type: "mark", Symbol: "A", TimeMS: fillAt + 234, Price: 110},
	}}}
	candles := map[string][]model.Candle{"A": portfolioBars(100, 100, 120)}
	r := portfolioRun(t, d, candles, opts, PortfolioOptions{Allocation: "strategy"})
	if r.Liquidations != 1 || len(r.Trades) != 1 || r.Trades[0].ExitReason != ReasonLiquidation || r.Trades[0].ExitTimeMS != fillAt+123 {
		t.Fatalf("liquidation %+v", r)
	}
	nearPortfolio(t, "mark settlement", r.FinalEquity, 500-95-905*.0025)
	opts.EventReplay.Events[0].Price = 40
	r = portfolioRun(t, d, candles, opts, PortfolioOptions{Allocation: "strategy"})
	nearPortfolio(t, "isolated gap", r.FinalEquity, 400)
}

func TestReplayExecutionFundingAfterPartialClose(t *testing.T) {
	d := semanticsStrategy()
	d.Exits.ScaleOut = []ScaleOut{{AtPct: 1, Fraction: .5}}
	x := &ReplayExecution{Margin: &ReplayMargin{Leverage: 5, MaintenancePct: 1}, Funding: []FundingSettlement{
		{Symbol: "A", TimeMS: fillAt + 60000, MarkPrice: 100, RatePct: 1},
		{Symbol: "A", TimeMS: fillAt + 60001, MarkPrice: 100, RatePct: 1},
	}}
	r := portfolioRun(t, d, map[string][]model.Candle{"A": portfolioBars(100, 102, 100, 100)}, BacktestOptions{Capital: 1000, FeeRate: -1, Execution: x}, PortfolioOptions{Allocation: "strategy"})
	if len(r.Trades) != 2 {
		t.Fatalf("legs %+v", r.Trades)
	}
	nearPortfolio(t, "fee before reduction", r.Trades[0].Funding, -5)
	nearPortfolio(t, "remaining funding", r.Trades[1].Funding, -10)
	nearPortfolio(t, "settlement", r.FinalEquity, 985)
}

func TestSharedPortfolioPriorityAndIdentity(t *testing.T) {
	a, b := semanticsStrategy(), semanticsStrategy()
	b.ID = "second"
	b.EntryRules[0].Priority = 8
	b.EntryRules[0].Side = SideShort
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, AdditionalStrategies: []*CompiledStrategy{compileSemantics(t, b)}}
	p := PortfolioOptions{Allocation: "strategy"}
	bars := map[string][]model.Candle{"A": portfolioBars(100, 100, 90)}
	r := portfolioRun(t, a, bars, opts, p)
	if len(r.StrategyIDs) != 2 || len(r.Trades) != 1 || r.Trades[0].StrategyID != b.ID || r.Allocations[0].StrategyID != b.ID || r.Allocations[1].Allocated != 0 || !strings.Contains(r.Allocations[1].Reason, b.ID) {
		t.Fatalf("ownership %+v", r)
	}
	nearPortfolio(t, "short PnL", r.FinalEquity, 1100)
	a.Scope = Scope{Type: "symbol", Symbols: []string{"A"}}
	b.Scope = Scope{Type: "symbol", Symbols: []string{"B"}}
	bars["B"] = portfolioBars(100, 100, 90)
	opts.AdditionalStrategies = []*CompiledStrategy{compileSemantics(t, b)}
	r = portfolioRun(t, a, bars, opts, p)
	if r.PeakPositions != 2 || len(r.Trades) != 2 {
		t.Fatalf("shared %+v", r)
	}
	for _, rec := range r.Allocations {
		nearPortfolio(t, "shared capital", rec.Allocated, 500)
	}
	nearPortfolio(t, "opposite returns cancel", r.FinalEquity, 1000)
}

func TestSharedPortfolioIntrabarCompetition(t *testing.T) {
	a, b := semanticsStrategy(), semanticsStrategy()
	b.ID = "tick"
	b.EntryRules[0].Trigger = &Trigger{Type: "trade", Edge: "level"}
	b.EntryRules[0].WhenExpr = "price>0"
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, AdditionalStrategies: []*CompiledStrategy{compileSemantics(t, b)}, EventReplay: &EventReplay{Mode: "events", Events: []MarketEvent{
		{Type: "trade", Symbol: "A", TimeMS: fillAt - 2000, Price: 101},
		{Type: "trade", Symbol: "A", TimeMS: fillAt - 1000, Price: 100},
	}}}
	r := portfolioRun(t, a, map[string][]model.Candle{"A": portfolioBars(100, 100, 110)}, opts, PortfolioOptions{})
	if len(r.Trades) != 1 || r.Trades[0].StrategyID != "tick" || len(r.Allocations) != 2 || r.Allocations[1].Allocated != 0 {
		t.Fatalf("owner changed %+v", r)
	}
}

func TestReplayScaleIn(t *testing.T) {
	d := semanticsStrategy()
	d.Position.AllowPyramid = true
	d.Position.ScaleIn = []ScaleIn{{AtPct: 1, Fraction: 1}}
	bars := portfolioBars(100, 110, 110, 110)
	bars[2].Open = 110
	for _, mode := range []string{"strategy", "equal"} {
		r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, BacktestOptions{Capital: 1000, FeeRate: -1}, PortfolioOptions{Allocation: mode, MaxPositions: 1})
		if r.PeakPositions != 1 || len(r.Trades) != 1 || len(r.Allocations) != 2 || r.Allocations[1].Kind != "add" {
			t.Fatalf("scale in %+v", r)
		}
		nearPortfolio(t, "first", r.Allocations[0].Allocated, 500)
		nearPortfolio(t, "add", r.Allocations[1].Allocated, 500)
		nearPortfolio(t, "avg cost", r.Trades[0].EntryPrice, 1000/(5.+500./110))
		nearPortfolio(t, "net", r.FinalEquity, 1050)
	}
}

func TestReplayExecutionRejectAmbiguity(t *testing.T) {
	cs := compileSemantics(t, semanticsStrategy())
	for _, x := range []*ReplayExecution{
		{ParticipationPct: 150},
		{MaxBookAgeMS: 100},
		{Margin: &ReplayMargin{Leverage: 10, MaintenancePct: 10}},
		{Funding: []FundingSettlement{{"A", fillAt, 1, 100}, {"A", fillAt, 1, 100}}},
		{OrderBooks: []BookSnapshot{{Symbol: "A", TimeMS: fillAt, Bids: []BookLevel{{100, 1}}, Asks: []BookLevel{{90, 1}}}}},
	} {
		if err := x.Validate(); err == nil {
			t.Fatalf("accepted %+v", x)
		}
	}
	if err := ValidateReplayStrategies(cs, []*CompiledStrategy{cs}, nil, nil); err == nil {
		t.Fatal("accepted duplicate strategy")
	}
}

func TestSharedPortfolioWeightsAndMissingDepth(t *testing.T) {
	a, b := semanticsStrategy(), semanticsStrategy()
	a.Scope = Scope{Type: "symbol", Symbols: []string{"A"}}
	b.Scope = Scope{Type: "symbol", Symbols: []string{"B"}}
	b.ID = "second"
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, AdditionalStrategies: []*CompiledStrategy{compileSemantics(t, b)}}
	p := PortfolioOptions{Allocation: "weights", Weights: map[string]float64{"A": 3, "B": 1}}
	candles := map[string][]model.Candle{"A": portfolioBars(100, 100, 110), "B": portfolioBars(100, 100, 110)}
	r := portfolioRun(t, a, candles, opts, p)
	nearPortfolio(t, "A weight across strategies", r.Allocations[0].Allocated, 750)
	nearPortfolio(t, "B weight across strategies", r.Allocations[1].Allocated, 250)
	// One symbol can have two eligible policies but still has only one weight.
	b.Scope.Symbols = []string{"A", "B"}
	b.EntryRules[0].Side = SideShort
	opts.AdditionalStrategies = []*CompiledStrategy{compileSemantics(t, b)}
	r = portfolioRun(t, a, candles, opts, p)
	nearPortfolio(t, "overlapping A", r.Allocations[0].Allocated, 750)
	nearPortfolio(t, "overlapping B", r.Allocations[2].Allocated, 250)
	p.MaxPositions = 1
	opts.Execution = &ReplayExecution{OrderBooks: []BookSnapshot{{Symbol: "A", TimeMS: fillAt, Bids: []BookLevel{{100, 100}}}}}
	r = portfolioRun(t, a, candles, opts, p)
	if r.UnfilledOrders != 1 || r.Allocations[0].Allocated != 0 || r.Allocations[1].StrategyID != b.ID || r.Allocations[1].Allocated != 750 {
		t.Fatalf("empty asks reserved a slot or ownership %+v", r)
	}
}

func TestReplayScaleInRechecksPriceAndCaps(t *testing.T) {
	d := semanticsStrategy()
	d.Position.AllowPyramid = true
	d.Position.ScaleIn = []ScaleIn{{AtPct: 5, Fraction: 1}}
	d.Position.Sizing.Value = 400
	for _, mode := range []string{"strategy", "equal", "weights"} {
		p := PortfolioOptions{Allocation: mode}
		if mode == "weights" {
			p.Weights = map[string]float64{"A": 1}
		}
		bars := portfolioBars(100, 110, 100, 100)
		bars[2].Open = 90
		candles := map[string][]model.Candle{"A": bars}
		opts := BacktestOptions{Capital: 1000, FeeRate: -1}
		r := portfolioRun(t, d, candles, opts, p)
		if len(r.Allocations) != 2 || r.Allocations[0].Allocated != 200 || r.Allocations[1].Allocated != 0 || !strings.Contains(r.Allocations[1].Reason, "门槛") {
			t.Fatalf("added after gap %+v", r)
		}
		bars[2].Open = 110
		opts.Execution = &ReplayExecution{OrderBooks: []BookSnapshot{
			{Symbol: "A", TimeMS: fillAt, Asks: []BookLevel{{100, 20}}},
			{Symbol: "A", TimeMS: fillAt + 60000, Asks: []BookLevel{{104, 20}}},
		}}
		r = portfolioRun(t, d, candles, opts, p)
		if len(r.Allocations) != 2 || r.Allocations[1].Allocated != 0 || !strings.Contains(r.Allocations[1].Reason, "均价") {
			t.Fatalf("added at unprofitable book price %+v", r)
		}
		opts.Execution = nil
		p.MaxPositionPct = 30
		r = portfolioRun(t, d, candles, opts, p)
		if r.Allocations[0].Allocated != 150 || r.Allocations[1].Allocated != 150 {
			t.Fatalf("ignored split cap %+v", r)
		}
	}
}

func TestReplayExecutionRiskCapUsesOriginalATR(t *testing.T) {
	d := semanticsStrategy()
	d.EntryRules[0].WhenExpr = "idx==14"
	d.Position.Sizing = Sizing{Mode: "riskPct", Value: 1, RiskBufferPct: .5}
	d.Exits.StopLoss = &PriceRule{Mode: "atr", Value: 1}
	bars := make([]model.Candle, 18)
	for i := range bars {
		bars[i] = marketBar(portfolioStart+int64(i)*60, 100)
		bars[i].High, bars[i].Low = 101, 99
	}
	// The first holding bar widens the live ATR beyond the move. Even
	// with a 75% allocation haircut, the original stop is still 2%.
	bars[15].High, bars[15].Low, bars[15].Close = 120, 80, 97
	bars[16].Open, bars[16].Low = 97, 97
	for _, mode := range []string{"strategy", "equal", "weights"} {
		p := PortfolioOptions{Allocation: mode, MaxPositionPct: 10}
		if mode == "weights" {
			p.Weights = map[string]float64{"A": 1}
		}
		r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, BacktestOptions{Capital: 1000, FeeRate: -1}, p)
		if len(r.Allocations) != 1 || r.Allocations[0].Requested != 400 || r.Allocations[0].Allocated != 100 || len(r.Trades) != 1 || r.Trades[0].ExitReason != ReasonStopLoss || r.Trades[0].ExitIndex != 16 {
			t.Fatalf("changed ATR budget %+v", r)
		}
	}
}
