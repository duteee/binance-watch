package strategyx

import "fmt"

// The initial risk distance travels with the original fill. A later wider
// ATR cannot undo it, including after an account switch or restart.
const RiskLimitMetric = "entryRiskLimitPct"

func (p PositionConfig) validatePlan() error {
	s := p.Sizing
	if !formulaFinite(s.Value) || !formulaFinite(s.RiskBufferPct) || s.RiskBufferPct < 0 ||
		s.RiskBufferPct >= 100 || s.RiskBufferPct > 0 && s.Mode != "riskPct" {
		return fmt.Errorf("position.sizing.riskBufferPct 仅适用于以损定仓，须在 0（含）到 100（不含）之间")
	}
	if p.AllowPyramid != (len(p.ScaleIn) > 0) || len(p.ScaleIn) > 8 {
		return fmt.Errorf("position.allowPyramid 启用分批加仓时须填写 1 至 8 个 position.scaleIn 档位，关闭时请移除档位")
	}
	if p.AllowPyramid && s.Mode == "" {
		return fmt.Errorf("position.sizing 分批加仓需要明确指定总仓位")
	}
	last := 0.
	for i, step := range p.ScaleIn {
		if !formulaFinite(step.AtPct) || step.AtPct <= last || !formulaFinite(step.Fraction) || step.Fraction <= 0 || step.Fraction > 1 {
			return fmt.Errorf("position.scaleIn[%d] 浮盈阈值须从正数开始递增，每档比例须大于 0 且不超过首笔的 100%%", i)
		}
		last = step.AtPct
	}
	return nil
}

// Split the existing total allocation. Enabling pyramiding does not raise it.
func (p PositionConfig) FirstNotional(total float64) float64 {
	multiple := 1.
	for _, step := range p.ScaleIn {
		multiple += step.Fraction
	}
	return total / multiple
}

func (p PositionConfig) nextAddition(pos *PosState, idx int, ts int64, price float64) []Event {
	i := pos.ScaleInCount
	if !p.AllowPyramid || pos.Reduced || i >= len(p.ScaleIn) || len(pos.ScaleOutFilled) != 0 || len(pos.ScaleOutDone) != 0 {
		return nil
	}
	step := p.ScaleIn[i]
	if !GainReached(pos.Side, pos.EntryPrice, price, step.AtPct) {
		return nil
	}
	return []Event{{Kind: "add", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonScaleIn, Index: idx, Time: ts,
		Price: price, ScaleInIdx: i, AtPct: step.AtPct, Fraction: step.Fraction,
		Detail: fmt.Sprintf("第 %d 档加仓%s，浮盈达到 %g%%，加首笔的 %g%%", i+1, SideZh(pos.Side), step.AtPct, step.Fraction*100)}}
}

func (pos *PosState) ConfirmScaleIn(index int) {
	if index >= 0 && index < 8 {
		pos.ScaleInCount = max(pos.ScaleInCount, index+1)
	}
}

// A request may be clipped at execution. Keep the original risk distance
// and only reduce subsequent orders if spendable equity has fallen.
func (p PositionConfig) AdditionNotional(index int, initial, equity, limitPct, filled float64) float64 {
	if !p.AllowPyramid || index < 0 || index >= len(p.ScaleIn) || initial <= 0 || equity <= 0 ||
		!formulaFinite(initial) || !formulaFinite(equity) || !formulaFinite(filled) {
		return 0
	}
	amount := initial * p.ScaleIn[index].Fraction
	s := p.Sizing
	var cap float64
	switch s.Mode {
	case "fixedUsdt":
		cap = s.Value
	case "pctEquity":
		cap = equity * (s.Value / 100)
	case "riskPct":
		if limitPct <= 0 || !formulaFinite(limitPct) {
			return 0
		}
		cap = equity * (s.Value / (limitPct + s.RiskBufferPct))
	}
	used := initial
	for _, step := range p.ScaleIn[:index] {
		used += initial * step.Fraction
	}
	// Slippage can put a prior fill above plan. Never reuse that excess or
	// chase an unfilled remainder of a completed tier.
	return min(amount, max(0, cap-max(used, filled)))
}

func (def *Strategy) RiskLimitPct(equity, first float64) float64 {
	p := def.Position
	if p.Sizing.Mode != "riskPct" || first <= 0 || equity <= 0 ||
		(!def.Exits.Intrabar && !p.AllowPyramid && p.Sizing.RiskBufferPct == 0) {
		return 0
	}
	limit := p.FirstNotional(equity)/first*p.Sizing.Value - p.Sizing.RiskBufferPct
	if stop := def.Exits.StopLoss; stop != nil && stop.Mode == "percent" {
		limit = min(limit, stop.Value)
	}
	if limit > 0 && formulaFinite(limit) {
		return limit
	}
	return 0
}

func (pos *PosState) SetRiskLimit(def *Strategy, equity, first float64) {
	pos.RiskLimitPct = def.RiskLimitPct(equity, first)
}
