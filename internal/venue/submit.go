package venue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"time"
)

func decimalSum(a, b float64) float64 {
	x, _ := new(big.Rat).SetString(num(a))
	y, _ := new(big.Rat).SetString(num(b))
	n, _ := x.Add(x, y).Float64()
	return n
}

func validRequest(r Request) bool {
	switch r.Leg {
	case Borrow, Repay:
		if r.Limit != 0 {
			return false
		}
	case PerpBuy, PerpSell, MarginBuy, MarginSell:
		if !positive(r.Limit) || !positive(r.Qty*r.Limit) {
			return false
		}
	default:
		return false
	}
	return validSymbol(r.Symbol) && clientPattern.MatchString(r.ID) && positive(r.Qty) && r.TimeMS > 0
}

// Before a new write, validate the same (once-only) quote and account state
// that the caller used for risk checks. Never silently refresh and reprice.
func (c preflight) permits(r Request) bool {
	x := c.snap
	if x.Symbol != r.Symbol || time.Since(c.checked) > freshFor || !signedFresh(x.TimeMS) || !signedFresh(r.TimeMS) ||
		x.MarginOpenOrders != 0 || x.PerpOpenOrders != 0 || x.OtherOrderCount != 0 || x.PerpQty < 0 {
		return false
	}
	q, l := r.Qty, r.Limit
	switch r.Leg {
	case Borrow:
		return x.BorrowIssue == "" && x.Debt == 0 && x.PerpQty == 0 && x.PerpEquity > 0 && x.MarginEquity > 0 &&
			q <= x.Borrowable && q >= x.BorrowMin && multiple(q, x.BorrowStep) && multiple(q, x.RepayStep) &&
			c.rules.perp.allowed(q, x.PerpAsk, false) && c.rules.spot.allowed(q, x.SpotBid, false) &&
			q <= x.PerpAskQty && q <= x.SpotBidQty && q*x.PerpAsk <= x.AvailablePerp && q*x.SpotAsk <= x.AvailableMargin
	case Repay:
		return q <= x.FreeBase && q <= x.Debt && q >= x.RepayMin && multiple(q, x.RepayStep)
	case MarginSell:
		return x.BorrowIssue == "" && x.PerpQty == 0 && q == x.DebtPrincipal && q <= x.FreeBase && l <= x.SpotBid &&
			q <= x.SpotBidQty && c.rules.spot.allowed(q, l, false)
	case PerpBuy:
		return x.PerpQty == 0 && q == x.DebtPrincipal && q*l <= x.AvailablePerp && l >= x.PerpAsk && q <= x.PerpAskQty &&
			c.rules.perp.allowed(q, l, false)
	case PerpSell:
		return q <= x.PerpQty && l <= x.PerpBid && q <= x.PerpBidQty && c.rules.perp.allowed(q, l, true)
	case MarginBuy:
		// Repurchase at most debt plus the same 20 bp base-fee allowance used
		// by the controller, allowing the venue's minimum lot and one rounding step.
		cap := max(x.Debt*1.002, x.SpotMin/l, x.SpotMinQty) + x.SpotStep
		return x.Debt > 0 && q <= cap && q*l <= x.AvailableMargin && l >= x.SpotAsk && q <= x.SpotAskQty && c.rules.spot.allowed(q, l, false)
	}
	return false
}

