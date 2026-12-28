package venue

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"binance-trader/internal/orderreport"
)

type order struct {
	Symbol, Side, Type, TimeInForce, ClientOrderID, Status, PositionSide string
	OrderID                                                              json.Number
	ExecutedQty, OrigQty, Price, AvgPrice, CumQuote, CummulativeQuoteQty string
	IsIsolated                                                           bool
	ReduceOnly                                                           *bool
	Fills                                                                []fill
}
type fill struct {
	Symbol, CommissionAsset, Commission, Qty, Price string
	ID, TradeID, OrderID                            json.Number
	IsIsolated                                      bool
}

func (b *binance) settlement(ctx context.Context, r Request, o order) (Result, error) {
	if o.Symbol != r.Symbol || o.Side != side(r.Leg) || o.ClientOrderID != r.ID || !transactionPattern.MatchString(o.OrderID.String()) ||
		o.Type != "LIMIT" || o.TimeInForce != "IOC" || o.IsIsolated || o.PositionSide != "" && o.PositionSide != "BOTH" {
		return Result{}, ErrUnknown
	}
	if perpLeg(r.Leg) && (o.ReduceOnly == nil || *o.ReduceOnly != (r.Leg == PerpSell)) {
		return Result{}, ErrUnknown
	}
	result := Result{ID: o.OrderID.String(), Note: o.Status}
	if q, e := nonnegative(o.OrigQty); e != nil || q != r.Qty {
		return result, ErrUnknown
	}
	if l, e := nonnegative(o.Price); e != nil || l != r.Limit {
		return result, ErrUnknown
	}
	q, final := orderreport.TerminalQuantity(o.Status, o.ExecutedQty, r.Qty)
	if !final {
		return result, ErrUnknown
	}
	if q == 0 {
		if !orderreport.ConsistentZero(len(o.Fills), o.AvgPrice, o.CumQuote, o.CummulativeQuoteQty) {
			return result, ErrUnknown
		}
		return result, errors.New("交易所确认委托终止且未成交")
	}
	weighted, fees := aggregate(o.Fills, r, result.ID, q, false)
	if len(o.Fills) > 0 && !positive(weighted) {
		return result, ErrUnknown
	}
	if fees == nil {
		// A missing fee must not erase a confirmed exposure. Look up this
		// order only, with a short time budget before the next hedge leg.
		fills := b.trades(ctx, r, result.ID)
		if p, f := aggregate(fills, r, result.ID, q, true); len(fills) > 0 {
			if !positive(p) || weighted > 0 && !orderreport.SamePrice(p, weighted) {
				return result, ErrUnknown
			}
			weighted, fees = p, f
		}
	}
	px, ok := orderreport.LinearPrice(q, weighted, o.AvgPrice, o.CumQuote, o.CummulativeQuoteQty)
	if !ok || !same(px, r.Limit) && (side(r.Leg) == "BUY" && px > r.Limit || side(r.Leg) == "SELL" && px < r.Limit) {
		return result, ErrUnknown
	}
	result.Qty, result.Price = q, px
	if fees == nil {
		result.Note += "，手续费明细未核实"
	} else {
		result.FeesKnown = true
		result.Fees = fees
		if len(fees) == 1 {
			for asset, amount := range fees {
				result.FeeAsset = asset
				result.Fee = amount
			}
		}
	}
	return result, nil
}

func (b *binance) trades(ctx context.Context, r Request, orderID string) []fill {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	path := "/fapi/v1/userTrades"
	p := url.Values{"symbol": {r.Symbol}, "orderId": {orderID}, "limit": {"1000"}}
	if !perpLeg(r.Leg) {
		path = "/sapi/v1/margin/myTrades"
		p.Set("isIsolated", "FALSE")
	}
	var fills []fill
	if b.get(ctx, path, p, &fills) != nil {
		return nil
	}
	return fills
}

// Only complete fills can replace the terminal order average. Partial or
// conflicting fee breakdowns remain unknown rather than becoming zero cost.
func aggregate(fills []fill, r Request, orderID string, total float64, lookup bool) (float64, map[string]float64) {
	if len(fills) == 0 {
		return 0, nil
	}
	var q, cost float64
	fees := map[string]float64{}
	complete := true
	ids := map[string]bool{}
	for _, f := range fills {
		if f.Symbol != "" && f.Symbol != r.Symbol || f.OrderID != "" && f.OrderID.String() != orderID || f.IsIsolated {
			return 0, nil
		}
		id := f.TradeID.String()
		if lookup {
			if f.OrderID.String() != orderID || f.Symbol != r.Symbol || f.IsIsolated {
				return 0, nil
			}
			id = f.ID.String()
			if id == "" {
				return 0, nil
			}
		}
		if id != "" && ids[id] {
			return 0, nil
		}
		ids[id] = true
		n, e1 := nonnegative(f.Qty)
		p, e2 := nonnegative(f.Price)
		if e1 != nil || e2 != nil || !positive(n) || !positive(p) || side(r.Leg) == "SELL" && p < r.Limit || side(r.Leg) == "BUY" && p > r.Limit {
			return 0, nil
		}
		q = decimalSum(q, n)
		cost += p * n
		if !finite(q) || !finite(cost) {
			return 0, nil
		}
		fee, e3 := nonnegative(f.Commission)
		if e3 != nil || !assetPattern.MatchString(f.CommissionAsset) {
			complete = false
			continue
		}
		fees[f.CommissionAsset] = decimalSum(fees[f.CommissionAsset], fee)
		if !finite(fees[f.CommissionAsset]) {
			return 0, nil
		}
	}
	if !same(q, total) || !positive(cost) {
		return 0, nil
	}
	if !complete {
		fees = nil
	}
	return cost / q, fees
}
