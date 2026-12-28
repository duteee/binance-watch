package strategyx

import (
	"slices"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func testPool(t *testing.T, snapshots ...PoolSnapshot) *PoolHistory {
	t.Helper()
	h, err := NewPoolHistory(snapshots)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPoolHistoryIntervalsAndUnknown(t *testing.T) {
	h := testPool(t,
		PoolSnapshot{At: 300, Until: 360, Symbols: []string{"c"}},
		PoolSnapshot{At: 60, Until: 150, Symbols: []string{" b ", "a"}},
		PoolSnapshot{At: 240, Symbols: []string{}},
	)
	for _, ts := range []int64{0, 59, 150, 239, 360} {
		if row, ok := h.At(ts); ok || !row.Unknown {
			t.Fatalf("inferred membership for %d: %+v", ts, row)
		}
	}
	if r, ok := h.At(60); !ok || !slices.Equal(r.Symbols, []string{"A", "B"}) || r.contains("C") {
		t.Fatal(r)
	}
	if r, ok := h.At(240); !ok || r.Unknown || len(r.Symbols) > 0 {
		t.Fatalf("lost empty pool %+v", r)
	}
	if got := h.Symbols(150, 300); !slices.Equal(got, []string{"C"}) {
		t.Fatal(got)
	}
	rows, missing := h.Timeline(60, 360, 60)
	if len(rows) != 5 || missing != 2 || rows[0].Until != 180 || !rows[1].Unknown || rows[2].Unknown || rows[4].Until != 361 {
		t.Fatal(rows, missing)
	}
	for _, bad := range [][]PoolSnapshot{
		{{At: 60}, {At: 60}},
		{{At: 1, Until: 1}},
		{{At: 1, Symbols: []string{"a", "A"}}},
		{{At: 1, Symbols: []string{"a"}, Excluded: []string{"A"}}},
		{{At: 1, Symbols: []string{"a"}, Unknown: true}},
		{{At: 1700000000000}},
	} {
		if _, err := NewPoolHistory(bad); err == nil {
			t.Fatalf("invalid history accepted %+v", bad)
		}
	}
}

func TestPoolHistoryRankingChangesWithinSameScoreBar(t *testing.T) {
	d := semanticsStrategy()
	d.Rankings = map[string]Ranking{"leader": {Timeframe: "1h", Expr: "close"}}
	d.EntryRules[0].WhenExpr = "leader == 1"
	cs := compileSemantics(t, d)
	h := testPool(t, PoolSnapshot{At: 3600, Symbols: []string{"A", "B"}}, PoolSnapshot{At: 3660, Symbols: []string{"A"}}, PoolSnapshot{At: 3720, Unknown: true})
	m := &MarketData{History: h, Series: map[SeriesKey][]model.Candle{
		{"A", "1h"}: {marketBar(0, 10)}, {"B", "1h"}: {marketBar(0, 20)},
	}}
	ev := NewEvaluator([]model.Candle{marketBar(3540, 10), marketBar(3600, 10), marketBar(3660, 10)}, nil)
	ev.SetMarket("A", m)
	a := cs.marketSnapshot(ev, 0).Rankings[0]
	b := cs.marketSnapshot(ev, 1).Rankings[0]
	c := cs.marketSnapshot(ev, 2).Rankings[0]
	if a.ClosedAt != b.ClosedAt || len(a.Rows) != 2 || a.Rows[0].Symbol != "B" || len(b.Rows) != 1 || b.Rows[0].Symbol != "A" || c.Error == "" || len(c.Rows) != 0 {
		t.Fatal(a, b, c)
	}
}

func TestPoolHistoryReentryCannotReuseActivation(t *testing.T) {
	d := semanticsStrategy()
	d.Activation = &ActivationConfig{HoldBars: 10, WhenExpr: "idx==0", EntrySide: ActivationEntryLong}
	d.EntryRules[0].WhenExpr = "true"
	d.Exits.TimeStop = &TimeStop{Bars: 1}
	h := testPool(t, PoolSnapshot{At: portfolioStart, Symbols: []string{"A"}}, PoolSnapshot{At: portfolioStart + 120}, PoolSnapshot{At: portfolioStart + 180, Symbols: []string{"A"}})
	opts := BacktestOptions{Market: &MarketData{History: h}}
	bars := portfolioBars(100, 100, 100, 100, 100, 100)
	single := RunBacktest(compileSemantics(t, d), "A", bars, opts)
	r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
	if len(single.Trades) != 1 || len(r.Trades) != 1 || r.Trades[0].ExitIndex != 2 {
		t.Fatal(single.Trades, r.Trades)
	}
}

func TestPoolHistoryReentryCannotCompleteOutsideReversal(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.EntryRules = append(d.EntryRules, EntryRule{ID: "short", Side: SideShort, WhenExpr: "idx==1", ConfirmExpr: "idx==2", ConfirmWithinBars: 2})
	bars := portfolioBars(100, 100, 100, 100, 100, 100)
	for _, rejoin := range []bool{true, false} {
		rows := []PoolSnapshot{{At: portfolioStart, Symbols: []string{"A"}}, {At: portfolioStart + 120}}
		wantExit := 3
		if rejoin {
			rows = append(rows, PoolSnapshot{At: portfolioStart + 180, Symbols: []string{"A"}})
			wantExit = 5
		}
		opts := BacktestOptions{Market: &MarketData{History: testPool(t, rows...)}}
		r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
		if len(r.Trades) != 1 || r.Trades[0].ExitIndex != wantExit {
			t.Fatal(rejoin, r.Trades)
		}
	}
}

func TestPoolHistorySingleAndPortfolioGaps(t *testing.T) {
	d := semanticsStrategy()
	h := testPool(t, PoolSnapshot{At: portfolioStart, Until: portfolioStart + 241, Symbols: []string{"A"}})
	opts := BacktestOptions{Capital: 2000, FeeRate: 0.01, Market: &MarketData{History: h}}
	bars := portfolioBars(100, 110, 100)
	bars[1].TS += 60
	bars[2].TS += 60
	d.EntryRules[0].WhenExpr = "close > prevClose"
	a := RunBacktest(compileSemantics(t, d), "A", bars, opts)
	b := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
	if len(a.Trades) != 0 || len(b.Trades) != 0 {
		t.Fatal("lookback crossed gap", a.Trades, b.Trades)
	}
	bars = portfolioBars(100, 100, 110)
	opts.EndTime = portfolioStart + 240
	d.EntryRules[0].WhenExpr = "idx==0"
	a = RunBacktest(compileSemantics(t, d), "A", bars, opts)
	b = portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
	if a.UnclosedPositions != 1 || a.UnknownBars != 1 || len(a.Trades) > 0 || a.FinalEquity != 2090 || a.FinalEquity != b.FinalEquity || a.Metrics.TotalPnL != 90 {
		t.Fatal(a, b)
	}
}

func TestPortfolioReverseLosingSlotIsNotReportedAsFilled(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.EntryRules = []EntryRule{
		{ID: "first", Side: SideLong, WhenExpr: "close==100"},
		{ID: "flip", Side: SideShort, WhenExpr: "close==90"},
		{ID: "winner", Side: SideLong, WhenExpr: "close==110", Priority: 10},
	}
	bars := map[string][]model.Candle{"A": portfolioBars(100, 90, 90), "B": portfolioBars(80, 110, 110)}
	r := portfolioRun(t, d, bars, BacktestOptions{}, PortfolioOptions{MaxPositions: 1})
	if len(r.Trades) != 2 || r.Trades[0].ExitReason != ReasonReverse || !strings.Contains(r.Trades[0].ExitDetail, "未成交") || r.Trades[1].Symbol != "B" || r.Contributions[0].Skipped != 1 {
		t.Fatal(r.Trades, r.Allocations)
	}
}

func TestPoolHistoryElapsedBarsAcrossMissingOpen(t *testing.T) {
	d := semanticsStrategy()
	d.Exits.TimeStop = &TimeStop{Bars: 1}
	bars := portfolioBars(100, 100, 101)
	bars[2].TS += 120
	opts := BacktestOptions{Market: &MarketData{History: testPool(t, PoolSnapshot{At: portfolioStart, Symbols: []string{"A"}})}}
	single := RunBacktest(compileSemantics(t, d), "A", bars, opts)
	r := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{})
	if len(r.Trades) != 1 || len(single.Trades) != 1 || single.Trades[0].BarsHeld != 3 || r.Trades[0].BarsHeld != 3 ||
		single.Trades[0].ExitIndex != 2 || r.Trades[0].ExitIndex != 4 || single.Trades[0].ExitTime != r.Trades[0].ExitTime {
		t.Fatalf("elapsed vs chart indices: %+v %+v", single.Trades, r.Trades)
	}
}
