package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/orderreport"
)

func (o intent) request(r route, method string) (string, url.Values) {
	t := o.Ticket
	p := params(t.Symbol)
	path := r.order
	if t.Universe == "margin" && !t.Portfolio {
		p.Set("isIsolated", map[bool]string{true: "TRUE", false: "FALSE"}[t.MarginMode == "isolated"])
	}
	if o.algo() && o.ChildID == "" {
		path = r.prefix + "/algoOrder"
		if t.Portfolio {
			path = r.prefix + "/algo/order"
			if method == "GET" {
				path = r.prefix + "/algo/algoOrder"
			}
		}
		if method != "POST" {
			return path, url.Values{"clientAlgoId": {o.Order.ClientID}}
		}
	}
	if method != "POST" {
		switch {
		case o.ChildID != "":
			p.Set("orderId", o.ChildID)
		case t.Universe == "options":
			p.Set("clientOrderId", o.Order.ClientID)
		default:
			p.Set("origClientOrderId", o.Order.ClientID)
		}
		return path, p
	}
	p.Set("quantity", num(o.Order.Qty))
	p.Set("side", o.Order.Side)
	kind := t.Type
	if o.Triggered {
		kind = "MARKET"
	}
	if t.limit() {
		p.Set("price", num(t.Price))
		p.Set("timeInForce", t.TIF)
	}
	if futures(t.Universe) {
		if o.Hedge {
			p.Set("positionSide", t.Side)
		} else if t.Action == "CLOSE" {
			p.Set("reduceOnly", "true")
		}
		if o.algo() {
			p.Set("algoType", "CONDITIONAL")
			p.Set("clientAlgoId", o.Order.ClientID)
			kind = map[string]string{"STOP": "STOP_MARKET", "STOP_LIMIT": "STOP", "TAKE_PROFIT": "TAKE_PROFIT_MARKET", "TAKE_PROFIT_LIMIT": "TAKE_PROFIT", "TRAILING_STOP": "TRAILING_STOP_MARKET"}[t.Type]
			if t.Type == "TRAILING_STOP" {
				p.Set("callbackRate", num(t.Trail))
			} else {
				p.Set("triggerPrice", num(t.Trigger))
			}
		} else {
			p.Set("newClientOrderId", o.Order.ClientID)
			p.Set("newOrderRespType", "RESULT")
		}
	} else if t.Universe == "options" {
		p.Set("clientOrderId", o.Order.ClientID)
		p.Set("newOrderRespType", "RESULT")
		if t.Action == "CLOSE" {
			p.Set("reduceOnly", "true")
		}
	} else {
		p.Set("newClientOrderId", o.Order.ClientID)
		p.Set("newOrderRespType", "FULL")
		if t.conditional() && !o.Triggered {
			if kind == "STOP" {
				kind = "STOP_LOSS"
			} else if kind == "STOP_LIMIT" {
				kind = "STOP_LOSS_LIMIT"
			}
			p.Set("stopPrice", num(t.Trigger))
		}
		if t.Universe == "margin" && t.Borrow {
			if t.Action == "OPEN" {
				p.Set("sideEffectType", "MARGIN_BUY")
				p.Set("autoRepayAtCancel", "true")
			} else {
				p.Set("sideEffectType", "AUTO_REPAY")
			}
		}
	}
	p.Set("type", kind)
	return path, p
}

type fill struct {
	ID, TradeID                     json.Number
	Price, Qty, Commission, OrderID json.Number
	CommissionAsset, Symbol         string
}
type report struct {
	ActualQty, ActualPrice                                                                    json.Number
	Symbol, Side, Status, ClientOrderID, OrigClientOrderID                                    string
	OrderID, OrigQty, Quantity, ExecutedQty, AvgPrice, CumQuote, CumBase, CummulativeQuoteQty json.Number
	Fills                                                                                     []fill
	AlgoStatus, ClientAlgoID                                                                  string
	AlgoID                                                                                    json.Number
	ActualOrderID                                                                             json.RawMessage
}

var unknown = errors.New("回报尚未确认，请查原委托，勿重复提交")

