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

// A protection leg may never have been accepted, or a previous exit may
// already have cancelled it. Only cancel live orders owned by this entry.
func (b *BinanceBroker) openProtection(ctx context.Context, p model.Position) ([]string, error) {
	if p.EntryClientID == "" {
		return nil, errors.New("历史保护单缺少关联编号，需核对")
	}
	spot := b.cfg.Market.Universe == "spot"
	path, params := "/fapi/v1/openAlgoOrders", url.Values{"symbol": {p.Symbol}}
	if spot {
		path, params = "/api/v3/openOrderList", url.Values{}
	}
	raw, err := b.signedDo(ctx, http.MethodGet, path, params)
	if err != nil {
		return nil, err
	}
	var rows []struct{ Symbol, ClientAlgoID, ListClientOrderID string }
	if json.Unmarshal(raw, &rows) != nil || rows == nil {
		return nil, errors.New("无法确认未结保护单")
	}
	var active []string
	for _, row := range rows {
		id := row.ClientAlgoID
		owned := id == p.EntryClientID+"-0" || id == p.EntryClientID+"-1"
		if spot {
			id = row.ListClientOrderID
			owned = id == p.EntryClientID+"-oco"
		}
		if id == "" || row.Symbol == "" || (owned || !spot) && row.Symbol != p.Symbol {
			return nil, errors.New("未结保护单编号或标的异常")
		}
		if owned {
			active = append(active, id)
		}
	}
	return active, nil
}

func (b *BinanceBroker) requireNoProtection(ctx context.Context, p model.Position) error {
	ids, err := b.openProtection(ctx, p)
	if err != nil {
		return err
	}
	if len(ids) != 0 {
		return errors.New("原持仓仍有未结保护单，请先核对")
	}
	return nil
}

func (b *BinanceBroker) cancelProtection(ctx context.Context, p model.Position, spotDust float64, onCancelled func(string)) error {
	if !needsRemoteProtection(p, b.cfg.Market.Universe) {
		return nil
	}
	ids, err := b.openProtection(ctx, p)
	if err != nil {
		return err
	}
	for _, id := range ids {
		path, params := "/fapi/v1/algoOrder", url.Values{"clientAlgoId": {id}}
		if b.cfg.Market.Universe == "spot" {
			path, params = "/api/v3/orderList", url.Values{"symbol": {p.Symbol}, "listClientOrderId": {id}}
		}
		if _, err = b.signedDo(ctx, http.MethodDelete, path, params); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		if err = b.requireNoProtection(ctx, p); err != nil {
			return err
		}
	}
	// A vanished protection order could have filled. Recheck the actual
	// position before selling inventory or submitting a reduce-only exit.
	positions, err := b.FetchPositions(ctx)
	if err != nil {
		return err
	}
	matched := false
	for _, remote := range positions {
		if remote.Symbol != p.Symbol {
			continue
		}
		if remote.Side == "SPOT" {
			remote.Qty = remainingQty(remote.Qty, spotDust)
		}
		if matched || remote.Qty != p.Qty || remote.Side != p.Side && !(remote.Side == "SPOT" && p.Side == "LONG") {
			return errors.New("保护撤销后仓位已变化，请先核对")
		}
		matched = true
	}
	if !matched {
		return errors.New("保护撤销后原仓位不存在，请先核对成交")
	}
	// A DELETE alone is insufficient. The original protection must have
	// disappeared and the exchange position must still match in full.
	if onCancelled != nil {
		for _, id := range ids {
			onCancelled(id)
		}
	}
	return nil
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
