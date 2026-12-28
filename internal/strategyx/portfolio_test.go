package strategyx

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

const portfolioStart = int64(1700002800)

func portfolioBars(prices ...float64) []model.Candle {
	out := make([]model.Candle, len(prices))
	for i, p := range prices {
		out[i] = marketBar(portfolioStart+int64(i)*60, p)
	}
	return out
}

func nearPortfolio(t *testing.T, name string, got, want float64) {
	t.Helper()
	if !formulaFinite(got) || math.Abs(got-want) > 1e-8*max(1., math.Abs(want)) {
		t.Fatalf("%s got %.12f want %.12f", name, got, want)
	}
}

func portfolioRun(t *testing.T, d *Strategy, candles map[string][]model.Candle, opts BacktestOptions, p PortfolioOptions) *PortfolioResult {
	t.Helper()
	r, err := RunPortfolioBacktest(t.Context(), compileSemantics(t, d), candles, opts, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	var total, fees float64
	var closed int
	for _, c := range r.Contributions {
		total += c.PnL
		fees += c.Fees
		closed += c.TradeCount
	}
	nearPortfolio(t, "cash + net returns", r.FinalEquity, r.InitialCapital+total)
	nearPortfolio(t, "total PnL", r.Metrics.TotalPnL, total)
	nearPortfolio(t, "fees", r.TotalFees, fees)
	nearPortfolio(t, "last equity", r.EquityCurve[len(r.EquityCurve)-1].Equity, r.FinalEquity)
	if closed != len(r.Trades) || r.Metrics.TradeCount != closed || len(r.EquityCurve) != r.Bars {
		t.Fatalf("bad counts %+v", r)
	}
	if r.UnclosedPositions == 0 {
		var realized, paid float64
		for _, tr := range r.Trades {
			realized += tr.PnL
			paid += tr.Fees
		}
		nearPortfolio(t, "realized PnL", realized, total)
		nearPortfolio(t, "paid fees", paid, fees)
	}
	return r
}

func TestPortfolioSimultaneousOrdersAndFees(t *testing.T) {
	d := semanticsStrategy()
	bars := map[string][]model.Candle{"C": portfolioBars(100, 100, 90), "B": portfolioBars(100, 100, 110), "A": portfolioBars(100, 100, 110)}
	opts := BacktestOptions{Capital: 1000, FeeRate: .01, SlippageBps: 100}
	p := PortfolioOptions{Symbols: []string{"c", "B", "a"}, Allocation: "strategy", MaxPositions: 2, ReservePct: 10}
	r := portfolioRun(t, d, bars, opts, p)
	slices.Reverse(p.Symbols)
	reordered := portfolioRun(t, d, bars, opts, p)
	if !reflect.DeepEqual(r, reordered) {
		t.Fatal("input order affected results")
	}
	if r.PeakPositions != 2 || len(r.Trades) != 2 || len(r.Allocations) != 3 || r.Contributions[2].Skipped != 1 {
		t.Fatalf("bad selection %+v", r)
	}
	for i, sym := range []string{"A", "B"} {
		a := r.Allocations[i]
		if a.Symbol != sym || a.Time != portfolioStart+60 || !strings.Contains(a.Reason, "比例") {
			t.Fatal(a)
		}
		nearPortfolio(t, "pro-rata", a.Allocated, 450/1.01)
		nearPortfolio(t, "fill slippage", r.Trades[i].EntryPrice, 101)
	}
	nearPortfolio(t, "reserved", r.EquityCurve[1].Cash, 100)
	nearPortfolio(t, "invested", r.EquityCurve[1].Invested, 900/1.01)
	nearPortfolio(t, "final", r.FinalEquity, 100+900/1.01/101*110*.99)
	if r.Allocations[2].Allocated != 0 || !strings.Contains(r.Allocations[2].Reason, "持仓数") {
		t.Fatal(r.Allocations)
	}
}

func TestPortfolioReusesSameOpenProceedsAndHonorsPriority(t *testing.T) {
	d := semanticsStrategy()
	d.EntryRules = []EntryRule{
		{ID: "normal", Priority: 1, Side: SideLong, WhenExpr: "close > 100"},
		{ID: "priority", Priority: 50, Side: SideLong, WhenExpr: "close > 110"},
	}
	d.Exits.OnSignalExpr = "close < 95"
	bars := map[string][]model.Candle{
		"A": portfolioBars(105, 105, 100), "B": portfolioBars(115, 90, 200), "C": portfolioBars(100, 120, 110),
	}
	bars["B"][2].Open = 110
	r := portfolioRun(t, d, bars, BacktestOptions{Capital: 1000, FeeRate: -1}, PortfolioOptions{MaxPositions: 1})
	if len(r.Trades) != 2 || r.Trades[0].Symbol != "B" || r.Trades[1].Symbol != "C" || r.Trades[0].ExitTime != r.Trades[1].EntryTime {
		t.Fatal(r.Trades)
	}
	nearPortfolio(t, "funded from exit", r.Trades[1].EntryNotional, 1100)
	nearPortfolio(t, "compound", r.FinalEquity, 1210)
	nearPortfolio(t, "peak", r.Metrics.MaxDrawdownPct, 10)
}

func TestPortfolioDynamicWeightsNoFutureDilution(t *testing.T) {
	d := semanticsStrategy()
	d.EntryRules[0].WhenExpr = "close > 100"
	bars := map[string][]model.Candle{
		"A": portfolioBars(110, 100, 100), "B": portfolioBars(100, 100, 100), "C": portfolioBars(120, 120, 100),
	}
	p := PortfolioOptions{Allocation: "weights", Weights: map[string]float64{"a": 3, "b": 1, "c": 6}, ReservePct: 10}
	history, err := NewPoolHistory([]PoolSnapshot{
		{At: portfolioStart + 120, Symbols: []string{"C", "B"}, Excluded: []string{"A"}},
		{At: portfolioStart, Symbols: []string{"B", "A"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, Market: &MarketData{History: history, Universe: []string{"C"}}}
	r := portfolioRun(t, d, bars, opts, p)
	if len(r.Allocations) != 2 || r.Allocations[0].Symbol != "A" || r.Allocations[1].Symbol != "C" || r.PeakPositions != 2 {
		t.Fatal(r.Allocations)
	}
	nearPortfolio(t, "pre-join weight", r.Allocations[0].Allocated, 675)
	nearPortfolio(t, "new member", r.Allocations[1].Requested, 900*6./7)
	nearPortfolio(t, "old holding occupies funds", r.Allocations[1].Allocated, 225)
	p.MaxPositionPct = 20
	r = portfolioRun(t, d, bars, opts, p)
	for _, a := range r.Allocations {
		nearPortfolio(t, "position limit", a.Allocated, 200)
	}
	p = PortfolioOptions{}
	r = portfolioRun(t, d, bars, opts, p)
	nearPortfolio(t, "equal split across active members only", r.Allocations[0].Allocated, 500)
}

func TestPortfolioShortScaleOutReverseAndSingleParity(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.EntryRules = []EntryRule{
		{ID: "short", Side: SideShort, WhenExpr: "idx == 0"},
		{ID: "long", Side: SideLong, WhenExpr: "idx == 2"},
	}
	d.Exits.ScaleOut = []ScaleOut{{AtPct: 3, Fraction: .5}}
	bars := portfolioBars(100, 95, 98, 100, 100)
	bars[2].Open = 94
	bars[3].Open = 98
	opts := BacktestOptions{Capital: 10000, FeeRate: .001, SlippageBps: 10}
	r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
	single := RunBacktest(compileSemantics(t, d), "A", bars, opts)
	if len(r.Trades) != 3 || len(single.Trades) != 3 || r.Trades[0].ExitReason != ReasonScaleOut || r.Trades[1].ExitReason != ReasonReverse || r.Trades[2].Side != SideLong {
		t.Fatal(r.Trades, single.Trades)
	}
	for i, tr := range r.Trades {
		if !reflect.DeepEqual(tr.Trade, single.Trades[i]) {
			t.Fatalf("leg %d mismatch: %+v %+v", i, tr, single.Trades[i])
		}
	}
	for i, e := range single.EquityCurve {
		nearPortfolio(t, "equity parity", r.EquityCurve[i].Equity, e.Equity)
	}
	nearPortfolio(t, "first short", r.Trades[0].EntryPrice, 99.9)
	nearPortfolio(t, "close short", r.Trades[0].ExitPrice, 94*1.001)
}

func TestPortfolioHolesNeverCreateEntriesOrSyntheticCloses(t *testing.T) {
	d := semanticsStrategy()
	// 只在缺口前发出一次信号，不能让新连续段的 idx == 0 再次触发。
	d.EntryRules[0].WhenExpr = "close > 105"
	d.Exits.StopLoss = &PriceRule{Mode: "percent", Value: 5}
	opts := BacktestOptions{Capital: 1000, FeeRate: -1}
	bars := map[string][]model.Candle{
		"A": portfolioBars(110, 91, 102, 100),
		"B": portfolioBars(110, 100, 100, 100),
	}
	bars["A"][3].Open = 89
	bars["A"] = slices.Delete(bars["A"], 2, 3)
	bars["B"] = slices.Delete(bars["B"], 1, 2)
	r := portfolioRun(t, d, bars, opts, PortfolioOptions{MaxPositions: 1})
	if len(r.Trades) != 1 || r.Trades[0].ExitReason != ReasonStopLoss || r.Trades[0].ExitPrice != 89 ||
		r.Trades[0].ExitIndex != 3 || r.Contributions[1].Skipped != 1 {
		t.Fatalf("gap crossed: %+v", r)
	}
	nearPortfolio(t, "unpriced holding", r.EquityCurve[2].Equity, 910)
	opts.FeeRate = .001
	delete(bars, "B")
	bars["A"] = bars["A"][:2]
	opts.EndTime = portfolioStart + 180
	r = portfolioRun(t, d, bars, opts, PortfolioOptions{})
	if r.UnclosedPositions != 1 || !r.OpenAtEnd || len(r.Trades) != 0 || r.EquityCurve[3].Positions != 1 || r.EquityCurve[3].Cash > 1e-8 {
		t.Fatal(r)
	}
	nearPortfolio(t, "stale marked not sold", r.FinalEquity, 1000/1.001*.91)
	nearPortfolio(t, "net open", r.Contributions[0].Unrealized, r.FinalEquity-1000)
}

func TestPortfolioUnknownMembershipClearsStagesKeepsExit(t *testing.T) {
	d := semanticsStrategy()
	d.EntryRules[0].WhenExpr = "close > 105"
	d.EntryRules[0].ConfirmExpr = "close > 102"
	d.EntryRules[0].ConfirmWithinBars = 3
	d.Exits.OnSignalExpr = "close < 92"
	at := portfolioStart
	history, err := NewPoolHistory([]PoolSnapshot{
		{At: at + 60, Until: at + 240, Symbols: []string{"A", "B"}},
		{At: at + 300, Symbols: []string{"B"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bars := map[string][]model.Candle{"A": portfolioBars(106, 103, 100, 90, 100, 100), "B": portfolioBars(100, 100, 106, 100, 103, 100)}
	opts := BacktestOptions{Market: &MarketData{History: history}}
	r := portfolioRun(t, d, bars, opts, PortfolioOptions{})
	if len(r.Trades) != 1 || r.Trades[0].Symbol != "A" || r.Trades[0].ExitReason != ReasonSignalExit || r.Trades[0].ExitIndex != 4 || r.UnknownBars != 1 || len(r.Membership) != 3 {
		t.Fatalf("lost exit or crossed gap %+v", r)
	}
	single := RunBacktest(compileSemantics(t, d), "B", bars["B"], opts)
	if len(single.Trades) != 0 || single.UnknownBars != 1 || !reflect.DeepEqual(single.Membership, r.Membership) {
		t.Fatal("single-target pool replay mismatch")
	}
}

func TestPortfolioValidationAndCancellation(t *testing.T) {
	for _, p := range []PortfolioOptions{
		{Symbols: []string{"A", "a"}}, {Symbols: []string{"A"}, Allocation: "lottery"},
		{Symbols: []string{"A"}, Allocation: "weights", Weights: map[string]float64{"B": 1}},
		{Symbols: []string{"A"}, Allocation: "weights", Weights: map[string]float64{"A": math.NaN()}},
		{Symbols: []string{"A"}, Allocation: "weights", Weights: map[string]float64{"A": 0}},
		{Symbols: []string{"A"}, ReservePct: 100}, {Symbols: []string{"A"}, MaxPositions: -1}, {Symbols: []string{"A"}, MaxPositionPct: 101},
	} {
		if ValidatePortfolio(p) == nil {
			t.Fatalf("accepted %+v", p)
		}
	}
	cs := compileSemantics(t, semanticsStrategy())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := RunPortfolioBacktest(ctx, cs, nil, BacktestOptions{}, PortfolioOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := RunPortfolioBacktest(t.Context(), cs, map[string][]model.Candle{"A": portfolioBars(100, 100)}, BacktestOptions{Capital: math.Inf(1)}, PortfolioOptions{}); err == nil {
		t.Fatal("non-finite capital accepted")
	}
	if err := json.Unmarshal([]byte(`{"alocation":"weights"}`), &PortfolioOptions{}); err == nil {
		t.Fatal("unknown allocation key silently ignored")
	}
}
