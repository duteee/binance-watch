package strategyx

import (
	"math"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

const startEpoch int64 = 1704067200

func TestReportGapBeyondRiskBudget(t *testing.T) {
	d := semanticsStrategy()
	d.Position.Sizing = Sizing{Mode: "riskPct", Value: 1}
	d.Exits.StopLoss = &PriceRule{Mode: "percent", Value: 2}
	bars := portfolioBars(100, 100, 97, 90)
	bars[3].Open = 90
	opts := BacktestOptions{Capital: 1000, FeeRate: -1}
	cs := compileSemantics(t, d)
	single := RunBacktest(cs, "A", bars, opts)
	portfolio := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
	for _, warnings := range [][]string{single.Warnings, portfolio.Warnings} {
		if !strings.Contains(strings.Join(warnings, ""), "预算的 5.00 倍") {
			t.Fatalf("expected 50 loss on 10 budget: %v", warnings)
		}
	}
	equal := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "equal"})
	if notes := strings.Join(equal.Warnings, ""); !strings.Contains(notes, "覆盖策略") || strings.Contains(notes, "预算的 5.00 倍") {
		t.Fatal(notes)
	}
	var risk riskBudgetReport
	fill := newBacktestFill(Event{}, 0, 500, 100, 0)
	fill.setRiskBudget(d.Position.Sizing, 1000)
	pos := &PosState{Side: SideLong, EntryPrice: 100}
	for _, price := range []float64{110, 87} {
		fill.close(pos, 1, 1, price, .5, 0, ReasonScaleOut, "")
		risk.observe(fill)
	}
	fill.close(pos, 2, 2, 86, 1, 0, ReasonStopLoss, "")
	risk.observe(fill)
	if risk.breaches != 0 {
		t.Fatal("profitable scale-out must offset losses in the same position", risk)
	}
}

func TestDelayedReplayFillIsDisclosed(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
	for _, delay := range []int64{5000, 5001} {
		at := startEpoch*1000 + 1
		p := &EventReplay{Mode: "events", Events: []MarketEvent{
			{Type: TriggerTrade, Symbol: "A", Price: 101, TimeMS: at},
			{Type: TriggerTrade, Symbol: "A", Price: 100, TimeMS: at + delay},
		}}
		bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+60, 100)}
		r, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{Capital: 1000, EventReplay: p})
		if err != nil || len(r.Trades) != 1 || strings.Contains(strings.Join(r.Warnings, ""), "间隔超过") != (delay > 5000) {
			t.Fatalf("unexpected delay warning at %d: %v %+v", delay, err, r)
		}
	}
}

func TestReplayOrderedExitAfterSameMillisecondFill(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price == 101")
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerTrade, Edge: "level"}, OnSignalExpr: "price < 95"}
	const at = startEpoch*1000 + 123
	p := &EventReplay{Mode: "events"}
	for j, px := range []float64{101, 100, 90, 89} {
		p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", Price: px, TimeMS: at, Sequence: int64(j + 1)})
	}
	bars := []model.Candle{marketBar(startEpoch, 110), marketBar(startEpoch+60, 110)}
	r, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{Capital: 1000, FeeRate: -1, EventReplay: p})
	if err != nil || len(r.Trades) != 1 || r.OpenAtEnd || r.Trades[0].ExitTimeMS != at || r.Trades[0].ExitPrice != 89 {
		t.Fatalf("ordered stop missed: %v %+v", err, r)
	}
	nearPortfolio(t, "loss from initial capital", r.Metrics.MaxDrawdownPct, 11)
	nearPortfolio(t, "intrabar exposure", r.Metrics.ExposurePct, 50)
}

func TestEventDrawdownIncludesObservedTroughBeforeRecovery(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price == 101")
	p := &EventReplay{Mode: "events"}
	for j, px := range []float64{101, 100, 125, 75, 110} {
		p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", Price: px, TimeMS: startEpoch*1000 + int64(j+1)})
	}
	bars := []model.Candle{marketBar(startEpoch, 110), marketBar(startEpoch+60, 110)}
	r, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{Capital: 1000, FeeRate: -1, EventReplay: p})
	if err != nil {
		t.Fatal(err)
	}
	nearPortfolio(t, "observed peak to trough", r.Metrics.MaxDrawdownPct, 40)
	nearPortfolio(t, "close-based pnl", r.Metrics.TotalReturnPct, 10)
}

