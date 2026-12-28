package trading

import (
	"context"
	"net/url"

	"binance-trader/internal/model"
)

// Both child IDs are deterministic, including after a lost POST or restart.
// Reading the list status alone cannot establish how much actually traded.
func (o intent) nativeOCO() bool {
	return o.Ticket.Type == "OCO" && o.Ticket.Mode != Paper && (o.Ticket.Universe == "spot" || o.Ticket.Universe == "margin")
}
func (o intent) listRequest(method string) (string, url.Values) {
	t, id := o.Ticket, o.Order.ClientID
	p := params(t.Symbol)
	p.Set("listClientOrderId", id)
	path := "/api/v3/orderList"
	if t.Universe == "margin" {
		path = "/sapi/v1/margin/orderList"
		if t.Portfolio {
			path = "/papi/v1/margin/orderList"
		}
		if t.MarginMode == "isolated" {
			p.Set("isIsolated", "TRUE")
		}
	}
	if method == "DELETE" {
		return path, p
	}
	p.Set("side", o.Order.Side)
	p.Set("quantity", num(o.Order.Qty))
	if t.Universe == "margin" {
		p.Set("limitClientOrderId", id+"P")
		p.Set("stopClientOrderId", id+"S")
		p.Set("price", num(t.Price))
		p.Set("stopPrice", num(t.Trigger))
		if t.Borrow {
			p.Set("sideEffectType", "AUTO_REPAY")
		}
		if t.Portfolio {
			return "/papi/v1/margin/order/oco", p
		}
		return "/sapi/v1/margin/order/oco", p
	}
	p.Set("aboveType", "LIMIT_MAKER")
	p.Set("abovePrice", num(t.Price))
	p.Set("aboveClientOrderId", id+"P")
	p.Set("belowType", "STOP_LOSS")
	p.Set("belowStopPrice", num(t.Trigger))
	p.Set("belowClientOrderId", id+"S")
	return path + "/oco", p
}
func (d *Desk) remoteOCO(ctx context.Context, o intent, method string) (*model.Order, error) {
	u := o.Ticket.Universe
	if method != "GET" {
		path, p := o.listRequest(method)
		var ack struct{ ListClientOrderID string }
		err := d.x.call(ctx, u, method, path, p, true, &ack)
		if err == nil {
			o.Acknowledged = true
		}
		if method == "POST" && rejected(err) {
			result, e := d.apply(o, "REJECTED", 0, 0, err.Error())
			if e != nil {
				return result, e
			}
			return result, err
		}
	}
	unconfirmed := func() (*model.Order, error) {
		v, err := d.apply(o, "UNKNOWN", o.Order.FilledQty, o.Order.FilledPx, unknown.Error())
		if err != nil {
			return v, err
		}
		return v, unknown
	}
	working := false
	qty, avg := 0.0, 0.0
	for _, suffix := range []string{"P", "S"} {
		child := o
		child.Order.ClientID += suffix
		if suffix == "P" {
			child.Ticket.Type = "LIMIT"
		}
		child.Order.FilledQty = 0
		child.Order.FilledPx = 0
		rt, err := d.x.orderRoute(u)
		if err != nil {
			return unconfirmed()
		}
		path, p := child.request(rt, "GET")
		var res report
		if d.x.get(ctx, u, path, p, &res) != nil {
			return unconfirmed()
		}
		o.Acknowledged = true
		status, q, px, err := child.decode(res)
		if err != nil {
			return unconfirmed()
		}
		if active(status) {
			working = true
		}
		if q > 0 {
			avg = o.Info.avg(qty, avg, q, px)
			qty += q
		}
	}
	if qty > o.Order.Qty || qty < o.Order.FilledQty || qty == o.Order.Qty && working {
		return unconfirmed()
	}
	status := "CANCELED"
	if qty == o.Order.Qty {
		status = "FILLED"
	} else if working {
		status = "NEW"
		if qty > 0 {
			status = "PARTIALLY_FILLED"
		}
	}
	return d.apply(o, status, qty, avg, "")
}