func (o *intent) decode(r report) (string, float64, float64, error) {
	if r.Symbol != o.Order.Symbol || r.Side != o.Order.Side {
		return "", 0, 0, unknown
	}
	if o.algo() && o.ChildID == "" {
		if r.ClientAlgoID != o.Order.ClientID || number(r.AlgoID) <= 0 || o.AlgoID != "" && o.AlgoID != r.AlgoID.String() || number(r.Quantity) != o.Order.Qty {
			return "", 0, 0, unknown
		}
		var child json.Number
		if len(r.ActualOrderID) > 0 && string(r.ActualOrderID) != `""` && string(r.ActualOrderID) != "null" {
			if json.Unmarshal(r.ActualOrderID, &child) != nil {
				return "", 0, 0, unknown
			}
			n, err := child.Int64()
			if err != nil || n < 0 {
				return "", 0, 0, unknown
			}
			if n > 0 {
				o.AlgoID = r.AlgoID.String()
				o.ChildID = child.String()
				return "TRIGGERED", 0, 0, nil
			}
		}
		if !orderreport.ConsistentZero(len(r.Fills), r.ExecutedQty.String(), r.ActualQty.String(), r.ActualPrice.String(), r.AvgPrice.String(), r.CumQuote.String(), r.CumBase.String(), r.CummulativeQuoteQty.String()) {
			return "", 0, 0, unknown
		}
		switch r.AlgoStatus {
		case "NEW", "WORKING", "TRIGGERING":
			o.AlgoID = r.AlgoID.String()
			return "NEW", 0, 0, nil
		case "CANCELED", "EXPIRED", "REJECTED":
			o.AlgoID = r.AlgoID.String()
			return r.AlgoStatus, 0, 0, nil
		default:
			return "", 0, 0, unknown
		}
	}
	id, err := r.OrderID.Int64()
	if err != nil || id < 1 || o.Order.ExchangeID > 0 && o.Order.ExchangeID != id {
		return "", 0, 0, unknown
	}
	if o.ChildID != "" {
		if r.OrderID.String() != o.ChildID {
			return "", 0, 0, unknown
		}
	} else if r.ClientOrderID != o.Order.ClientID && r.OrigClientOrderID != o.Order.ClientID {
		return "", 0, 0, unknown
	}
	expected := o.Order.Qty
	if r.OrigQty != "" && number(r.OrigQty) != expected || r.Quantity != "" && number(r.Quantity) != expected {
		return "", 0, 0, unknown
	}
	status := r.Status
	if status == "CANCELLED" {
		status = "CANCELED"
	}
	if status == "ACCEPTED" {
		status = "NEW"
	}
	qty, err := r.ExecutedQty.Float64()
	if err != nil || qty < o.Order.FilledQty || qty > expected {
		return "", 0, 0, unknown
	}
	switch status {
	case "NEW":
		if qty != 0 {
			return "", 0, 0, unknown
		}
	case "PARTIALLY_FILLED":
		if qty <= 0 || qty >= expected {
			return "", 0, 0, unknown
		}
	default:
		if _, ok := orderreport.TerminalQuantity(status, r.ExecutedQty.String(), expected); !ok {
			return "", 0, 0, unknown
		}
	}
	if qty == 0 {
		if !orderreport.ConsistentZero(len(r.Fills), r.AvgPrice.String(), r.CumQuote.String(), r.CumBase.String(), r.CummulativeQuoteQty.String()) {
			return "", 0, 0, unknown
		}
		o.Order.ExchangeID = id
		return status, 0, 0, nil
	}
	px, ok := o.Info.executionPrice(r, qty)
	if !ok || qty == o.Order.FilledQty && !samePrice(px, o.Order.FilledPx) {
		return "", 0, 0, unknown
	}
	if o.Ticket.limit() && (!orderreport.WithinLimit(o.Order.Side, px, o.Ticket.Price) || !o.fillsWithinLimit(r.Fills)) {
		return "", 0, 0, unknown
	}
	o.Order.ExchangeID = id
	return status, qty, px, nil
}

func (o intent) fillsWithinLimit(rows []fill) bool {
	for _, f := range rows {
		price := number(f.Price)
		if o.Order.Side == "BUY" && price > o.Ticket.Price || o.Order.Side == "SELL" && price < o.Ticket.Price {
			return false
		}
	}
	return true
}