func TestReplayCoincidentClosePriority(t *testing.T) {
	bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+60, 100), marketBar(startEpoch+120, 100)}
	explicit := EntryRule{ID: "explicit", Side: SideLong, Trigger: &Trigger{Type: TriggerBarClose}, WhenExpr: "true", Priority: 1}
	primary := EntryRule{ID: "implicit", Side: SideShort, WhenExpr: "true", Priority: 1}
	higher := explicit
	higher.Priority++
	for _, tc := range []struct {
		name  string
		rules []EntryRule
		want  string
	}{
		{"explicit higher", []EntryRule{primary, higher}, "explicit"},
		{"explicit first", []EntryRule{explicit, primary}, "explicit"},
		{"implicit first", []EntryRule{primary, explicit}, "implicit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Strategy{ID: "both", Name: "both", Timeframe: "1m", EntryRules: tc.rules}
			cs := compileSemantics(t, d)
			res, err := RunBacktestContext(t.Context(), cs, "BTCUSDT", bars, BacktestOptions{})
			if err != nil || len(res.Trades) != 1 || res.Trades[0].RuleID != tc.want {
				t.Fatalf("wrong winning rule: err=%v result=%+v", err, res)
			}
			st := NewState("BTCUSDT")
			in, ok := CloseInput(st.Symbol, "1m", startEpoch+60, bars)
			out := NewEngine(cs).StepWithEligibility(st, NewEvaluator(bars, nil), 0, true, in)
			if !ok || len(out) != 1 || out[0].RuleID != tc.want || len(st.RuleLastIdx) != 1 {
				t.Fatalf("unexpected signal or extra cooldown: %+v %+v", out, st.RuleLastIdx)
			}
		})
	}
}

func TestReplaySignalExitBeatsSameCloseReversal(t *testing.T) {
	d := &Strategy{ID: "both", Name: "both", Timeframe: "1m",
		Position: PositionConfig{ReverseOnOpposite: true},
		EntryRules: []EntryRule{
			{ID: "start", Side: SideLong, WhenExpr: "idx == 0"},
			{ID: "reverse", Side: SideShort, WhenExpr: "idx == 1"},
		},
		Exits: ExitRules{Trigger: &Trigger{Type: TriggerBarClose}, OnSignalExpr: "close < 100"},
	}
	bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+60, 99), marketBar(startEpoch+120, 98)}
	res, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "BTCUSDT", bars, BacktestOptions{})
	if err != nil || len(res.Trades) != 1 || res.OpenAtEnd || res.Trades[0].ExitReason != ReasonSignalExit || res.Trades[0].ExitSignalTimeMS != (startEpoch+120)*1000 {
		t.Fatalf("expected only the signal exit: err=%v result=%+v", err, res)
	}
}

func TestReplaySimultaneousShorterCloses(t *testing.T) {
	d := &Strategy{ID: "several", Name: "several", Timeframe: "1h",
		EntryRules: []EntryRule{
			{ID: "slow", Side: SideShort, Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, WhenExpr: "close == 101"},
			{ID: "fast", Side: SideLong, Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "3m"}, WhenExpr: "close == 102", Priority: 2},
		},
	}
	bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+3600, 100)}
	opts := BacktestOptions{Market: &MarketData{Series: map[SeriesKey][]model.Candle{
		{"BTCUSDT", "5m"}: {marketBar(startEpoch+600, 101)},
		{"BTCUSDT", "3m"}: {marketBar(startEpoch+720, 102)},
	}}}
	res, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "BTCUSDT", bars, opts)
	if err != nil || len(res.Trades) != 1 || res.Trades[0].RuleID != "fast" || res.Trades[0].EntrySignalTimeMS != (startEpoch+900)*1000 {
		t.Fatalf("independent closes were not combined: err=%v result=%+v", err, res)
	}
}

func eventFixture(t *testing.T) (*CompiledStrategy, []model.Candle, *EventReplay) {
	t.Helper()
	d := eventDefinition(Trigger{Type: TriggerTrade}, `changePct("1h") >= 20`)
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, OnSignalExpr: "crossDown(maS(5), maS(20))"}
	d.Position.Sizing = Sizing{Mode: "fixedUsdt", Value: 100}
	bars := make([]model.Candle, 110)
	for i := range bars {
		p := 100.
		if i == 104 {
			p = 98
		}
		bars[i] = marketBar(startEpoch+int64(i)*60, p)
		if i == 60 {
			bars[i].High = 124
		}
	}
	ticks := []MarketEvent{}
	for seq, row := range []struct {
		ms int64
		px float64
	}{{0, 100}, {3600000, 119}, {3600123, 120}, {3600135, 121}, {3600140, 124}, {3600900, 100}} {
		ticks = append(ticks, MarketEvent{Symbol: "BTCUSDT", Type: TriggerTrade, TimeMS: startEpoch*1000 + row.ms, Price: row.px, Sequence: int64(seq + 1)})
	}
	return compileSemantics(t, d), bars, &EventReplay{Mode: "events", Events: ticks}
}

