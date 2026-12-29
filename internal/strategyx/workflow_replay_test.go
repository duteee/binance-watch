package strategyx

import (
	"reflect"
	"testing"

	"binance-trader/internal/model"
)

func TestWorkflowSampledCloseIsOneDecision(t *testing.T) {
	bars := portfolioBars(100, 100, 100, 100)
	for i := range bars {
		bars[i].Vol = 5
	}
	opts := BacktestOptions{EventReplay: &EventReplay{Mode: "sampled"}}
	for _, trigger := range []Trigger{{Type: TriggerTrade, Edge: "level"}, {Type: TriggerTimer, EverySec: 60}} {
		t.Run(trigger.Type, func(t *testing.T) {
			d := workflowCycle()
			d.EntryRules[0].Trigger = &trigger
			d.EntryRules[0].Priority = 10
			d.EntryRules[0].WhenExpr = "price == 100"
			if trigger.Type == TriggerTrade {
				d.EntryRules[0].WhenExpr += " && eventValue == 5"
			}
			d.EntryRules = append(d.EntryRules, EntryRule{ID: "lower", Side: SideShort, WhenExpr: "true"})
			d.Workflow.Routes = append(d.Workflow.Routes, WorkflowRoute{RuleID: "lower", From: []string{"准备"}, To: "持有"})
			res, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, opts)
			if err != nil {
				t.Fatal(err)
			}
			trace := res.WorkflowTrace
			if len(trace) != 2 || trace[0].Action != "move" || trace[0].TimeMS != bars[1].TS*1000 ||
				trace[1].Action != "entry" || trace[1].TimeMS != bars[2].TS*1000 || trace[1].RuleID != "first" {
				t.Fatalf("move and entry must use different closes and respect priority: %+v", trace)
			}
			p := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
			if !reflect.DeepEqual(trace, p.WorkflowTrace) {
				t.Fatalf("portfolio trace drift: %+v", p.WorkflowTrace)
			}
		})
	}
}

func TestWorkflowMissingPriorityCloseBlocksNewExposureOnly(t *testing.T) {
	bars := portfolioBars(100, 100, 100)
	// First 1m close coincides with a 5m clock. This range has no
	// complete 5m bar, so a lower priority direction cannot win by default.
	for i := range bars {
		bars[i].TS -= 60
	}
	d := semanticsStrategy()
	d.Workflow = &Workflow{Initial: "ready", States: []string{"ready", "done"},
		Routes: []WorkflowRoute{
			{RuleID: "first", From: []string{"ready"}, To: "done"},
			{RuleID: "higher", From: []string{"ready"}, To: "done"},
		}}
	d.EntryRules = append(d.EntryRules, EntryRule{ID: "higher", Side: SideShort, Priority: 5,
		WhenExpr: "close > 0", Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}})
	res, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trades) != 0 {
		t.Fatalf("missing competing entry chose the wrong side: %+v", res.Trades)
	}
	// A flat account must not wait for a close only used to protect a holding.
	d.EntryRules = d.EntryRules[:1]
	d.Workflow.Routes = d.Workflow.Routes[:1]
	d.Exits.Trigger, d.Exits.OnSignalExpr = &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, "close > 0"
	res, err = RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{})
	if err != nil || len(res.Trades) != 1 {
		t.Fatalf("exit-only clock prevented initial entry: %v %+v", err, res)
	}
}

