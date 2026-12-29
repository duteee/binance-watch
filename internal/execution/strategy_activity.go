package execution

import (
	"fmt"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// StrategyExitActivity identifies the rule firing, not a submission attempt.
// A frozen position can be evaluated by either runner, including retries on
// the same closed bar. Each actual order still has its own client ID.
func StrategyExitActivity(p model.Position, e strategyx.Event, failed bool) model.Activity {
	a := model.Activity{
		Kind: "strategy.exit", Universe: p.Universe, Symbol: p.Symbol, TS: time.Now(),
		StrategyID: p.StrategyID, StrategyName: p.StrategyName, RuleID: e.RuleID,
		Key:   fmt.Sprintf("%s/%d/%d/%s/%d", p.EntryClientID, p.EntryTS.UnixNano(), e.Time, e.Kind, e.ScaleOutIdx),
		Price: e.Price, Side: p.Side, Action: "CLOSE", Reason: strategyx.ExitReasonLabel(e.Reason, p.Side),
	}
	if a.RuleID == "" {
		a.RuleID = p.RuleID
	}
	if e.TimeMS > 0 {
		a.Key = fmt.Sprintf("%s/ms/%d", a.Key, e.TimeMS)
		a.TS = time.UnixMilli(e.TimeMS)
	}
	if e.Kind == "scaleOut" {
		a.Kind = "strategy.scale_out"
		a.Reason = fmt.Sprintf("第 %d 档，计划退出剩余仓位的 %g%%", e.ScaleOutIdx+1, e.Fraction*100)
	}
	if failed {
		a.Kind = "strategy.exit_failed"
		a.Reason = "请核对剩余持仓和未决委托"
	}
	return a
}
