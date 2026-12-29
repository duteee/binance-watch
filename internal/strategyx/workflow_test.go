package strategyx

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func reversalExample(t *testing.T) *Strategy {
	t.Helper()
	data, err := os.ReadFile("../../docs/examples/permanent-reversal.json")
	if err != nil {
		t.Fatal(err)
	}
	var d Strategy
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	if d.Enabled {
		t.Fatal("导入示例不应启用交易")
	}
	return &d
}

// 20% 的激活线恰好金叉，随后超过 48 根才死叉。用已发布的 JSON 而非手写等价规则。
func TestWorkflowTemplateParity(t *testing.T) {
	d := reversalExample(t)
	bars := make([]model.Candle, 102)
	price := 100.0
	for i := range bars {
		open := price
		switch i {
		case 30:
			price = 120
		case 86:
			price = 109
		case 93:
			price = 126
		}
		bars[i] = model.Candle{TS: 1704067200 + int64(i)*300, Open: open, High: max(open, price), Low: min(open, price), Close: price, Vol: 100}
	}
	cs := compileSemantics(t, d)
	opts := BacktestOptions{Capital: 10000}
	bt, err := RunBacktestContext(t.Context(), cs, "BTCUSDT", bars, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(bt.Activations) != 1 || !bt.Activations[0].Permanent || bt.Activations[0].TradesDuring != 3 || len(bt.Trades) != 3 {
		t.Fatalf("unexpected activations %+v or trades %+v", bt.Activations, bt.Trades)
	}
	if len(bt.WorkflowTrace) != 6 || bt.WorkflowTrace[0].TimeMS != bars[31].TS*1000 || bt.WorkflowTrace[0].Action != "activate" || bt.WorkflowTrace[1].To != "等待死叉" || bt.WorkflowTrace[3].To != "等待金叉" || bt.WorkflowTrace[5].To != "等待死叉" {
		t.Fatalf("trace %+v", bt.WorkflowTrace)
	}
	portfolio := portfolioRun(t, d, map[string][]model.Candle{"BTCUSDT": bars}, opts, PortfolioOptions{Symbols: []string{"BTCUSDT"}, Allocation: "strategy"})
	if !reflect.DeepEqual(bt.WorkflowTrace, portfolio.WorkflowTrace) {
		t.Fatalf("portfolio trace drift %+v vs %+v", bt.WorkflowTrace, portfolio.WorkflowTrace)
	}
	// 以每次只暴露当前收盘以前数据的方式模拟实时执行，实际确认在下一根开盘。
	st := NewState("BTCUSDT")
	engine := NewEngine(cs)
	n := 0
	for i := 0; i < len(bars)-1; i++ {
		for _, e := range engine.Step(st, NewEvaluator(bars[:i+1], nil), i) {
			if e.Kind == "exit" {
				st.ConfirmExit()
				continue
			}
			if n >= len(bt.Trades) || e.Side != bt.Trades[n].Side || e.Side != portfolio.Trades[n].Side || bars[i+1].TS != bt.Trades[n].EntryTime || bars[i+1].TS != portfolio.Trades[n].EntryTime {
				t.Fatalf("live prefix %d diverged %+v", i, e)
			}
			st.ConfirmEntry(e.Side, e.RuleID, i, bars[i+1].TS, bars[i+1].Open)
			n++
		}
	}
	if n != 3 || st.workflowState() != "等待死叉" {
		t.Fatal(n, st.Memory)
	}
	// 切到显式收盘事件，验证另一条回放路径也只在实际成交时迁移。
	for i := range d.EntryRules {
		d.EntryRules[i].Trigger = &Trigger{Type: TriggerBarClose, Timeframe: "5m"}
	}
	replayed, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "BTCUSDT", bars, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(bt.WorkflowTrace, replayed.WorkflowTrace) {
		t.Fatalf("event replay drift %+v vs %+v", bt.WorkflowTrace, replayed.WorkflowTrace)
	}
}

func TestWorkflowDirectionConfirmationAndRecovery(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.Activation = &ActivationConfig{Permanent: true, FirstSide: SideShort, WhenExpr: "idx == 0"}
	d.EntryRules = []EntryRule{
		{ID: "buy", Side: SideLong, WhenExpr: "close > 100", Priority: 20},
		{ID: "sell", Side: SideShort, WhenExpr: "close < 100"},
	}
	engine := NewEngine(compileSemantics(t, d))
	st := NewState("BTCUSDT")
	ev := NewEvaluator(portfolioBars(101, 99, 101, 98, 101), nil)
	if out := engine.Step(st, ev, 0); len(out) > 0 || !st.Memory.PermanentActive {
		t.Fatal(out, st.Memory)
	}
	if out := engine.Step(st, ev, 1); len(out) != 1 || out[0].Side != SideShort {
		t.Fatal(out)
	}
	// 拒单不确认，重启仍须等空头首单。
	resumed := NewState("BTCUSDT")
	if err := resumed.RestoreMemory(st.Memory, d); err != nil {
		t.Fatal(err)
	}
	if out := engine.Step(resumed, ev, 2); len(out) != 0 || resumed.Memory.FirstFilled {
		t.Fatal(out)
	}
	if out := engine.Step(resumed, ev, 3); len(out) != 1 {
		t.Fatal(out)
	}
	resumed.ConfirmEntry(SideShort, "sell", 3, ev.Candles[4].TS, 98)
	resumed.ConfirmExit()
	resumed.RestartEntryObservation()
	resumed.RestartWindow(2)
	if out := engine.Step(resumed, ev, 4); len(out) != 1 || out[0].Side != SideLong {
		t.Fatal(out, resumed.Memory)
	}
	resumed.ResetMemory()
	if resumed.Memory != (WorkflowMemory{}) || resumed.Phase() != "IDLE" {
		t.Fatal(resumed.Memory, resumed.Phase())
	}
}

func workflowCycle() *Strategy {
	d := semanticsStrategy()
	d.Workflow = &Workflow{States: []string{"观察", "准备", "持有"}, Initial: "观察", OnExit: "观察",
		Routes: []WorkflowRoute{{RuleID: "first", From: []string{"准备"}, To: "持有"}},
		Moves: []WorkflowMove{
			{From: "观察", Action: "move", To: "准备", WhenExpr: "close > 10"},
			{From: "持有", Action: "close", When: &Condition{Expr: "isLong && pnlPct > 1"}},
		},
	}
	d.EntryRules[0].WhenExpr = "close > 10"
	return d
}

func TestWorkflowMoveAndCloseAdvanceOnceAfterFills(t *testing.T) {
	d := workflowCycle()
	engine := NewEngine(compileSemantics(t, d))
	ev := NewEvaluator(portfolioBars(20, 21, 22, 23, 25, 25, 25, 26), nil)
	st := NewState("X")
	if out := engine.StepWithEligibility(st, ev, 0, false); len(out) != 0 || st.workflowState() != "观察" {
		t.Fatal(out, st.Memory)
	}
	if out := engine.Step(st, ev, 1); len(out) != 0 || st.workflowState() != "准备" {
		t.Fatal(out, st.Memory)
	}
	if out := engine.Step(st, ev, 1); len(out) != 0 {
		t.Fatal("duplicate bar", out)
	}
	if out := engine.Step(st, ev, 2); len(out) != 1 || st.workflowState() != "准备" {
		t.Fatal(out, st.Memory)
	}
	st.ConfirmEntry(SideLong, "first", 2, ev.Candles[3].TS, 23)
	if out := engine.Step(st, ev, 3); len(out) != 0 || st.workflowState() != "持有" {
		t.Fatal(out, st.Memory)
	}
	for _, idx := range []int{4, 5} {
		out := engine.StepWithEligibility(st, ev, idx, false)
		if len(out) != 1 || out[0].Kind != "exit" || st.workflowState() != "持有" {
			t.Fatal(out, st.Memory)
		}
	}
	st.ConfirmExit()
	if st.workflowState() != "观察" {
		t.Fatal(st.Memory)
	}
	if out := engine.Step(st, ev, 6); len(out) != 0 || st.workflowState() != "准备" {
		t.Fatal(out, st.Memory)
	}
	if out := engine.Step(st, ev, 7); len(out) != 1 {
		t.Fatal(out)
	}
}

func TestWorkflowEventGateExpiryAndRoll(t *testing.T) {
	d := semanticsStrategy()
	d.Activation = &ActivationConfig{HoldBars: 1, FirstSide: SideLong, WhenExpr: "close == 100"}
	d.Position.ReverseOnOpposite = true
	tick := &Trigger{Type: TriggerTrade, Edge: "level"}
	d.EntryRules = []EntryRule{
		{ID: "sell", Side: SideShort, Trigger: tick, WhenExpr: "price < 100"},
		{ID: "buy", Side: SideLong, Trigger: tick, WhenExpr: "price >= 100"},
	}
	en := NewEngine(compileSemantics(t, d))
	ev := NewEvaluator(portfolioBars(100, 101, 104, 100), nil)
	st := NewState("X")
	trade := func(secs int64, px float64) []Event {
		return en.StepEvent(st, ev, st.LastEvalIdx, true, MarketEvent{Type: TriggerTrade, Symbol: "X", TimeMS: (portfolioStart + secs) * 1000, Price: px})
	}
	en.Step(st, ev, 0)
	if out := trade(59, 105); len(out) != 0 {
		t.Fatal("an observation from before activation opened a position", out)
	}
	if out := trade(61, 90); len(out) > 0 {
		t.Fatal(out)
	}
	if out := trade(62, 105); len(out) != 1 {
		t.Fatal(out)
	}
	st.ConfirmEntry(SideLong, "buy", 0, portfolioStart+62, 105)
	old := st.Memory
	st = NewState("X")
	if err := st.RestoreMemory(old, d); err != nil {
		t.Fatal(err)
	}
	st.ConfirmEntry(SideLong, "buy", 0, portfolioStart+62, 105)
	en.Step(st, ev, 1)
	if out := trade(121, 90); len(out) != 2 {
		t.Fatal(out)
	}
	// 未成交，保持原持仓。过期之后即使主图延迟也只允许平仓。
	if out := trade(181, 90); len(out) != 1 || out[0].Kind != "exit" {
		t.Fatal(out)
	}
	st.ConfirmExit()
	en.Step(st, ev, 2)
	en.Step(st, ev, 3)
	if out := trade(241, 90); len(out) != 0 || st.Memory.FirstFilled {
		t.Fatal(out, st.Memory)
	}
}

func TestWorkflowMarketWarningsMatchDeskPermissions(t *testing.T) {
	for market, want := range map[string]string{"spot": "现货实盘不支持开空", "margin": "全仓模式借币开空", "options": "授权期权卖方开仓"} {
		cs := compileSemantics(t, reversalExample(t))
		cs.NoteWorkflowMarket(market)
		if !strings.Contains(strings.Join(cs.Warnings, " "), want) {
			t.Fatalf("%s: %v", market, cs.Warnings)
		}
	}
}

func TestWorkflowExitRejectsDelayedSignalsAfterRecovery(t *testing.T) {
	d := workflowCycle()
	d.Workflow.OnExit = "准备"
	d.EntryRules[0].Trigger = &Trigger{Type: TriggerTrade, Edge: "level"}
	d.EntryRules[0].WhenExpr = "price > 10"
	en := NewEngine(compileSemantics(t, d))
	ev := NewEvaluator(portfolioBars(20, 20, 20), nil)
	st := NewState("X")
	st.BindWorkflow(d)
	st.ConfirmEntry(SideLong, "first", 0, portfolioStart+60, 20)
	flat := (portfolioStart+120)*1000 + 500
	st.ConfirmExitAt(flat)
	fresh := NewState("X")
	if err := fresh.RestoreMemory(st.Memory, d); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*State{st, fresh} {
		tick := MarketEvent{Type: TriggerTrade, Symbol: "X", TimeMS: flat - 1, Price: 20}
		if got := en.StepEvent(s, ev, 1, true, tick); len(got) != 0 {
			t.Fatalf("late event opened after exit: %+v", got)
		}
		tick.TimeMS = flat + 1
		if got := en.StepEvent(s, ev, 1, true, tick); len(got) != 1 || got[0].Kind != "entry" {
			t.Fatalf("new event lost after exit: %+v", got)
		}
	}
}

func TestWorkflowRestoresSignalCooldown(t *testing.T) {
	for _, mode := range []string{"primary", "event", "formula"} {
		t.Run(mode, func(t *testing.T) {
			d := semanticsStrategy()
			d.Activation = &ActivationConfig{Permanent: true, WhenExpr: "close > 0"}
			rule := &d.EntryRules[0]
			rule.WhenExpr, rule.CooldownMin = "close > 0", 2
			if mode != "primary" {
				rule.Trigger = &Trigger{Type: TriggerTrade, Edge: "level"}
				rule.WhenExpr = "price > 0"
				if mode == "formula" {
					rule.WhenExpr, rule.CooldownMin = `price > 0 && cooldown("2m")`, 0
				}
			}
			engine := NewEngine(compileSemantics(t, d))
			ev := NewEvaluator(portfolioBars(20, 20, 20, 20), nil)
			st := NewState("X")
			probe := func(i int) []Event {
				out := engine.Step(st, ev, i)
				if mode != "primary" {
					out = engine.StepEvent(st, ev, i, true, MarketEvent{Type: TriggerTrade, Symbol: "X", TimeMS: (ev.Candles[i].TS+60)*1000 + 1, Price: 20})
				}
				return out
			}
			if got := probe(0); len(got) != 1 {
				t.Fatalf("first signal %v", got)
			}
			before := st.Checkpoint("", ev.Candles[0].TS, 0)
			raw, err := json.Marshal(before)
			if err != nil {
				t.Fatal(err)
			}
			var cp MemoryCheckpoint
			if err := json.Unmarshal(raw, &cp); err != nil {
				t.Fatal(err)
			}
			st = NewState("X")
			if err := st.RestoreCheckpoint(cp, d); err != nil {
				t.Fatal(err)
			}
			if got := probe(1); len(got) != 0 {
				t.Fatalf("restart bypassed cooldown: %v", got)
			}
			if got := probe(2); len(got) != 1 || !cp.Equal(before) {
				t.Fatalf("cooldown expiry or snapshot mutation: %v %+v", got, cp)
			}
		})
	}
}

func TestWorkflowRejectAmbiguousDefinitions(t *testing.T) {
	for _, bad := range []func(*Strategy){
		func(d *Strategy) { d.Workflow.States = append(d.Workflow.States, "观察") },
		func(d *Strategy) { d.Workflow.Moves[0].WhenExpr = "isLong" },
		func(d *Strategy) { d.Workflow.Moves[0].Action = "buy" },
		func(d *Strategy) { d.Workflow.Moves[0].To = "观察" },
		func(d *Strategy) { d.Workflow.Moves[1].To = "观察" },
		func(d *Strategy) { d.Workflow.Routes[0].From = []string{"持有"} },
		func(d *Strategy) { d.Workflow.Routes[0].RuleID = "no" },
		func(d *Strategy) { d.Workflow.Routes = nil },
		func(d *Strategy) { d.Workflow.OnExit = "no" },
		func(d *Strategy) { d.Activation = &ActivationConfig{Permanent: true, HoldBars: 1, WhenExpr: "true"} },
		func(d *Strategy) {
			d.Activation = &ActivationConfig{Permanent: true, FirstSide: SideShort, WhenExpr: "true"}
		},
		func(d *Strategy) {
			d.Activation = &ActivationConfig{Permanent: true, EntrySide: SideLong, WhenExpr: "true"}
		},
	} {
		d := workflowCycle()
		bad(d)
		if _, err := Compile(d); err == nil {
			t.Fatal("invalid workflow accepted", d.Workflow, d.Activation)
		}
	}
	for _, raw := range []string{`{"activation":{"fristSide":"LONG"}}`, `{"workflow":{"moves":[{"acton":"move"}]}}`} {
		if err := json.Unmarshal([]byte(raw), &Strategy{}); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestWorkflowPartialReverseRetainsStateAndRestoresCooldown(t *testing.T) {
	d := semanticsStrategy()
	d.Position.ReverseOnOpposite = true
	d.EntryRules = append(d.EntryRules, EntryRule{ID: "sell", Side: SideShort, WhenExpr: "idx >= 1", CooldownMin: 10})
	d.Workflow = &Workflow{Initial: "初始", States: []string{"初始", "多", "空"}, OnExit: "初始",
		Routes: []WorkflowRoute{
			{RuleID: "first", From: []string{"初始"}, To: "多"},
			{RuleID: "sell", From: []string{"多"}, To: "空"},
		}}
	bars := portfolioBars(100, 100, 100, 100, 100)
	for i := range bars {
		bars[i].Vol = 100
	}
	bars[1].Vol = 2 // 原仓 10 个，第一次反手最多只能平掉 1 个
	opts := BacktestOptions{Capital: 5000, FeeRate: -1, Execution: &ReplayExecution{ParticipationPct: 50}}
	result := portfolioRun(t, d, map[string][]model.Candle{"A": bars}, opts, PortfolioOptions{Allocation: "strategy"})
	trace := result.WorkflowTrace
	if result.PartialFills != 1 || len(trace) != 3 || trace[0].To != "多" || trace[1].Action != "exit" ||
		trace[1].From != "多" || trace[1].TimeMS != bars[3].TS*1000 || trace[2].To != "空" || trace[2].TimeMS != trace[1].TimeMS {
		t.Fatalf("partial reversal transitioned early or blocked retry: %+v %+v", trace, result.Allocations)
	}
}
