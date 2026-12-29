package strategyx

import (
	"cmp"
	"slices"

	"binance-trader/internal/model"
)

type entryRequest struct {
	asset           *portfolioAsset
	event           Event
	priority        int
	record          AllocationRecord
	liquidityReason string
	plannedFirst    float64
}

// New risk controls are ceilings, even when the portfolio chooses weights.
// Legacy one-shot allocations keep the historical override semantics.
func usesSizingCap(def *Strategy) bool {
	return def.Position.AllowPyramid ||
		def.Position.Sizing.Mode == "riskPct" && (def.Exits.Intrabar || def.Position.Sizing.RiskBufferPct > 0)
}

func (a *portfolioAsset) record(b *portfolioBook, r AllocationRecord) {
	r.StrategyID = a.summary.StrategyID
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

// Keep the unscaled plan for ATR risk. Both available cash and displayed
// depth can clip the first order without granting a wider stop.
func (r *entryRequest) size(b *portfolioBook, t int64, equity, investable float64) float64 {
	a := r.asset
	p := b.result.Portfolio
	def := a.eng.cs.Def
	add := r.event.Kind == "add"
	r.record = AllocationRecord{Time: t, Symbol: a.symbol, Side: r.event.Side}
	request := def.Position.FirstNotional(a.share * investable * b.leverage())
	held := 0.
	if add {
		r.record.Kind = "add"
		pos := a.state.Position
		if pos == nil || pos.Side != r.event.Side || pos.ScaleInCount != r.event.ScaleInIdx || pos.Reduced {
			r.limit("原持仓已变动，取消加仓")
			return 0
		}
		held = pos.EntryPrice * a.fill.qty
		if !GainReached(pos.Side, pos.EntryPrice, a.bar.Open, r.event.AtPct) {
			r.limit("当前价格已不满足加仓浮盈门槛")
			return 0
		}
		request = def.Position.AdditionNotional(r.event.ScaleInIdx, a.fill.firstNotional, equity, pos.RiskLimitPct, held)
	} else if p.Allocation == "strategy" || usesSizingCap(def) {
		r.plannedFirst = SizingNotional(def, a.ev, r.event.Index, equity, a.bar.Open)
		if !formulaFinite(r.plannedFirst) || p.Allocation == "strategy" {
			request = r.plannedFirst
		} else if request > r.plannedFirst {
			request = r.plannedFirst
			r.limit("策略总仓位预算")
		}
	}
	if !formulaFinite(request) || request <= 0 {
		r.limit("仓位金额不可用或权益不足")
		return 0
	}
	r.record.Requested = request

	cap := equity*(p.MaxPositionPct/100) - held
	if !add {
		cap = def.Position.FirstNotional(cap)
	}
	if p.MaxPositionPct > 0 && request > cap {
		request = max(0., cap)
		r.limit("单标的仓位上限")
	}

	return request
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
	budget := available / (1/b.leverage() + b.fee)
	owners := map[string]*portfolioAsset{}
	for _, a := range b.assets {
		if a.state.Position != nil {
			owners[a.symbol] = a
		}
	}
	slots := len(entries)
	if p.MaxPositions > 0 {
		slots = max(0, p.MaxPositions-account.Positions)
	}
	slices.SortFunc(entries, func(a, c entryRequest) int {
		if a.priority != c.priority {
			return cmp.Compare(c.priority, a.priority)
		}
		if a.asset.symbol != c.asset.symbol {
			return cmp.Compare(a.asset.symbol, c.asset.symbol)
		}
		return cmp.Compare(a.asset.strategy, c.asset.strategy)
	})
	var needed float64
	for j := range entries {
		r := &entries[j]
		a := r.asset
		add := r.event.Kind == "add"
		request := r.size(b, t, equity, investable)
		if request <= 0 {
			continue
		}
		switch {
		case !add && owners[a.symbol] != nil:
			if owners[a.symbol] != a {
				r.limit("标的已归属策略 " + owners[a.symbol].eng.cs.Def.ID)
			} else {
				r.limit("已有持仓")
			}
			continue
		case !add && slots <= 0:
			r.limit("达到最大持仓数")
			continue
		case budget <= 0:
			r.limit("无可分配资金")
			continue
		}
		if b.liquidity != nil {
			// Do not reserve a symbol, capital or a slot for an order with
			// no executable quantity on its side of the book.
			f := b.matchPrice(a, max(t*1000, b.fillMS), r.event.Side == SideLong, request, 0, false)
			if f.reason != "" {
				if f.qty <= 0 {
					b.countLiquidity(f)
					r.limit(f.reason)
					continue
				}
				r.liquidityReason = f.reason
				request = f.notional
			}
		}
		if !add {
			owners[a.symbol] = a
			slots--
		}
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
		if r.record.Allocated > 0 {
			b.fillPurchase(r, i, t, equity, factor)
			if r.event.Kind != "add" && r.record.Allocated > 0 {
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

func (b *portfolioBook) fillPurchase(r *entryRequest, i int, t int64, equity, factor float64) {
	a := r.asset
	n := r.record.Allocated
	if r.event.Kind == "add" {
		price := b.matchPrice(a, max(t*1000, b.fillMS), r.event.Side == SideLong, n, 0, false).price
		if !GainReached(r.event.Side, a.state.Position.EntryPrice, price, r.event.AtPct) {
			r.record.Allocated = 0
			r.limit("成交均价已不满足加仓浮盈门槛")
			return
		}
	}
	f := b.matchPrice(a, max(t*1000, b.fillMS), r.event.Side == SideLong, n, 0, true)
	if factor == 1 && f.reason == "" {
		f.reason = r.liquidityReason
	}
	b.countLiquidity(f)
	if f.reason != "" {
		r.limit(f.reason)
	}
	r.record.Allocated = f.notional
	if f.qty <= 0 || f.price <= 0 || !formulaFinite(f.price) || !formulaFinite(f.qty) || !formulaFinite(f.notional) {
		r.record.Allocated = 0
		if f.reason == "" {
			r.limit("成交价格或数量无效")
		}
	} else {
		b.confirmPurchase(r, i, t, f, equity)
	}
}

// No allocation, fee or scale-in step is committed before an actual fill.
func (b *portfolioBook) confirmPurchase(r *entryRequest, i int, t int64, f executionPrice, equity float64) {
	a, e := r.asset, r.event
	def := a.eng.cs.Def
	fee := f.notional * b.fee
	if e.Kind == "add" {
		pos := a.state.Position
		pos.EntryPrice = (pos.EntryPrice*a.fill.qty + f.notional) / (a.fill.qty + f.qty)
		a.fill.qty += f.qty
		a.fill.openedQty += f.qty
		a.fill.openingFee += fee
		pos.ConfirmScaleIn(e.ScaleInIdx)
	} else {
		a.fill = newBacktestFill(e, i, f.notional, f.price, b.fee)
		a.entryTick = b.fillMS != 0
		a.state.confirmReplayEntry(e, i-a.base-1, t, max(t*1000, b.fillMS), f.price)
		pos := a.state.Position
		if r.plannedFirst > 0 {
			a.fill.setRiskBudget(def.Position.Sizing, equity)
			pos.SetRiskLimit(def, equity, r.plannedFirst)
		}
		if a.fill.signalMS > 0 && pos.EntryTimeMS-a.fill.signalMS > model.EventEntryTTL.Milliseconds() {
			b.slowFills++
		}
		a.summary.Entries++
	}
	if b.chart != nil {
		b.chart.fill(a, e, f.price, 0)
	}
	b.cash -= b.collateral(f.notional) + fee
	b.result.TotalFees += fee
	a.summary.Fees += fee
	a.summary.PeakNotional = max(a.summary.PeakNotional, a.state.Position.EntryPrice*a.fill.qty)
}
