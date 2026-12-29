package strategyx

const ReasonLiquidation = "liquidation"

func (b *portfolioBook) leverage() float64 {
	if b.margin == nil {
		return 1
	}
	return b.margin.Leverage
}

func (b *portfolioBook) collateral(notional float64) float64 {
	return notional / b.leverage()
}

func (b *portfolioBook) posted(a *portfolioAsset) float64 {
	n := a.state.Position.EntryPrice * a.fill.qty
	if b.margin == nil {
		return n
	}
	return b.collateral(n) + a.fill.funding
}

func (b *portfolioBook) markUnclosed(a *portfolioAsset) {
	b.result.OpenAtEnd = true
	b.result.UnclosedPositions++
	a.summary.Unrealized = a.fill.gross(a.state.Position, a.fill.qty, a.mark) - a.fill.openingFee*(a.fill.qty/a.fill.openedQty) + a.fill.funding
	a.summary.PnL += a.summary.Unrealized
}

// Funding changes wallet equity immediately. In isolated mode the transfer
// stays with the position until the corresponding fraction is closed.
func (b *portfolioBook) settleFunding(i int, ms int64) {
	if len(b.funding) == 0 || b.funding[0].TimeMS != ms {
		return
	}
	for len(b.funding) > 0 && b.funding[0].TimeMS == ms {
		row := b.funding[0]
		b.funding = b.funding[1:]
		for _, a := range b.replay.assets[row.Symbol] {
			pos := a.state.Position
			if pos == nil {
				continue
			}
			amount := a.fill.qty * row.MarkPrice * (row.RatePct / 100)
			if pos.Side == SideLong {
				amount = -amount
			}
			b.result.TotalFunding += amount
			a.fill.funding += amount
			a.summary.Funding += amount
			if b.margin == nil {
				b.cash += amount
			}
			a.mark = row.MarkPrice
			b.checkMargin(a, i, ms)
			// When settlement and the next open coincide, the latter is
			// the executable mark for pre-existing pending orders.
			if a.bar != nil && ms == a.bar.TS*1000 {
				a.mark = a.bar.Open
			}
		}
	}
	b.observeRisk(b.value(ms / 1000))
}

func (b *portfolioBook) checkMargins(i int, ms int64) {
	if b.margin == nil {
		return
	}
	for _, a := range b.assets {
		b.checkMargin(a, i, ms)
	}
}

func (b *portfolioBook) checkMargin(a *portfolioAsset, i int, ms int64) {
	pos := a.state.Position
	if b.margin == nil || pos == nil {
		return
	}
	equity := b.posted(a) + a.fill.gross(pos, a.fill.qty, a.mark)
	if equity > a.mark*a.fill.qty*(b.margin.MaintenancePct/100) {
		return
	}
	// A liquidation retires all outstanding intentions on the old position,
	// including the opening leg of a queued reversal.
	a.pending = nil
	a.eventShare = false
	b.sell(a, i, ms/1000, Event{Kind: "exit", Side: pos.Side, Price: a.mark, TimeMS: ms, Reason: ReasonLiquidation, Detail: "逐仓权益触及维持保证金，按观测价强平"})
	b.result.Liquidations++
}

// Quantity is already settled by backtestFill.close. Replace ordinary funded
// principal with posted collateral. A gap cannot consume other isolated lots.
func (b *portfolioBook) released(a *portfolioAsset, tr *Trade, amount float64) float64 {
	if b.margin == nil {
		return amount
	}
	amount += b.collateral(tr.EntryNotional) - tr.EntryNotional + tr.Funding
	if amount < 0 {
		tr.PnL -= amount
		tr.PnLPct = pctOf(tr.PnL, tr.EntryNotional)
		a.fill.realized -= amount
		amount = 0
		b.warnings.warn("逐仓损失超过该仓保证金，模拟按本仓保证金封顶")
	}
	return amount
}
