package trading

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/model"
)

var unresolved = errors.New("无法排除交易所已受理或成交，保留原委托，请核对订单和成交明细")

// Only unacknowledged submissions can be investigated as a missing POST.
// Never interpret a timeout, an empty lookup or a single -2013 as a rejection.
func (o intent) canReview(now time.Time) bool {
	if o.Ticket.Mode == Paper || o.Acknowledged || o.Order.FilledQty != 0 || o.Order.ExchangeID != 0 ||
		o.AlgoID != "" || o.ChildID != "" || (o.Order.Status != "UNKNOWN" && o.Order.Status != "SUBMITTING") {
		return false
	}
	at := o.submissionTime()
	return !at.IsZero() && now.Sub(at) >= time.Minute && now.Sub(at) < 7*24*time.Hour
}
func (o intent) submissionTime() time.Time {
	// Pre-upgrade ordinary orders were dispatched at creation time.
	if o.SubmittedAt.IsZero() && !o.Triggered {
		return o.Order.TS
	}
	return o.SubmittedAt
}

func (x *exchange) absent(ctx context.Context, o intent, r route) bool {
	suffixes := []string{""}
	if o.nativeOCO() {
		suffixes = []string{"P", "S"}
	}
	for _, suffix := range suffixes {
		original := o
		original.Order.ClientID += suffix
		path, p := original.request(r, "GET")
		var res json.RawMessage
		err := x.get(ctx, o.Ticket.Universe, path, p, &res)
		var e exchangeError
		if !errors.As(err, &e) || e.status != 400 || e.code != -2013 {
			return false
		}
	}
	return true
}

func (o intent) historyPaths(r route) []string {
	base := strings.TrimSuffix(r.order, "/order")
	orders, trades := base+"/allOrders", base+"/userTrades"
	switch o.Ticket.Universe {
	case "spot", "margin":
		trades = base + "/myTrades"
	case "options":
		orders = base + "/historyOrders"
	}
	paths := []string{orders, trades}
	if o.algo() {
		if o.Ticket.Portfolio {
			base += "/algo"
		}
		paths = append(paths, base+"/allAlgoOrders")
	}
	return paths
}

func (x *exchange) emptyHistory(ctx context.Context, o intent, r route) bool {
	// Narrow time range around the signed send (recvWindow is 5 seconds).
	// Any activity for this symbol, even unrelated, precludes automated proof.
	at := o.submissionTime()
	for _, path := range o.historyPaths(r) {
		p := params(o.Ticket.Symbol)
		p.Set("startTime", strconv.FormatInt(at.Add(-10*time.Second).UnixMilli(), 10))
		p.Set("endTime", strconv.FormatInt(at.Add(30*time.Second).UnixMilli(), 10))
		if o.Ticket.MarginMode == "isolated" {
			p.Set("isIsolated", "TRUE")
		}
		var rows []json.RawMessage
		if err := x.get(ctx, o.Ticket.Universe, path, p, &rows); err != nil || rows == nil || len(rows) > 0 {
			return false
		}
	}
	return true
}

// ReconcileMissing is a deliberate operator action, never a polling fallback.
// Only signed reads are allowed. Retain the manual halt across restart.
func (d *Desk) ReconcileMissing(ctx context.Context, mode, id, confirm string) (*model.Order, error) {
	if mode == Paper || mode != d.x.mode || confirm != mode+"-MISSING-"+id {
		return nil, errors.New("请确认当前环境及已人工核对的原委托编号")
	}
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	o, ok := d.claim(id)
	if !ok {
		return nil, errors.New("原委托正在核对或已经结束")
	}
	defer d.release(id)
	if !o.canReview(time.Now()) {
		return nil, unresolved
	}
	rt, err := d.x.orderRoute(o.Ticket.Universe)
	if err != nil {
		return nil, err
	}
	if !d.x.absent(ctx, o, rt) || !d.x.emptyHistory(ctx, o, rt) || !d.x.absent(ctx, o, rt) || ctx.Err() != nil {
		return nil, unresolved
	}
	d.mu.Lock()
	if d.s.Locks["storage"] != "" {
		d.mu.Unlock()
		return nil, unresolved
	}
	d.haltEpoch++
	d.s.Locks["manual"] = "已核对未送达委托，恢复前请再次核对账户"
	owner := d.orderOwnerLocked(o)
	d.mu.Unlock()
	const reason = "人工核对未送达，原编号两次查无订单且提交时段无订单及成交记录"
	const status = "EXPIRED"
	a := o.orderActivity(owner)
	a.Kind, a.Key, a.Reason, a.Status = "order.reconciled", id+"/reconciled", reason, status
	result, err := d.applyReport(o, status, 0, 0, reason, &a)
	if err == nil {
		d.RecordAudit(model.AuditEvent{Kind: "ORDER_RECONCILED", Universe: o.Ticket.Universe, Symbol: o.Ticket.Symbol, Reason: reason + " " + id})
		d.emit("activity", a)
	}
	return result, err
}
