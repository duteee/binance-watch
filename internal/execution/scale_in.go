package execution

import (
	"encoding/json"
	"errors"
	"math"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// CheckScaleIn runs under the account lock, using the frozen plan and the
// executable notional. A new signal cannot replace the original risk budget.
func CheckScaleIn(s model.Signal, p *model.Position, amount, equity, mark, filled float64) error {
	if !s.MatchesScaleIn(p, false) || !positive(p.InitialQty) || !positive(p.InitialPrice) ||
		!positive(p.EntryPrice) || p.Qty < p.InitialQty {
		return errors.New("加仓目标已变化、已减仓或档位不符")
	}
	if s.Side == "SHORT" && (s.Universe == "margin" || s.Universe == "options") {
		return errors.New("杠杆借币和期权卖方不支持加仓")
	}
	var def strategyx.FrozenPolicy
	if json.Unmarshal(p.ExitPolicy, &def) != nil || !def.Enabled || def.ID != s.StrategyID ||
		def.Version != s.StrategyVersion || def.SwitchRevision != s.SwitchRevision ||
		!def.Position.AllowPyramid || len(def.Position.ScaleIn) > 8 || len(def.Position.ScaleIn) < s.AddStep {
		return errors.New("原仓策略未授权此档加仓")
	}
	step := def.Position.ScaleIn[s.AddStep-1]
	// A close signal can age while the venue is returning balances. Use
	// the less favorable of that close and the current executable exit.
	if !positive(step.AtPct) || !strategyx.GainReached(s.Side, p.EntryPrice, s.Price, step.AtPct) ||
		!strategyx.GainReached(s.Side, p.EntryPrice, mark, step.AtPct) {
		return errors.New("未达到原仓加仓浮盈阈值")
	}
	limit := def.Position.AdditionNotional(s.AddStep-1, p.InitialNotional, equity, p.EntryMetrics[strategyx.RiskLimitMetric], filled)
	if !positive(filled) || !positive(amount) || !positive(limit) || step.Fraction > 1 || amount > math.Nextafter(limit, math.Inf(1)) {
		return errors.New("加仓超出原仓风险预算")
	}
	return nil
}