func TestIntrabarReplayMatchesNextTradeAndOwnClose(t *testing.T) {
	cs, bars, replay := eventFixture(t)
	opts := BacktestOptions{Capital: 1000, EventReplay: replay}
	res, err := RunBacktestContext(t.Context(), cs, "BTCUSDT", bars, opts)
	if err != nil || len(res.Trades) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	tr := res.Trades[0]
	if tr.EntrySignalTimeMS != startEpoch*1000+3600123 || tr.EntryTimeMS != startEpoch*1000+3600135 || tr.EntryPrice != 121 || tr.ExitSignalTimeMS != (startEpoch+105*60)*1000 || tr.ExitTimeMS != tr.ExitSignalTimeMS || tr.ExitPrice != 100 || tr.ExitReason != ReasonSignalExit || tr.PnL >= 0 {
		t.Fatalf("expected crossing -> next trade -> losing close after 5m cross: %+v", tr)
	}
	if res.Markers[0].Index != 60 || res.Markers[1].Index != 105 {
		t.Fatal(res.Markers)
	}
	// A genuine revers(al) inside a minute never appears in close-only mode.
	opts.EventReplay = &EventReplay{Mode: "sampled"}
	approx, err := RunBacktestContext(t.Context(), cs, "BTCUSDT", bars, opts)
	if err != nil || len(approx.Trades) != 0 || !strings.Contains(strings.Join(approx.Warnings, ""), "分钟近似") {
		t.Fatalf("sampled %v %+v", err, approx)
	}
	cs.Def.Exits.Trigger.ProfitOnly = true
	opts.EventReplay = replay
	gated, err := RunBacktestContext(t.Context(), compileSemantics(t, cs.Def), "BTCUSDT", bars, opts)
	if err != nil || len(gated.Trades) != 1 || gated.Trades[0].ExitReason != ReasonEndOfData || !gated.OpenAtEnd {
		t.Fatalf("profit gate: %v %+v", err, gated)
	}
}

func TestEventReplayRejectsUnprovenInputs(t *testing.T) {
	cs, bars, p := eventFixture(t)
	for _, option := range []*EventReplay{nil, {Mode: "events"}, {Mode: "events", Events: []MarketEvent{p.Events[1], p.Events[0]}}, {Mode: "events", Events: []MarketEvent{p.Events[0], p.Events[0]}}, {Mode: "sampled", Events: p.Events}, {Mode: "events", Events: []MarketEvent{{Symbol: "OTHER", Type: TriggerTrade, TimeMS: startEpoch * 1000, Price: 50}}}} {
		if _, err := RunBacktestContext(t.Context(), cs, "BTCUSDT", bars, BacktestOptions{EventReplay: option}); err == nil {
			t.Fatalf("accepted %+v", option)
		}
	}
}

func TestEventPortfolioSharedCashAndModel(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerExternal, Model: "momentum"}, `feature("score") > 0.75`)
	d.Position.Sizing = Sizing{Mode: "fixedUsdt", Value: 700}
	cs := compileSemantics(t, d)
	_, bars, _ := eventFixture(t)
	replay := &EventReplay{Mode: "events"}
	for _, sym := range []string{"BTCUSDT", "ETHUSDT"} {
		replay.Events = append(replay.Events, MarketEvent{Type: TriggerExternal, TimeMS: startEpoch*1000 + 232, Symbol: sym, Price: 900, Model: "momentum", Features: map[string]float64{"score": .8}})
	}
	r, err := RunPortfolioBacktest(t.Context(), cs, map[string][]model.Candle{"BTCUSDT": bars, "ETHUSDT": bars}, BacktestOptions{Capital: 1000, EventReplay: replay}, PortfolioOptions{Allocation: "strategy"})
	if err != nil || len(r.Trades) != 2 || r.PeakPositions != 2 {
		t.Fatalf("%v %+v", err, r)
	}
	for _, tr := range r.Trades {
		if tr.EntryNotional > 500 || tr.EntryPrice != 100 || tr.EntryTime != startEpoch+60 || tr.EntrySignalTimeMS != startEpoch*1000+232 {
			t.Fatal(tr)
		}
	}
}

