package execution

import (
	"math/big"
	"time"

	"binance-trader/internal/model"
)

const feeRate = 0.001 // 0.1% 单边手续费影子估算（真实下单以交易所返回为准）

// Ledger 影子现金账本：现金、逐币种开仓手续费累计、当日已实现盈亏。
// 单一职责：只管钱的出入与日切复位，不管持仓/信号/下单（由 Manager 编排）。
// 并发约定：所有方法须在 Manager.mu 持有下调用，本身不加锁。
type feeRec struct {
	amount float64
	qty    float64 // 开仓数量（分批平仓时按比例分摊开仓费）
}

type Ledger struct {
	cash          float64
	fees          map[string]feeRec
	realizedToday float64
	realizedDay   string
}

func NewLedger(capitalUSDT float64) *Ledger {
	return &Ledger{cash: capitalUSDT, fees: map[string]feeRec{}, realizedDay: todayKey()}
}

func todayKey() string { return time.Now().UTC().Format("2006-01-02") }

// RollDayIfNeeded 跨日则清零当日已实现盈亏并返回 true（由 Manager 决定是否解除熔断）。
func (l *Ledger) RollDayIfNeeded() bool {
	if k := todayKey(); k != l.realizedDay {
		l.realizedDay = k
		l.realizedToday = 0
		return true
	}
	return false
}

func (l *Ledger) Cash() float64 { return l.cash }

func (l *Ledger) RealizedToday() float64 { return l.realizedToday }

// OpenFee 返回某币种尚未结算的开仓手续费（用于空头未实现净值扣减，保持与平仓后一致）。
func (l *Ledger) OpenFee(symbol string) float64 { return l.fees[symbol].amount }

// Snapshot 导出账本当前持久化快照（须持 Manager.mu 调用）。
func (l *Ledger) Snapshot() (cash, realizedToday float64, realizedDay string, fees map[string]model.FeeRecord) {
	fees = make(map[string]model.FeeRecord, len(l.fees))
	for k, v := range l.fees {
		fees[k] = model.FeeRecord{Amount: v.amount, Qty: v.qty}
	}
	return l.cash, l.realizedToday, l.realizedDay, fees
}

// Restore 从持久化快照恢复账本状态（启动期调用）。
func (l *Ledger) Restore(cash, realizedToday float64, realizedDay string, fees map[string]model.FeeRecord) {
	l.cash = cash
	l.realizedToday = realizedToday
	if realizedDay != "" {
		l.realizedDay = realizedDay
	}
	l.fees = make(map[string]feeRec, len(fees))
	for k, v := range fees {
		l.fees[k] = feeRec{amount: v.Amount, qty: v.Qty}
	}
}

// OpenCharge 开仓扣款并记录开仓费：多头扣名义价值+费，空头仅占用保证金（名义价值）。
func (l *Ledger) OpenCharge(symbol string, qty, fillPx float64, isShort bool) float64 {
	fee := qty * fillPx * feeRate
	l.addOpenFee(symbol, fee, qty)
	if isShort {
		l.cash -= qty * fillPx
	} else {
		l.cash -= qty*fillPx + fee
	}
	return fee
}

func (l *Ledger) addOpenFee(symbol string, amount, qty float64) {
	prev := l.fees[symbol]
	l.fees[symbol] = feeRec{amount: prev.amount + amount, qty: addQty(prev.qty, qty)}
}

// NetSpotQty separates net inventory from sellable lots. The tolerance
// used to round market sizes must never round a small base fee away.
func NetSpotQty(gross, fee, step, minQty float64) (net, qty float64) {
	net = remainingQty(gross, fee)
	qty = RoundDown(net, step)
	if qty > net {
		qty = remainingQty(qty, step)
	}
	if qty < minQty {
		qty = 0
	}
	return net, qty
}

// The base commission is already included in the gross cash outflow.
// Keep sub-lot coins at cost, separate from both cash and tradable quantity.
func (m *Manager) chargeSpotBuy(symbol string, gross, fee, price, step float64) float64 {
	net, qty := NetSpotQty(gross, fee, step, step)
	m.ledger.cash -= gross * price
	if qty > 0 {
		m.ledger.addOpenFee(symbol, fee*price, qty)
	} else {
		m.ledger.realizedToday -= fee * price
	}
	if rest := remainingQty(net, qty); rest > 0 {
		if m.spotDust == nil {
			m.spotDust = map[string]model.SpotResidual{}
		}
		dust := m.spotDust[symbol]
		dust.Qty = addQty(dust.Qty, rest)
		dust.Cost += rest * price
		m.spotDust[symbol] = dust
	}
	return qty
}

// SettleClose 平仓结算：毛盈亏减双边手续费得已实现盈亏，现金按方向回流并清理开仓费。
func (l *Ledger) SettleClose(symbol, side string, qty, entryPx, exitPx float64) float64 {
	closeFee := qty * exitPx * feeRate
	openFee := l.fees[symbol].amount
	var gross float64
	if side == "SHORT" {
		gross = qty * (entryPx - exitPx)
	} else {
		gross = qty * (exitPx - entryPx)
	}
	realized := gross - openFee - closeFee
	if side == "SHORT" {
		l.cash += qty*entryPx + gross - closeFee - openFee
	} else {
		l.cash += qty*exitPx - closeFee
	}
	l.realizedToday += realized
	delete(l.fees, symbol)
	return realized
}

// SettlePartial 分批平仓结算（qty 为本次平数量）：开仓费按数量比例分摊，
// 剩余部分继续留在 fees 中待后续平仓；现金流与全平口径一致（按本次数量）。
func (l *Ledger) SettlePartial(symbol, side string, qty, entryPx, exitPx float64) float64 {
	rec := l.fees[symbol]
	var openFeeLeg float64
	if rec.qty > 0 {
		openFeeLeg = rec.amount * (qty / rec.qty)
	}
	closeFee := qty * exitPx * feeRate
	var gross float64
	if side == "SHORT" {
		gross = qty * (entryPx - exitPx)
	} else {
		gross = qty * (exitPx - entryPx)
	}
	realized := gross - openFeeLeg - closeFee
	if side == "SHORT" {
		l.cash += qty*entryPx + gross - closeFee - openFeeLeg
	} else {
		l.cash += qty*exitPx - closeFee
	}
	l.realizedToday += realized
	if rec.qty <= qty {
		delete(l.fees, symbol)
	} else {
		l.fees[symbol] = feeRec{amount: rec.amount - openFeeLeg, qty: remainingQty(rec.qty, qty)}
	}
	return realized
}

// Exchange quantities are decimal strings. Keep 0.3 minus 0.1 equal to the
// exchange's 0.2 without an epsilon that could erase a real small remainder.
func remainingQty(before, fill float64) float64 {
	return addQty(before, -fill)
}

func addQty(x, y float64) float64 {
	a, okA := new(big.Rat).SetString(qtyStr(x))
	b, okB := new(big.Rat).SetString(qtyStr(y))
	if !okA || !okB {
		return x + y
	}
	n, _ := a.Add(a, b).Float64()
	return n
}
