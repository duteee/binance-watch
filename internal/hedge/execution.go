package hedge

import (
	"context"
	"errors"
	"math"

	"binance-trader/internal/venue"
)

func (b *Book) exit(ctx context.Context, sym, reason string) error {
	p := b.Positions[sym]
	if p == nil {
		return nil
	}
	b.selectSymbol(sym)
	if b.Pending != nil || b.failed != nil {
		return errors.New("原指令尚未核实或账本不可写")
	}
	p.Phase = "EXITING"
	p.Reason = reason
	if err := b.event(sym, "EXIT", reason, nil, nil); err != nil {
		return err
	}
	// Bounded retries for confirmed partial fills only. An ambiguous network
	// response always stops the sequence. Each leg uses a fresh snapshot.
	for i := 0; i < 9; i++ {
		x, err := b.check(ctx, sym)
		if err != nil {
			return b.freeze(sym, err.Error())
		}
		free := max(0, x.FreeBase-p.BaseStart)
		expect := p.Loan - p.Sold + p.Bought - p.Repaid - p.BaseFees
		if !almost(free, max(0, expect)) && !(p.FeesUnverified && free <= expect && expect-free <= .003*(p.Bought+p.Sold)) {
			return b.freeze(sym, "现货可用数量与成交记录不一致")
		}
		if x.Debt == 0 && x.PerpQty == 0 {
			p.Phase = "CLOSED"
			p.Dust = free
			b.Completed = append(b.Completed, *p)
			if len(b.Completed) > 50 {
				b.Completed = b.Completed[len(b.Completed)-50:]
			}
			delete(b.Positions, sym)
			b.revalueGross()
			if err = b.mark(x); err != nil {
				return err
			}
			return b.event(sym, "CLOSED", "已核实合约清零且无负债", nil, nil)
		}
		slip := b.cfg.SlippageBps / 1e4
		var leg venue.Leg
		var q, price float64
		// Cover any unmatched short before reducing another slice of the
		// long. Size the next reduction to both books and available cash.
		// Interest is repaid on the last slice. Buying it prematurely could
		// turn a balanced position into a stand-alone long.
		deficit := x.Debt - free
		spotLimit := quant(x.SpotAsk*(1+slip), x.SpotTick, false)
		available := quant(min(x.SpotAskQty, x.SpotMaxQty, x.AvailableMargin/(spotLimit*1.002)), x.SpotStep, false)
		minBuy := quant(max(x.SpotMin/spotLimit, x.SpotMinQty, x.SpotStep), x.SpotStep, true)
		feeBuffer := 1.0
		if b.Mode == "live" {
			feeBuffer = 1.002
		}
		short := max(0, p.Sold-p.Bought+p.BaseFees)
		uncovered := short - x.PerpQty
		switch {
		case x.PerpQty == 0 && deficit > 1e-12 || x.PerpQty > 0 && uncovered >= minBuy-1e-12:
			leg = venue.MarginBuy
			price = spotLimit
			need := deficit
			if x.PerpQty > 0 {
				need = uncovered
			}
			q = min(available, quant(max(need*feeBuffer, minBuy), x.SpotStep, true))
			if q <= 0 || q < minBuy || !okQty(price) || price < x.SpotAsk || q*price*1.002 > x.AvailableMargin {
				return b.freeze(sym, "回购深度、余额或最小金额不满足")
			}
		case x.PerpQty > 0:
			leg = venue.PerpSell
			price = quant(x.PerpBid*(1-slip), x.PerpTick, true)
			room := min(x.PerpQty, x.PerpBidQty, x.PerpMaxQty)
			if short > 0 {
				if available < minBuy || spotLimit < x.SpotAsk {
					return b.freeze(sym, "回购能力不足，保留已配平部分")
				}
				room = min(room, available/feeBuffer-uncovered)
			}
			q = quant(room, x.PerpStep, false)
			if q <= 0 || q < x.PerpMinQty || !almost(q, x.PerpQty) && (q*price < x.PerpMin || short > 0 && q+uncovered < minBuy-1e-12) {
				return b.freeze(sym, "双腿剩余量无法按当前盘口分批退出")
			}
		default:
			leg = venue.Repay
			q = quant(x.Debt, x.RepayStep, false)
			if !okQty(q) || q > free+1e-12 || q < x.RepayMin {
				return b.freeze(sym, "剩余本息不满足还款精度")
			}
		}
		if p.Attempts >= 12 {
			return b.freeze(sym, "退出次数达到上限，需人工核实")
		}
		p.Attempts++
		p.LastTry = b.now().Unix()
		err = b.issue(ctx, sym, leg, q, price)
		if err != nil {
			if b.Pending != nil || b.failed != nil {
				return err
			}
			// A fresh inspection on the next cycle is required for a known failure.
			return b.freeze(sym, "退出未完成 "+err.Error())
		}
	}
	return b.freeze(sym, "退出仍有零头，已达单轮限次")
}

func (b *Book) mark(x venue.Snapshot) error {
	eq := x.PerpEquity + x.MarginEquity
	if !okQty(eq) || math.IsNaN(eq) {
		return b.freeze(x.Symbol, "账户权益缺失或非正")
	}
	b.Equity = eq
	day := b.now().Unix() / 86400
	if b.Day != day || b.DayStart == 0 {
		b.Day = day
		b.DayStart = eq
		b.DailyStop = false
	}
	b.Peak = max(b.Peak, eq)
	// An account larger than the configured strategy allocation must not
	// increase the dollar loss budget for this strategy.
	if b.DayStart-eq >= min(b.DayStart, b.cfg.Policy.Equity)*b.cfg.Policy.DailyLossPct/100 {
		b.DailyStop = true
	}
	if b.Peak-eq >= min(b.Peak, b.cfg.Policy.Equity)*b.cfg.Policy.DrawdownPct/100 {
		b.DrawdownStop = true
	}
	return nil
}