func TestEventReplayBatchesSimultaneousTrades(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
	d.Position.Sizing = Sizing{Mode: "fixedUsdt", Value: 800}
	cs := compileSemantics(t, d)
	_, bars, _ := eventFixture(t)
	const at = startEpoch*1000 + 3750
	for _, order := range [][]string{{"ETHUSDT", "BTCUSDT"}, {"BTCUSDT", "ETHUSDT"}} {
		p := &EventReplay{Mode: "events"}
		for _, sym := range order {
			for seq, px := range []float64{101, 102} {
				p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: sym, Price: px, TimeMS: at, Sequence: int64(seq + 1)})
			}
		}
		for _, allocation := range []string{"strategy", "equal"} {
			r, err := RunPortfolioBacktest(t.Context(), cs, map[string][]model.Candle{"BTCUSDT": bars, "ETHUSDT": bars}, BacktestOptions{Capital: 1000, FeeRate: -1, EventReplay: p}, PortfolioOptions{Allocation: allocation})
			if err != nil || len(r.Trades) != 2 || r.PeakPositions != 2 {
				t.Fatalf("%v %+v", err, r)
			}
			for _, tr := range r.Trades {
				if math.Abs(tr.EntryNotional-500) > 1e-9 || tr.EntryPrice != 102 || tr.EntryTimeMS != at || tr.EntrySignalTimeMS != at {
					t.Fatalf("%s order=%v %+v", allocation, order, tr)
				}
			}
		}
	}
}

func TestIntrabarEntryKeepsSignalWeightAndPrimaryExitClock(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
	d.Exits = ExitRules{OnSignalExpr: "close == 100"}
	cs := compileSemantics(t, d)
	_, bars, _ := eventFixture(t)
	h := testPool(t, PoolSnapshot{At: startEpoch, Symbols: []string{"A"}}, PoolSnapshot{At: startEpoch + 4, Symbols: []string{"A", "B"}})
	events := &EventReplay{Mode: "events", Events: []MarketEvent{{Type: TriggerTrade, Symbol: "A", Price: 101, TimeMS: startEpoch*1000 + 500}}}
	opts := BacktestOptions{Capital: 1000, FeeRate: -1, Market: &MarketData{History: h}, EventReplay: events}
	r, err := RunPortfolioBacktest(t.Context(), cs, map[string][]model.Candle{"A": bars, "B": bars}, opts, PortfolioOptions{Allocation: "equal"})
	if err != nil || len(r.Trades) != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	tr := r.Trades[0]
	if tr.EntryNotional != 1000 || tr.EntryTime != startEpoch+60 || tr.ExitSignalTimeMS != (startEpoch+120)*1000 || tr.ExitTimeMS != tr.ExitSignalTimeMS {
		t.Fatal(tr)
	}
}

func TestSingleReplayShowsActivationAndArmedStagesBeforeFills(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
	d.Activation = &ActivationConfig{WhenExpr: "idx == 0", HoldBars: 4, EntrySide: ActivationEntryNone}
	d.EntryRules[0].ConfirmExpr = "price >= 102"
	d.EntryRules[0].ConfirmWithinBars = 2
	cs := compileSemantics(t, d)
	_, bars, _ := eventFixture(t)
	p := &EventReplay{Mode: "events"}
	for i, stamp := range []int64{61000, 61500, 120123, 120333} {
		p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", TimeMS: startEpoch*1000 + stamp, Price: 101 + float64(i)})
	}
	r, err := RunBacktestContext(t.Context(), cs, "A", bars[:8], BacktestOptions{Capital: 1000, EventReplay: p})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Activations) != 1 || r.Activations[0].TradesDuring != 1 || len(r.Trades) != 1 || len(r.Markers) != 4 {
		t.Fatal(r.Activations, r.Markers, r.Trades)
	}
	for j, kind := range []string{"activated", "armed", "entryLong", "exitLong"} {
		if r.Markers[j].Kind != kind || r.Markers[j].Index != []int{0, 1, 2, 7}[j] {
			t.Fatal(r.Markers)
		}
	}
}