func (b *binance) Submit(ctx context.Context, r Request) (Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	check := b.check
	b.check = preflight{}
	b.batch = nil
	if !validRequest(r) || r.TxID != "" || !check.permits(r) {
		return Result{}, errors.New("缺少有效一次性核账，或委托超出账户、盘口与交易规则")
	}
	if r.Leg == Borrow || r.Leg == Repay {
		if delay := 100*time.Millisecond - time.Since(b.lastLoan); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-timer.C:
			}
			if !check.permits(r) {
				return Result{}, errors.New("借贷前快照过期")
			}
		}
		var ack struct{ TranID json.Number }
		args := url.Values{"asset": {base(r.Symbol)}, "isIsolated": {"FALSE"}, "amount": {num(r.Qty)}, "type": {string(r.Leg)}}
		err := b.post(ctx, debtPath, args, &ack)
		b.lastLoan = time.Now()
		if err != nil {
			return Result{}, err
		}
		if !transactionPattern.MatchString(ack.TranID.String()) {
			return Result{}, ErrUnknown
		}
		r.TxID = ack.TranID.String()
		return b.queryLoan(ctx, r)
	}
	p := url.Values{"symbol": {r.Symbol}, "side": {side(r.Leg)}, "type": {"LIMIT"}, "timeInForce": {"IOC"},
		"quantity": {num(r.Qty)}, "price": {num(r.Limit)}, "newClientOrderId": {r.ID}}
	if perpLeg(r.Leg) {
		p.Set("positionSide", "BOTH")
		p.Set("newOrderRespType", "RESULT")
		if r.Leg == PerpSell {
			p.Set("reduceOnly", "true")
		}
	} else {
		p.Set("isIsolated", "FALSE")
		p.Set("sideEffectType", "NO_SIDE_EFFECT")
		p.Set("autoRepayAtCancel", "false")
		p.Set("newOrderRespType", "FULL")
	}
	var response order
	if err := b.post(ctx, orderPath(r.Leg), p, &response); err != nil {
		return Result{}, err
	}
	return b.settlement(ctx, r, response)
}

func orderPath(leg Leg) string {
	if perpLeg(leg) {
		return "/fapi/v1/order"
	}
	return "/sapi/v1/margin/order"
}
func perpLeg(leg Leg) bool { return leg == PerpBuy || leg == PerpSell }
func side(leg Leg) string {
	if leg == MarginBuy || leg == PerpBuy {
		return "BUY"
	}
	return "SELL"
}

func (b *binance) Query(ctx context.Context, r Request) (Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.check = preflight{}
	b.batch = nil
	if !validRequest(r) {
		return Result{}, ErrUnknown
	}
	if r.Leg == Borrow || r.Leg == Repay {
		return b.queryLoan(ctx, r)
	}
	p := url.Values{"symbol": {r.Symbol}, "origClientOrderId": {r.ID}}
	if !perpLeg(r.Leg) {
		p.Set("isIsolated", "FALSE")
	}
	var response order
	if b.get(ctx, orderPath(r.Leg), p, &response) != nil {
		return Result{}, ErrUnknown
	}
	return b.settlement(ctx, r, response)
}

func (b *binance) queryLoan(ctx context.Context, r Request) (Result, error) {
	if !transactionPattern.MatchString(r.TxID) {
		return Result{}, fmt.Errorf("%w，借还流水号缺失", ErrUnknown)
	}
	var reply struct {
		Rows []struct {
			Type, Asset, IsolatedSymbol, Amount, Status string
			TxID                                        json.Number
			Timestamp                                   int64
		}
		Total int
	}
	// With no client-generated idempotency key, balance changes and recent
	// records cannot identify this transfer. Require the precise exchange ID.
	p := url.Values{"asset": {base(r.Symbol)}, "type": {string(r.Leg)}, "txId": {r.TxID}}
	pending := Result{ID: r.TxID}
	if b.get(ctx, debtPath, p, &reply) != nil || len(reply.Rows) != 1 || reply.Total != 1 {
		return pending, ErrUnknown
	}
	row := reply.Rows[0]
	q, err := nonnegative(row.Amount)
	if err != nil || row.TxID.String() != r.TxID || row.IsolatedSymbol != "" || row.Asset != base(r.Symbol) || row.Type != "MANUAL" ||
		q != r.Qty || row.Timestamp < r.TimeMS-5000 || row.Timestamp > r.TimeMS+60000 {
		return pending, ErrUnknown
	}
	switch row.Status {
	case "CONFIRMED":
		return Result{ID: r.TxID, Qty: q, FeesKnown: true, Note: row.Status}, nil
	case "FAILED":
		return pending, errors.New("交易所确认借还款失败")
	default:
		return pending, ErrUnknown
	}
}
