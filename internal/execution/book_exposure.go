package execution

import "binance-trader/internal/config"

// BookExposure 只给后台订阅规划提供必要的标的，不复制持仓金额、冻结策略或账户流水。
type BookExposure struct {
	Positions []string
	Orders    []string
	Risk      []string
}

// AddPosition 始终保留持仓盘口。全局止盈止损只管理手动仓与旧无策略仓，
// 策略仓由其冻结的退出规则管理。
func (b *BookExposure) AddPosition(symbol, strategyID string, risk config.RiskConfig) {
	b.Positions = append(b.Positions, symbol)
	if strategyID == "" && (risk.TakeProfitPct > 0 || risk.StopLossPct > 0 || risk.TrailingStopPct > 0) {
		b.Risk = append(b.Risk, symbol)
	}
}

func (m *Manager) BookExposure(universe string) BookExposure {
	risk := m.cfg().Risk
	m.mu.Lock()
	defer m.mu.Unlock()
	var out BookExposure
	for sym, p := range m.positions {
		if p.Universe == "" || p.Universe == universe {
			out.AddPosition(sym, p.StrategyID, risk)
		}
	}
	for sym, o := range m.pending {
		if o.Universe == "" || o.Universe == universe {
			out.Orders = append(out.Orders, sym)
		}
	}
	return out
}