// Allow for rounded exchange averages, never a different fill or direction.
func samePrice(a, b float64) bool {
	return orderreport.SamePrice(a, b)
}

func uniqueFills(rows []fill) bool {
	ids := make(map[json.Number]bool, len(rows))
	for _, v := range rows {
		id := v.TradeID
		if id == "" {
			id = v.ID
		}
		if id == "" {
			continue
		}
		if ids[id] {
			return false
		}
		ids[id] = true
	}
	return true
}

func (i instrument) executionPrice(r report, qty float64) (float64, bool) {
	if !uniqueFills(r.Fills) {
		return 0, false
	}
	var px, filled float64
	for _, f := range r.Fills {
		n, p := number(f.Qty), number(f.Price)
		if !valid(n) || !valid(p) || f.OrderID != "" && f.OrderID != r.OrderID || f.Symbol != "" && f.Symbol != r.Symbol {
			return 0, false
		}
		px = i.avg(filled, px, n, p)
		filled += n
	}
	if len(r.Fills) > 0 && math.Abs(filled-qty) > qty*1e-9 {
		return 0, false
	}
	if !i.Inverse && i.Unit == 1 && r.CumBase == "" {
		return orderreport.LinearPrice(qty, px, r.AvgPrice.String(), r.CumQuote.String(), r.CummulativeQuoteQty.String())
	}
	if r.AvgPrice != "" {
		avg := number(r.AvgPrice)
		if !valid(avg) || px != 0 && !samePrice(px, avg) {
			return 0, false
		}
		if px == 0 {
			px = avg
		}
	}
	// Compare in the units Binance reports. Inverse contracts report
	// cumulative base coins, linear contracts quote currency.
	for _, raw := range []json.Number{r.CumQuote, r.CummulativeQuoteQty} {
		if raw == "" {
			continue
		}
		quote := number(raw)
		if !valid(quote) {
			return 0, false
		}
		if !i.Inverse && px == 0 {
			px = quote / (qty * i.Unit)
		}
		if !samePrice(quote, i.value(qty, px, 1)) {
			return 0, false
		}
	}
	if r.CumBase != "" {
		base := number(r.CumBase)
		if !valid(base) {
			return 0, false
		}
		expected := qty * i.Unit
		if i.Inverse {
			if px == 0 {
				px = expected / base
			}
			expected /= px
		}
		if math.Abs(base-expected) > expected*1e-8+1e-8 {
			return 0, false
		}
	}
	return px, valid(px)
}
func (d *Desk) remote(ctx context.Context, o intent, method string) (*model.Order, error) {
	if o.nativeOCO() {
		return d.remoteOCO(ctx, o, method)
	}
	r, err := d.x.orderRoute(o.Ticket.Universe)
	if err != nil {
		return nil, err
	}
	path, p := o.request(r, method)
	var res report
	err = d.x.call(ctx, o.Ticket.Universe, method, path, p, true, &res)
	if err != nil && method == "POST" && rejected(err) {
		result, saveErr := d.apply(o, "REJECTED", 0, 0, err.Error())
		if saveErr != nil {
			return result, saveErr
		}
		return result, err
	}
	var status string
	var qty, px float64
	if err == nil {
		o.Acknowledged = true
		status, qty, px, err = o.decode(res)
		if err == nil && qty > o.Order.FilledQty && o.Ticket.Action == "OPEN" && o.Ticket.buy() && (o.Ticket.Universe == "spot" || o.Ticket.Universe == "margin") {
			err = d.baseCommission(ctx, &o, res, qty)
		}
	}
	if status == "TRIGGERED" && err == nil {
		if _, e := d.apply(o, status, 0, 0, ""); e != nil {
			return nil, e
		}
		return d.remote(ctx, o, "GET")
	}
	if err != nil {
		if method != "GET" && ctx.Err() == nil {
			return d.remote(ctx, o, "GET")
		}
		result, e := d.apply(o, "UNKNOWN", o.Order.FilledQty, o.Order.FilledPx, err.Error())
		if e != nil {
			return result, e
		}
		return result, fmt.Errorf("%w，%s", unknown, err)
	}
	return d.apply(o, status, qty, px, "")
}