func TestWorkflowReversalMarkerRequiresBothFills(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	tick := &Trigger{Type: TriggerTrade, Edge: "level"}
	d.EntryRules = []EntryRule{
		{ID: "long", Side: SideLong, WhenExpr: "price == 100", Trigger: tick},
		{ID: "short", Side: SideShort, WhenExpr: "price < 90", Trigger: tick},
	}
	d.Workflow = &Workflow{Initial: "ready", States: []string{"ready", "long", "short"}, OnExit: "ready",
		Routes: []WorkflowRoute{
			{RuleID: "long", From: []string{"ready"}, To: "long"},
			{RuleID: "short", From: []string{"long"}, To: "short"},
		}}
	bars := portfolioBars(100, 100)
	replay := &EventReplay{Mode: "events"}
	for i, price := range []float64{100, 100, 80, 95, 100, 100} {
		replay.Events = append(replay.Events, MarketEvent{Type: TriggerTrade, TimeMS: portfolioStart*1000 + int64(i+1)*500, Symbol: "A", Price: price, Volume: 10})
	}
	// 第四笔成交量刚够平多，后续同根独立开多必须分开显示。
	opts := BacktestOptions{EventReplay: replay, Execution: &ReplayExecution{ParticipationPct: 100}, Capital: 5000, FeeRate: -1}
	res, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WorkflowTrace) != 3 || res.WorkflowTrace[1].Action != "exit" || res.WorkflowTrace[2].To != "long" ||
		len(res.Markers) != 3 || res.Markers[1].Kind != "exitLong" || res.Markers[1].Reason == ReasonReverse || res.Markers[2].Kind != "entryLong" {
		t.Fatalf("chart merged unrelated fills: %+v, trace %+v", res.Markers, res.WorkflowTrace)
	}
	replay.Events = replay.Events[:4]
	for volume, want := range map[float64]string{5: "scaleOut", 25: "reverseShort"} {
		replay.Events[3].Volume = volume
		res, err = RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, opts)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Markers) != 2 || res.Markers[1].Kind != want || (res.Markers[1].Reason == ReasonReverse) != (want == "reverseShort") {
			t.Fatalf("volume %g: wanted %s marker, got %+v", volume, want, res.Markers)
		}
	}
}

func TestWorkflowReplayOnlyUsesSelectedConfirmedBars(t *testing.T) {
	bars := portfolioBars(120, 100, 100, 100, 120, 120)
	opts := BacktestOptions{StartTime: bars[1].TS, EndTime: bars[3].TS}
	for _, trigger := range []*Trigger{nil, {Type: TriggerBarClose}} {
		d := workflowCycle()
		d.EntryRules[0].Trigger = trigger
		d.Activation = &ActivationConfig{Permanent: true, WhenExpr: "close >= 120"}
		cs := compileSemantics(t, d)
		res, err := RunBacktestContext(t.Context(), cs, "A", bars, opts)
		if err != nil {
			t.Fatal(err)
		}
		if res.Bars != 3 || res.StartTime != opts.StartTime || res.EndTime != opts.EndTime || len(res.WorkflowTrace) > 0 {
			t.Errorf("used a close outside the replay range: bars=%d trace=%+v", res.Bars, res.WorkflowTrace)
		}
		sampled := portfolioBars(120, 100, 100)
		sampled[0].FromTicks = true
		if _, err := RunBacktestContext(t.Context(), cs, "A", sampled, BacktestOptions{}); err == nil {
			t.Error("accepted a synthetic primary close for workflow activation")
		}
	}
}

func TestWorkflowFinalCloseRecordsDecisionsWithoutFills(t *testing.T) {
	for _, trigger := range []*Trigger{nil, {Type: TriggerBarClose}} {
		d := workflowCycle()
		d.EntryRules[0].Trigger = trigger
		d.Activation = &ActivationConfig{Permanent: true, WhenExpr: "close >= 120"}
		cs := compileSemantics(t, d)
		for _, prices := range [][]float64{{100, 120}, {100, 120, 120}, {100, 120, 120, 145}} {
			bars := portfolioBars(prices...)
			opts := BacktestOptions{Capital: 5000, FeeRate: -1}
			res, err := RunBacktestContext(t.Context(), cs, "A", bars, opts)
			if err != nil {
				t.Fatal(err)
			}
			p := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
			trace := res.WorkflowTrace
			if len(trace) < 2 || trace[0].Action != "activate" || trace[1].Action != "move" ||
				trace[0].TimeMS != (bars[1].TS+60)*1000 || trace[1].TimeMS != trace[0].TimeMS ||
				len(res.Activations) != 1 || !reflect.DeepEqual(trace, p.WorkflowTrace) {
				t.Fatalf("lost or repeated closing decision: single %+v, portfolio %+v", trace, p.WorkflowTrace)
			}
			if len(bars) < 4 {
				if len(trace) != 2 || len(res.Trades) != 0 || len(p.Allocations) != 0 {
					t.Fatalf("no next open, unexpected fill: %+v %+v", trace, p.Allocations)
				}
				continue
			}
			if len(trace) != 3 || trace[2].Action != "entry" || !res.OpenAtEnd || !p.OpenAtEnd ||
				len(res.Trades) != 1 || res.Trades[0].ExitReason != ReasonEndOfData ||
				len(p.Trades) != 1 || p.Trades[0].ExitReason != ReasonEndOfData {
				t.Fatalf("period-end valuation changed workflow state: %+v %+v", trace, p.Trades)
			}
		}
	}
}
