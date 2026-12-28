package strategyx

import (
	"cmp"
	"slices"
)

type entryRequest struct {
	asset    *portfolioAsset
	event    Event
	priority int
	record   AllocationRecord
}

func (a *portfolioAsset) record(b *portfolioBook, r AllocationRecord) {
	if r.Allocated == 0 {
		a.summary.Skipped++
	}
	b.result.Allocations = append(b.result.Allocations, r)
}

func (r *entryRequest) limit(reason string) {
	if r.record.Reason != "" {
		r.record.Reason += "，"
	}
	r.record.Reason += reason
}

// allocate 所有请求都按同一份开盘权益定容。先选仓位，后按比例缩减，
// 防止先遍历的交易对拿走整个账户。只在开仓信号出现时分配，不强制调仓。
func (b *portfolioBook) allocate(i int, t int64, entries []entryRequest) {
	p := b.result.Portfolio
	account := b.value(t)
	equity := max(0., account.Equity)
	reserve := equity * (p.ReservePct / 100)
	investable := equity - reserve
	available := max(0., min(b.cash-reserve, investable-account.Invested))
	budget := available / (1 + b.fee)
	slots := len(entries)
	if p.MaxPositions > 0 {
		slots = max(0, p.MaxPositions-account.Positions)
	}
	slices.SortFunc(entries, func(a, c entryRequest) int {
		if a.priority != c.priority {
			return cmp.Compare(c.priority, a.priority)
		}
		return cmp.Compare(a.asset.symbol, c.asset.symbol)
	})
	var needed float64
	for j := range entries {
		r := &entries[j]
		a := r.asset
		request := a.share * investable
		if p.Allocation == "strategy" {
			request = SizingNotional(b.cs.Def, a.ev, r.event.Index, equity, a.bar.Open)
		}
		r.record = AllocationRecord{Time: t, Symbol: a.symbol, Side: r.event.Side}
		if !formulaFinite(request) || request <= 0 {
			r.limit("仓位金额不可用或权益不足")
			continue
		}
		r.record.Requested = request
		switch {
		case a.state.Position != nil:
			r.limit("已有持仓")
			continue
		case slots <= 0:
			r.limit("达到最大持仓数")
			continue
		case budget <= 0:
			r.limit("无可分配资金")
			continue
		}
		if cap := equity * (p.MaxPositionPct / 100); p.MaxPositionPct > 0 && request > cap {
			request = cap
			r.limit("单标的仓位上限")
		}
		slots--
		r.record.Allocated = request
		needed += request
	}
	factor := 1.
	if needed > budget {
		factor = budget / needed
	}
	positions := account.Positions
	for j := range entries {
		r := &entries[j]
		a := r.asset
		if r.record.Allocated > 0 && factor < 1 {
			r.record.Allocated *= factor
			r.limit("可用资金不足，按比例缩减")
		}
		if n := r.record.Allocated; n > 0 {
			price := backtestPrice(a.bar.Open, b.slip, r.event.Side == SideLong)
			fill := newBacktestFill(r.event, i, n, price, b.fee)
			if !formulaFinite(price) || price <= 0 || fill.qty <= 0 || !formulaFinite(fill.qty) {
				r.record.Allocated = 0
				r.limit("成交价格或数量无效")
			} else {
				a.fill = fill
				a.state.ConfirmEntry(r.event.Side, r.event.RuleID, i-a.base-1, t, price)
				b.cash -= n + fill.openingFee
				b.result.TotalFees += fill.openingFee
				a.summary.Fees += fill.openingFee
				a.summary.Entries++
				a.summary.PeakNotional = max(a.summary.PeakNotional, n)
				positions++
			}
		}
		a.record(b, r.record)
	}
	// 比例缩减时消除浮点数累加产生的极小负余额。
	if b.cash < 0 && b.cash >= -1e-12*equity {
		b.cash = 0
	}
	b.result.PeakPositions = max(b.result.PeakPositions, positions)
}
