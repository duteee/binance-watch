package strategyx

import (
	"fmt"

	"binance-trader/internal/model"
)

// RestorePosition 从原仓位恢复事实。lastClose 表示成交时最后一根已收盘 K 线。
func (s *State) RestorePosition(p model.Position, lastClose int) {
	s.ConfirmEntry(p.Side, p.RuleID, lastClose, p.EntryTS.Unix(), p.EntryPrice)
	s.Position.EntryTimeMS = p.EntryTS.UnixMilli()
	s.Position.SyncFills(p)
}

// SyncFills 同一开仓委托可能多次成交。更新均价和分批事实，保留观察进度及已收盘的峰谷。
func (pos *PosState) SyncFills(p model.Position) {
	pos.Reduced = pos.Reduced || p.Reduced
	if limit := p.EntryMetrics[RiskLimitMetric]; limit > 0 && formulaFinite(limit) {
		pos.RiskLimitPct = limit
	}
	for _, step := range p.ScaleInSteps {
		pos.ConfirmScaleIn(step - 1)
	}
	if p.EntryPrice > 0 {
		pos.EntryPrice = p.EntryPrice
	}
	pos.Peak = max(pos.Peak, pos.EntryPrice, p.HighestPrice)
	if pos.Trough <= 0 {
		pos.Trough = pos.EntryPrice
	}
	pos.Trough = min(pos.Trough, pos.EntryPrice)
	if p.LowestPrice > 0 {
		pos.Trough = min(pos.Trough, p.LowestPrice)
	}
	pos.RestoreScaleOuts(p.ScaleOutSteps)
}

// CompileFrozen 只用于管理已有持仓。旧定义可能因新增的校验无法再用于入场。
// 优先保留完整离场条件，离场公式也无效时保留仍可独立执行的价格、时间及分批规则。
// 不修改开仓时保存的策略，不借用后来版本的退出条件。
func CompileFrozen(def *Strategy) (*CompiledStrategy, error) {
	cs, err := Compile(def)
	if err == nil || def == nil {
		return cs, err
	}
	frozen := *def
	frozen.EntryRules = nil
	frozen.Activation = nil
	frozen.Workflow = nil
	// 原作用域和过滤条件仍定义离场排名的比较组，不能因无关入场规则失效而丢弃。
	if validateEligibility(def) != nil {
		frozen.Scope = Scope{}
		frozen.Filters = Filters{}
		frozen.Rankings = nil
	}
	frozen.Position = PositionConfig{}
	reason := fmt.Sprintf("持仓策略未通过当前校验，只执行冻结的离场规则 (%v)", err)
	cs, exitErr := compileStrategy(&frozen, true)
	if exitErr != nil {
		frozen.Variables = nil
		frozen.Sources, frozen.Rankings = nil, nil
		frozen.Params = nil
		frozen.Exits.OnSignal, frozen.Exits.OnSignalExpr = nil, ""
		frozen.Exits.Trigger = nil
		exits := frozen.Exits
		if exits.TakeProfit == nil && exits.StopLoss == nil && exits.Trailing == nil && (exits.TimeStop == nil || exits.TimeStop.Bars <= 0) && len(exits.ScaleOut) == 0 {
			return nil, fmt.Errorf("无法恢复有效的持仓退出规则: %w", exitErr)
		}
		cs, err = compileStrategy(&frozen, true)
		if err != nil {
			return nil, err
		}
		reason = fmt.Sprintf("冻结离场条件无效，仅保留独立的止盈止损、时间和分批规则 (%v)", exitErr)
	}
	cs.FrozenWarning = reason
	return cs, nil
}

// ConfirmScaleOut 只由已成交的回测、执行回执或账本恢复调用。档位在引擎内从零开始。
func (pos *PosState) ConfirmScaleOut(index int) {
	if index < 0 {
		return
	}
	pos.ScaleOutDone[index] = true
	pos.ScaleOutFilled[index] = true
}

// RestoreScaleOuts 账本档位与用户公式均从 1 开始。
func (pos *PosState) RestoreScaleOuts(steps []int) {
	for _, step := range steps {
		if step > 0 {
			pos.ConfirmScaleOut(step - 1)
		}
	}
}
