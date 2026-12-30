package main

import (
	"slices"

	"binance-trader/internal/execution"
	"binance-trader/internal/portfolios"
)

// 同一标的可以由多个账户、多个策略或多笔委托同时保护。只在生成订阅
// 列表时合并，绝不按某个前端所选账户缩小后台需要的范围。
type bookReasons uint8

const (
	bookStrategy bookReasons = 1 << iota
	bookPosition
	bookOrder
	bookRisk
	bookGuard
)

func (b bookReasons) labels() []string {
	var labels []string
	for i, label := range [...]string{"strategy", "position", "order", "risk"} {
		if b&(1<<i) != 0 {
			labels = append(labels, label)
		}
	}
	// 当前账户已有充分理由时，不再透露其他账户也需要同一盘口。
	if len(labels) == 0 && b&bookGuard != 0 {
		labels = append(labels, "guard")
	}
	return labels
}

func (r *feedRunner) protectedBookSymbols(universe string, symbols []string) map[string][]string {
	return r.bookProtection(universe, symbols, nil)
}

func (r *feedRunner) visibleBookProtection(universe string, symbols []string, activeID string) map[string][]string {
	return r.bookProtection(universe, symbols, &activeID)
}

// 只读不可变计划。新账户或新市场计划未就绪时，不能据此缩小盘口覆盖范围。
func (r *feedRunner) plannedBooks(route strategyRoute, id string) (map[string]bool, bookReasons) {
	if r.clocks == nil {
		return nil, bookGuard
	}
	worker, ok := r.clocks.byID.Load(id)
	if !ok {
		return nil, bookGuard
	}
	p := worker.(*liveRunner).clocks.plan.Load()
	if p == nil || p.route != route {
		return nil, bookGuard
	}
	if p.allBooks {
		return nil, bookStrategy
	}
	return p.books, 0
}

func (r *feedRunner) fullBookDemand(route strategyRoute, sessions []*portfolios.Session) bookReasons {
	for _, s := range sessions {
		if s == nil || s.Desk == nil {
			return bookGuard
		}
		if _, full := r.plannedBooks(route, s.ID); full != 0 {
			return full
		}
	}
	return 0
}

func sameBookDesk(a, b *portfolios.Session) bool {
	return a == b || a != nil && b != nil && a.ID == b.ID && a.Desk == b.Desk
}

func (r *feedRunner) bookProtection(universe string, symbols []string, viewer *string) map[string][]string {
	r.mu.RLock()
	route := strategyRoute{universe: universe, epoch: r.epoch}
	r.mu.RUnlock()

	needed := make(map[string]bookReasons)
	var all bookReasons
	reason := func(id string, b bookReasons) bookReasons {
		if viewer != nil && id != *viewer {
			return bookGuard
		}
		return b
	}
	includeExposure := func(id string, exposure execution.BookExposure) {
		for _, sym := range exposure.Positions {
			needed[sym] |= reason(id, bookPosition)
		}
		for _, sym := range exposure.Orders {
			needed[sym] |= reason(id, bookOrder)
		}
		for _, sym := range exposure.Risk {
			needed[sym] |= reason(id, bookRisk)
		}
	}
	includePlan := func(id string) {
		books, full := r.plannedBooks(route, id)
		if full != 0 {
			all |= reason(id, full)
		}
		for sym := range books {
			needed[sym] |= reason(id, bookStrategy)
		}
	}

	if r.running != nil {
		sessions := r.running()
		// 行情核对已确定需要全订时，跳过所有交易锁。查询原因仍返回完整明细。
		if viewer == nil {
			all = r.fullBookDemand(route, sessions)
		}
		if all == 0 {
			for _, s := range sessions {
				if s == nil || s.Desk == nil {
					all |= bookGuard
					continue
				}
				includeExposure(s.ID, s.Desk.BookExposure(universe))
			}
			// 读账本期间可能启用其他策略，最后再读取各账户的最新计划。
			for _, s := range sessions {
				if s != nil && s.Desk != nil {
					includePlan(s.ID)
				}
			}
			// 切换前台或改名可以沿用同一交易台。换了账本则等下一轮重新采集。
			if !slices.EqualFunc(sessions, r.running(), sameBookDesk) {
				all |= bookGuard
			}
		}
	} else if r.mgr != nil {
		// 原单市场通道在收到开仓请求时直接读取共享 BidAsk；不能等有委托后才订阅。
		all |= bookGuard
		// 只有查询原因时需要读取单市场账本，行情订阅本身无须等交易锁。
		if m, ok := r.mgr.(*execution.Manager); viewer != nil && ok {
			includeExposure("legacy", m.BookExposure(universe))
			includePlan("legacy")
		}
	}

	out := make(map[string][]string)
	for _, sym := range symbols {
		if reasons := all | needed[sym]; reasons != 0 {
			out[sym] = reasons.labels()
		}
	}
	return out
}
