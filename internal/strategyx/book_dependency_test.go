package strategyx

import (
	"testing"

	"binance-trader/internal/config"
)

func TestRealtimeBookDependency(t *testing.T) {
	activation := surgeStrategy()
	activation.Activation = &ActivationConfig{WhenExpr: "spreadPct() < 1", Permanent: true}
	right := surgeStrategy()
	right.EntryRules[0].When.Atom.Value = ValueRef{Indicator: &IndicatorRef{Indicator: "spreadPct"}}
	stages := surgeStrategy()
	stages.Variables = map[string]string{"gap": "spreadPct", "narrow": "gap < 0.5"}
	stages.EntryRules[0].Stages = []EntryStage{{WithinBars: 3, When: &Condition{Not: &Condition{Expr: "narrow"}}}}
	workflow := workflowCycle()
	workflow.Workflow.Moves[1].When.Expr = "isLong && spreadPct > 1"
	trade := eventDefinition(Trigger{Type: TriggerTrade}, `changePct("1h") >= 20 && quoteVolume24h > 1`)
	trade.Variables = map[string]string{"unused": "spreadPct"}
	trade.Description = "spreadPct 示例"
	python := Trigger{Type: TriggerExternal, Model: "alpha"}
	for _, tc := range []struct {
		name string
		def  *Strategy
		want bool
	}{
		{"builtin-left-atom", DefaultStrategy(config.Default()), true},
		{"right-atom", right, true},
		{"activation", activation, true},
		{"stages-through-variables", stages, true},
		{"workflow-close", workflow, true},
		{"rolling-trade-with-unused-spread", trade, false},
		{"external-feature-is-independent", eventDefinition(python, `feature("spreadPct") > 0`), false},
		{"external-trigger-with-real-book-filter", eventDefinition(python, `feature("score") > 0 && spreadPct <= 1`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := eventEngine(t, tc.def).NeedsRealtimeBook(); got != tc.want {
				t.Fatalf("book dependency = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRealtimeBookFrozenExit(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = nil // 已有持仓允许旧入场规则失效
	def.Exits.OnSignalExpr = "spreadPct > 1"
	compiled, err := CompileFrozen(def)
	if err != nil || compiled.FrozenWarning == "" || !NewEngine(compiled).NeedsRealtimeBook() {
		t.Fatalf("lost frozen spread exit: %v, %v", compiled, err)
	}
}
