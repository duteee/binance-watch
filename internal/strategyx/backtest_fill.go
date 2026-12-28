package strategyx

import (
	"fmt"

	"binance-trader/internal/model"
)

// backtestFill 只保留模拟成交事实。逐笔止损、确认、反手仍由 State 和 Engine 处理。
type backtestFill struct {
	index                      int
	qty, openedQty, openingFee float64
	ruleName, detail           string
}

func newBacktestFill(e Event, index int, notional, price, feeRate float64) backtestFill {
	name := e.RuleName
	if name == "" {
		name = e.RuleID
	}
	qty := notional / price
	return backtestFill{index: index, qty: qty, openedQty: qty, openingFee: notional * feeRate, ruleName: name, detail: e.Detail}
}

func backtestPrice(price, slip float64, buy bool) float64 {
	if buy {
		return price * (1 + slip)
	}
	return price * (1 - slip)
}

func (f backtestFill) gross(pos *PosState, qty, price float64) float64 {
	if pos.Side == SideShort {
		return qty * (pos.EntryPrice - price)
	}
	return qty * (price - pos.EntryPrice)
}

// close 在单币和组合回测中按实际平掉的数量分摊开仓费。released 假定开仓费已付。
func (f *backtestFill) close(pos *PosState, exitIdx int, ts int64, price, frac, feeRate float64, reason, detail string) (trade Trade, released float64) {
	qty := f.qty * min(1, frac)
	if qty <= 0 || f.openedQty <= 0 {
		return Trade{}, 0
	}
	notional := qty * pos.EntryPrice
	gross := f.gross(pos, qty, price)
	openFee := f.openingFee * (qty / f.openedQty)
	closeFee := qty * price * feeRate
	pnl := gross - openFee - closeFee
	entryReason := ReasonSignal
	if pos.RuleID == ActivationRuleID {
		entryReason = ReasonActivation
	}
	entryDetail := f.detail
	if entryDetail == "" {
		entryDetail = ExitReasonLabel(entryReason, pos.Side)
	}
	if detail == "" {
		detail = ExitReasonLabel(reason, pos.Side)
	}
	held := exitIdx - f.index
	if reason == ReasonEndOfData {
		held++
	}
	f.qty -= qty
	return Trade{
		Side: pos.Side, RuleID: pos.RuleID, RuleName: f.ruleName,
		EntryTime: pos.EntryTime, EntryIndex: f.index, EntryPrice: pos.EntryPrice,
		ExitTime: ts, ExitIndex: exitIdx, ExitPrice: price, Qty: qty, EntryNotional: notional,
		EntryReason: entryReason, EntryDetail: entryDetail, ExitReason: reason, ExitDetail: detail,
		PnL: pnl, PnLPct: pctOf(pnl, notional), Fees: openFee + closeFee, BarsHeld: held,
	}, notional + gross - closeFee
}

func endOfDataDetail(pos *PosState) string {
	return fmt.Sprintf("回测区间结束按末根收盘价强制平%s", SideZh(pos.Side))
}

func (t *Trade) unfilledReverse() {
	t.ExitDetail = "触发反向规则平" + SideZh(t.Side) + "，反手开仓未成交"
}

// 历史成交额一律按当时的连续已收盘数据计算，优先使用带预热段的主序列。
func (m *MarketData) historicalQuote(key SeriesKey, asOf int64) *float64 {
	run, i := m.point(key, asOf)
	if v, ok := m.quote(key, run, i, asOf); ok {
		return &v
	}
	return nil
}

type poolGate struct{ outside bool }

// RestartWindow 切换到断档后的连续窗口。评估下标从零开始，冷却和持仓时间仍按实际经过的周期数计算。
func (st *State) RestartWindow(delta int) {
	st.ResetArmed()
	st.LastEvalIdx, st.ActiveUntilIdx, st.ActivatedIdx = -1, -1, -1
	st.lastEvalTime, st.ActivatedAt, st.ActivatedPrice = 0, 0, 0
	st.LastEntryIdx -= delta
	for name, index := range st.RuleLastIdx {
		st.RuleLastIdx[name] = index - delta
	}
	if st.Position != nil {
		st.Position.EntryIdx -= delta
	}
}

func (g *poolGate) restriction(st *State, row PoolSnapshot) string {
	if row.contains(st.Symbol) {
		// 未入选期间仍能观察反向退出，但这些观察不能在重新入池后变成开仓意图。
		if g.outside {
			st.ResetArmed()
		}
		g.outside = false
		return ""
	}
	// 移出后再次入选须重新激活和确认。原持仓仍可触发独立退出。
	g.outside = true
	st.ActiveUntilIdx, st.ActivatedIdx = -1, -1
	st.ActivatedAt, st.ActivatedPrice = 0, 0
	if st.Position == nil {
		st.ResetArmed()
	}
	if row.Unknown {
		return "缺少历史监控池成分，缺失期间禁止开仓"
	}
	return "标的未入选该时点的历史监控池，未入选期间禁止开仓"
}

func backtestSettings(opts BacktestOptions) (capital, feeRate, slip float64) {
	capital = opts.Capital
	if capital <= 0 {
		capital = 100000
	}
	feeRate = opts.FeeRate
	if feeRate == 0 {
		feeRate = 0.001
	}
	return capital, max(0, feeRate), opts.SlippageBps / 10000
}

func historicalMarket(src *MarketData) *MarketData {
	m := &MarketData{Series: map[SeriesKey][]model.Candle{}}
	if src != nil {
		m.History, m.Universe, m.Excluded = src.History, src.Universe, src.Excluded
		for key, bars := range src.Series {
			m.Series[key] = bars
		}
	}
	return m
}
