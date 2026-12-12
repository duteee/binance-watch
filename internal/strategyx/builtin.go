package strategyx

import "binance-trader/internal/config"

// DefaultStrategyID 内置兼容策略的 ID（现行全局规则迁移目标）。
const DefaultStrategyID = "default-momentum"

// DefaultStrategy 把现行全局策略配置 + 风控等价迁移为内置策略定义（行为与改造前一致）：
// 4 条规则顺序即现有优先级，退出规则取现行全局 TP/SL/移动止损，仓位取现行单笔金额。
func DefaultStrategy(cfg config.Config) *Strategy {
	s := cfg.Strategy
	gt := func(ind string, params map[string]ParamValue, out string, op string, v float64) *Condition {
		return &Condition{Atom: &Atom{
			Indicator: ind, Params: params, Output: out, Op: op,
			Value: ValueRef{Const: f64p(v)},
		}}
	}
	window := func(n float64) map[string]ParamValue {
		return map[string]ParamValue{"window": {Num: n}}
	}

	exits := ExitRules{}
	if cfg.Risk.TakeProfitPct > 0 {
		exits.TakeProfit = &PriceRule{Mode: "percent", Value: cfg.Risk.TakeProfitPct}
	}
	if cfg.Risk.StopLossPct > 0 {
		exits.StopLoss = &PriceRule{Mode: "percent", Value: cfg.Risk.StopLossPct}
	}
	if cfg.Risk.TrailingStopPct > 0 {
		exits.Trailing = &Trailing{ActivationPct: cfg.Risk.TrailingStopPct, RetracePct: cfg.Risk.TrailingStopPct}
	}

	return &Strategy{
		ID:          DefaultStrategyID,
		Name:        "默认动量策略（内置）",
		Version:     1,
		Description: "由原全局策略配置自动迁移：急涨/量价齐升/急跌/价差异动，与改造前行为一致。",
		Enabled:     s.Enabled,
		Timeframe:   "1m",
		Scope:       Scope{Type: "universe"},
		EntryRules: []EntryRule{
			{
				ID: "price-surge", Name: "价格急涨", Side: SideLong, Priority: 40,
				When:        gt("changePct", window(1), "", "ge", s.PriceChange1mPct),
				CooldownMin: s.CooldownMin,
			},
			{
				ID: "volume-surge", Name: "量价齐升", Side: SideLong, Priority: 30,
				When: &Condition{All: []Condition{
					*gt("volumeRatio", window(float64(max(s.VolumeSurgeWindowMin, 1))), "", "ge", s.VolumeSurgeRatio),
					*gt("changePct", window(1), "", "gt", 0),
				}},
				CooldownMin: s.CooldownMin,
			},
			{
				ID: "price-crash", Name: "价格急跌", Side: SideShort, Priority: 20,
				When:        gt("changePct", window(5), "", "le", -s.PriceDrop5mPct),
				CooldownMin: s.CooldownMin,
			},
			{
				ID: "spread-blowout-long", Name: "盘口异动（向上）", Side: SideLong, Priority: 10,
				When: &Condition{All: []Condition{
					*gt("spreadPct", nil, "", "ge", s.SpreadExpandPct),
					*gt("changePct", window(1), "", "ge", 0),
				}},
				CooldownMin: s.CooldownMin,
			},
			{
				ID: "spread-blowout-short", Name: "盘口异动（向下）", Side: SideShort, Priority: 9,
				When: &Condition{All: []Condition{
					*gt("spreadPct", nil, "", "ge", s.SpreadExpandPct),
					*gt("changePct", window(1), "", "lt", 0),
				}},
				CooldownMin: s.CooldownMin,
			},
		},
		Exits: exits,
		Position: PositionConfig{
			Sizing: Sizing{Mode: "fixedUsdt", Value: cfg.Risk.MaxOrderUSDT},
		},
	}
}
