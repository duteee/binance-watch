package trading

import "binance-trader/internal/execution"

// BookExposure 在同一个账本快照内读取持仓与委托，避免成交时两边都漏掉。
// 委托准入、条件单与持仓保护仍由交易台独立查询深度，不依赖订阅刷新。
func (d *Desk) BookExposure(universe string) execution.BookExposure {
	risk := d.cfg().Risk
	d.mu.Lock()
	defer d.mu.Unlock()
	var out execution.BookExposure
	for _, h := range d.s.Open {
		p := &h.Position
		if p.Universe == universe {
			out.AddPosition(p.Symbol, p.StrategyID, risk)
		}
	}
	for _, o := range d.s.Pending {
		t := o.Ticket
		if t.Universe == universe {
			out.Orders = append(out.Orders, t.Symbol)
			if t.conditional() || t.Action == "OPEN" && risk.MaxSpreadPct > 0 {
				out.Risk = append(out.Risk, t.Symbol)
			}
		}
	}
	return out
}
