package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"binance-trader/internal/model"
)

// Protection is re-read by its original identity. A failed lookup can
// freeze new entries, but must never mutate or duplicate an exchange order.
func needsRemoteProtection(p model.Position, universe string) bool {
	if p.StrategyID != "" {
		return false
	}
	if universe == "spot" {
		return p.TPPrice > 0 && p.SLPrice > 0
	}
	return universe == "futures" && (p.TPPrice > 0 || p.SLPrice > 0)
}
func matchesNumber(raw string, target float64) bool {
	n, e := strconv.ParseFloat(raw, 64)
	return e == nil && positive(target) && n == target
}
func (b *BinanceBroker) verifyProtection(ctx context.Context, p model.Position) error {
	if p.EntryClientID == "" {
		return errors.New("保护单缺少原始编号")
	}
	if b.cfg.Market.Universe == "spot" {
		return b.verifyOCO(ctx, p)
	}
	side := "SELL"
	if p.Side == "SHORT" {
		side = "BUY"
	}
	for i, trigger := range []float64{p.TPPrice, p.SLPrice} {
		if trigger <= 0 {
			continue
		}
		key := fmt.Sprintf("%s-%d", p.EntryClientID, i)
		raw, err := b.signedDo(ctx, http.MethodGet, "/fapi/v1/algoOrder", url.Values{"clientAlgoId": {key}})
		if err != nil {
			return errors.New("合约保护单查询未确认")
		}
		var a struct {
			ClientAlgoID, Symbol, AlgoType, OrderType, Side, PositionSide, Quantity, AlgoStatus, TriggerPrice string
			ReduceOnly                                                                                        bool
		}
		if json.Unmarshal(raw, &a) != nil || a.Symbol != p.Symbol || a.ClientAlgoID != key || a.PositionSide != "BOTH" || a.Side != side || !a.ReduceOnly || a.AlgoType != "CONDITIONAL" || a.AlgoStatus != "NEW" || a.OrderType != []string{"TAKE_PROFIT_MARKET", "STOP_MARKET"}[i] || !matchesNumber(a.Quantity, p.Qty) || !matchesNumber(a.TriggerPrice, trigger) {
			return errors.New("合约保护单终态、方向、数量或触发价不匹配")
		}
	}
	return nil
}

func (b *BinanceBroker) verifyOCO(ctx context.Context, p model.Position) error {
	key := p.EntryClientID + "-oco"
	raw, e := b.signedDo(ctx, http.MethodGet, "/api/v3/orderList", url.Values{"origClientOrderId": {key}})
	var list struct {
		Symbol, ListClientOrderID, ListOrderStatus, ContingencyType string
		OrderListID                                                 *int64
		Orders                                                      []struct {
			Symbol, ClientOrderID string
			OrderID               int64
		}
	}
	if e != nil || json.Unmarshal(raw, &list) != nil || list.Symbol != p.Symbol || list.ListClientOrderID != key || list.ListOrderStatus != "EXECUTING" || list.ContingencyType != "OCO" || list.OrderListID == nil || *list.OrderListID < 0 || len(list.Orders) != 2 {
		return errors.New("现货保护单组未确认有效")
	}
	raw, e = b.signedDo(ctx, http.MethodGet, "/api/v3/openOrders", url.Values{"symbol": {p.Symbol}})
	var orders []struct {
		Symbol, ClientOrderID, Status, Type, Side, OrigQty, ExecutedQty, Price, StopPrice string
		OrderListID                                                                       *int64
		OrderID                                                                           int64
	}
	if e != nil || json.Unmarshal(raw, &orders) != nil {
		return errors.New("现货保护子单查询失败")
	}
	var tp, sl bool
	for _, o := range orders {
		if o.OrderListID == nil || *o.OrderListID != *list.OrderListID {
			continue
		}
		matched := false
		for _, id := range list.Orders {
			if o.OrderID > 0 && id.OrderID == o.OrderID && id.ClientOrderID != "" && id.ClientOrderID == o.ClientOrderID && id.Symbol == p.Symbol {
				matched = true
			}
		}
		if !matched || o.Symbol != p.Symbol || o.Side != "SELL" || o.Status != "NEW" || !matchesNumber(o.OrigQty, p.Qty) || !isZero(o.ExecutedQty) {
			return errors.New("现货保护子单状态异常")
		}
		switch o.Type {
		case "LIMIT_MAKER":
			tp = matchesNumber(o.Price, p.TPPrice)
		case "STOP_LOSS_LIMIT":
			sl = matchesNumber(o.StopPrice, p.SLPrice) && matchesNumber(o.Price, spotStopLimit(p))
		}
	}
	if !tp || !sl {
		return errors.New("现货保护子单缺失或触发价已变")
	}
	return nil
}
func spotStopLimit(p model.Position) float64 {
	limit := RoundPrice(p.SLPrice*.99, p.TickSize)
	if limit <= 0 {
		return p.SLPrice * .99
	}
	return limit
}
