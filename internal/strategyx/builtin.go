package strategyx

import "binance-trader/internal/config"

// DefaultStrategyID 内置参考策略的 ID（仅首次启动策略目录为空时播种）。
const DefaultStrategyID = "default-momentum"

// DefaultStrategy 在策略目录为空时播种一份内置动量参考策略；之后完全由策略库独立管理与启停。
func DefaultStrategy(cfg config.Config) *Strategy {
	sc := cfg.Scanner
	s := cfg.Strategy
	ch1m := sc.AlertChange1mPct
	if ch1m <= 0 {
		ch1m = s.PriceChange1mPct
	}
	if ch1m <= 0 {
		ch1m = 3.0
	}
	drop5m := sc.AlertDrop5mPct
	if drop5m <= 0 {
		drop5m = s.PriceDrop5mPct
	}
	if drop5m <= 0 {
		drop5m = 4.0
	}
	volRatio := sc.AlertVolumeRatio
	if volRatio <= 0 {
		volRatio = s.VolumeSurgeRatio
	}
	if volRatio <= 0 {
		volRatio = 5.0
	}
	volWin := sc.VolumeSurgeWindowMin
	if volWin <= 0 {
		volWin = s.VolumeSurgeWindowMin
	}
	if volWin <= 0 {
		volWin = 60
	}
	spread := sc.AlertSpreadPct
	if spread <= 0 {
		spread = s.SpreadExpandPct
	}
	if spread <= 0 {
		spread = 1.5
	}
	cd := s.CooldownMin
	if cd <= 0 {
		cd = 10
	}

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
		Name:        "默认动量策略（内置参考）",
		Version:     1,
		Description: "内置动量参考策略：急涨/量价齐升/急跌/价差异动；可在策略库自由修改、停用或删除。",
		Enabled:     false,
		Timeframe:   "1m",
		Scope:       Scope{Type: "universe"},
		EntryRules: []EntryRule{
			{
				ID: "price-surge", Name: "价格急涨", Side: SideLong, Priority: 40,
				When:        gt("changePct", window(1), "", "ge", ch1m),
				CooldownMin: cd,
			},
			{
				ID: "volume-surge", Name: "量价齐升", Side: SideLong, Priority: 30,
				When: &Condition{All: []Condition{
					*gt("volumeRatio", window(float64(volWin)), "", "ge", volRatio),
					*gt("changePct", window(1), "", "gt", 0),
				}},
				CooldownMin: cd,
			},
			{
				ID: "price-crash", Name: "价格急跌", Side: SideShort, Priority: 20,
				When:        gt("changePct", window(5), "", "le", -drop5m),
				CooldownMin: cd,
			},
			{
				ID: "spread-blowout-long", Name: "盘口异动（向上）", Side: SideLong, Priority: 10,
				When: &Condition{All: []Condition{
					*gt("spreadPct", nil, "", "ge", spread),
					*gt("changePct", window(1), "", "ge", 0),
				}},
				CooldownMin: cd,
			},
			{
				ID: "spread-blowout-short", Name: "盘口异动（向下）", Side: SideShort, Priority: 9,
				When: &Condition{All: []Condition{
					*gt("spreadPct", nil, "", "ge", spread),
					*gt("changePct", window(1), "", "lt", 0),
				}},
				CooldownMin: cd,
			},
		},
		Exits: exits,
		Position: PositionConfig{
			Sizing: Sizing{Mode: "fixedUsdt", Value: cfg.Risk.MaxOrderUSDT},
		},
	}
}