// FULL includes fills. After a lost reply or a resting order, reconcile fees
// against trades for this order before making the base inventory sellable.
func (d *Desk) baseCommission(ctx context.Context, o *intent, r report, qty float64) error {
	rows := r.Fills
	if len(rows) == 0 {
		path := "/api/v3/myTrades"
		p := params(o.Ticket.Symbol)
		p.Set("orderId", r.OrderID.String())
		p.Set("limit", "1000")
		if o.Ticket.Universe == "margin" {
			path = "/sapi/v1/margin/myTrades"
			if o.Ticket.Portfolio {
				path = "/papi/v1/margin/myTrades"
			}
			if o.Ticket.MarginMode == "isolated" {
				p.Set("isIsolated", "TRUE")
			}
		}
		if err := d.x.get(ctx, o.Ticket.Universe, path, p, &rows); err != nil {
			return err
		}
		for _, f := range rows {
			if f.OrderID != r.OrderID || f.Symbol != o.Ticket.Symbol {
				return unknown
			}
		}
	}
	if len(rows) > 0 && len(r.Fills) == 0 {
		hasPrice := false
		for _, v := range rows {
			hasPrice = hasPrice || v.Price != ""
		}
		if !hasPrice && !uniqueFills(rows) {
			return unknown
		}
		if hasPrice {
			r.Fills = rows
			if _, ok := o.Info.executionPrice(r, qty); !ok || o.Ticket.limit() && !o.fillsWithinLimit(rows) {
				return unknown
			}
		}
	}
	var total, fee float64
	for _, f := range rows {
		n, err := f.Commission.Float64()
		if !valid(number(f.Qty)) || err != nil || n < 0 || n > 0 && f.CommissionAsset == "" {
			return unknown
		}
		total += number(f.Qty)
		if f.CommissionAsset == o.Info.Base {
			fee += n
		}
	}
	if math.Abs(total-qty) > 1e-9*qty || fee+1e-12 < o.BaseFee || fee >= qty {
		return unknown
	}
	o.BaseFee = fee
	return nil
}
func (d *Desk) send(ctx context.Context, o intent) (*model.Order, error) {
	if o.Info.expired(o.Ticket.Universe, o.Ticket.Symbol, time.Now()) {
		return d.apply(o, "EXPIRED", o.Order.FilledQty, o.Order.FilledPx, "合约到期")
	}
	if o.strategyEntry() {
		if _, err := d.entryStopped(o); err != nil {
			return d.cancelUnsent(o, err)
		}
	}
	d.emitReservation(&o)
	if err := d.entryPermission(o.Ticket, o.strategyEntry()); err != nil {
		return d.cancelUnsent(o, err)
	}
	if err := o.Signal.CheckEntryTime(time.Now()); err != nil {
		return d.cancelUnsent(o, err)
	}
	return d.entryReport(ctx, o, "POST")
}
func (d *Desk) Cancel(ctx context.Context, mode, id string) (*model.Order, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	return d.cancel(ctx, mode, id)
}
func (d *Desk) cancel(ctx context.Context, mode, id string) (*model.Order, error) {
	if d.x.mode != mode {
		return nil, errors.New("交易环境已变化")
	}
	o, ok := d.claim(id)
	if !ok {
		return nil, errors.New("委托正在核对或已经结束")
	}
	defer d.release(id)
	if d.x.mode == Paper || o.Order.Status == "WAITING" {
		return d.apply(o, "CANCELED", o.Order.FilledQty, o.Order.FilledPx, "")
	}
	return d.remote(ctx, o, "DELETE")
}
func (d *Desk) Query(ctx context.Context, mode, id string) (*model.Order, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	if d.x.mode != mode {
		return nil, errors.New("交易环境已变化")
	}
	o, ok := d.claim(id)
	if !ok {
		d.mu.Lock()
		defer d.mu.Unlock()
		if v, ok := d.s.Pending[id]; ok {
			return &v.Order, nil
		}
		for _, v := range d.s.Recent {
			if v.ClientID == id {
				return &v, nil
			}
		}
		return nil, errors.New("未找到原委托")
	}
	defer d.release(id)
	if d.x.mode != Paper && o.Order.Status != "WAITING" {
		return d.remote(ctx, o, "GET")
	}
	return &o.Order, nil
}
