package execution

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/orderreport"
)

func orderActivityKey(id, status string, qty float64) string {
	return fmt.Sprintf("%s/%s/%g", id, status, qty)
}

// OrderActivity projects a verified order transition from either execution
// path. Quantities are cumulative, even on cancellation or expiry. Never
// forward raw exchange errors or free-form order reasons to a notification.
func OrderActivity(o model.Order, action string, owner model.Signal) model.Activity {
	a := model.Activity{
		Key:      orderActivityKey(o.ClientID, o.Status, o.FilledQty),
		Universe: o.Universe, Mode: o.Mode, Symbol: o.Symbol, Side: o.Side,
		Action: action, ClientID: o.ClientID, Status: o.Status,
		StrategyID: owner.StrategyID, StrategyName: owner.StrategyName, RuleID: owner.RuleID,
		Qty: o.Qty, FilledQty: o.FilledQty, Price: o.Price, TS: o.UpdateTS,
	}
	if a.TS.IsZero() {
		a.TS = time.Now()
	}
	if o.FilledQty > 0 {
		a.Price = o.FilledPx
	}
	switch o.Status {
	case "SUBMITTING":
		a.Kind = "order.submitting"
	case "WAITING", "NEW", "TRIGGERED":
		a.Kind = "order.accepted"
	case "PARTIALLY_FILLED":
		a.Kind = "order.partial"
	case "FILLED":
		a.Kind = "order.filled"
	case "CANCELED", "EXPIRED", "EXPIRED_IN_MATCH":
		a.Kind = "order.cancelled"
	case "REJECTED":
		a.Kind = "order.rejected"
	case "UNKNOWN":
		a.Kind = "order.unknown"
	}
	switch {
	case o.Status == "UNKNOWN":
		a.Reason = "请核对原委托，勿重复提交"
	case o.Status == "WAITING":
		a.Reason = "本地条件单等待触发"
	case o.Status == "TRIGGERED":
		a.Reason = "交易所条件单已触发"
	case action == "OPEN" && owner.StrategyID != "":
		a.Reason = "策略开仓"
	case action == "OPEN" || o.Reason == "手动委托" || o.Reason == "手动平仓":
		a.Reason = "手动委托"
	case o.Reason == "紧急全平":
		a.Reason = "紧急全平"
	case strings.HasPrefix(o.Reason, "全局止盈"):
		a.Reason = "全局止盈"
	case strings.HasPrefix(o.Reason, "全局止损"):
		a.Reason = "全局止损"
	case strings.HasPrefix(o.Reason, "全局移动止损"), o.Reason == "全局跟踪止损":
		a.Reason = "全局跟踪止损"
	case strings.HasPrefix(o.Reason, "策略分批止盈"):
		a.Reason = "策略分批止盈"
	case strings.HasPrefix(o.Reason, "策略退出"):
		a.Reason = "策略退出"
	case strings.HasPrefix(o.Reason, "后台策略退出"):
		a.Reason = "后台策略退出"
	}
	return a
}

// OrderActivities projects a new fill and a cancelled remainder together.
// Keep the exchange status on both notices. A cancellation at an already
// booked cumulative quantity has no new fill to announce.
func OrderActivities(a model.Activity, previousQty float64) []model.Activity {
	if a.Kind == "order.cancelled" && a.FilledQty > previousQty {
		fill := a
		fill.Kind = "order.partial"
		fillStatus := "PARTIALLY_FILLED"
		if fill.FilledQty == fill.Qty {
			fill.Kind = "order.filled"
			fillStatus = "FILLED"
		}
		fill.Key = orderActivityKey(fill.ClientID, fillStatus, fill.FilledQty)
		return []model.Activity{fill, a}
	}
	return []model.Activity{a}
}

// JournalOrder carries the exact live projections on a storage-only copy.
// Give each current fact a binding shared with its later callback and any
// retry. Earlier submissions and triggers keep their original bindings.
func JournalOrder(o model.Order, prior, current []model.Activity) model.Order {
	for i := range current {
		if current[i].Original == nil {
			current[i].Original = &model.ActivityPublication{CaptureFirst: true}
		}
	}
	if len(prior)+len(current) > 0 {
		facts := slices.Concat(prior, current)
		o.JournalActivities = &facts
	}
	return o
}

// Capture the original strategy while the position still exists, also for a
// delayed lookup after restart. Never attach a position to an opening order.
func (m *Manager) orderOwnerLocked(in model.OrderIntent) model.Signal {
	if p := m.positions[in.Symbol]; in.Kind != "OPEN" && p != nil {
		return model.Signal{StrategyID: p.StrategyID, StrategyName: p.StrategyName, RuleID: p.RuleID}
	}
	return in.Signal
}

func intentActivity(in model.OrderIntent, owner model.Signal, o model.Order) model.Activity {
	action := "CLOSE"
	if in.Kind == "OPEN" {
		action = "OPEN"
	}
	o.ClientID, o.Symbol, o.Mode, o.Universe = in.ClientID, in.Symbol, in.Mode, in.Universe
	o.Side, o.Qty, o.Price, o.Reason = in.Side, in.Qty, in.RefPrice, in.Reason
	if in.LimitPrice > 0 {
		o.Price = in.LimitPrice
	}
	a := OrderActivity(o, action, owner)
	if in.Kind == "IMPORT" {
		a.Reason = "补记交易所已成交的退出委托"
		a.TS = in.TS
	}
	return a
}

// Protective orders are contingent. Announce each actual exchange receipt
// under its own ID, never a sale when merely installing protection.
func protectionActivity(p model.Position, market, id, status string) model.Activity {
	o := model.Order{ClientID: id, Universe: market, Mode: "live", Symbol: p.Symbol, Side: "SELL", Qty: p.Qty, Status: status}
	if p.Side == "SHORT" {
		o.Side = "BUY"
	}
	reason := "交易所止盈止损保护单组"
	switch id {
	case p.EntryClientID + "-0":
		o.Price, reason = p.TPPrice, "交易所止盈保护单"
	case p.EntryClientID + "-1":
		o.Price, reason = p.SLPrice, "交易所止损保护单"
	}
	a := OrderActivity(o, "CLOSE", model.Signal{})
	if a.Reason != "" {
		reason += "，" + a.Reason
	}
	a.Reason = reason
	return a
}

// Collect synchronously per call so callbacks cannot delay the second leg
// or report the protection before the fill it belongs to.
func (m *Manager) placeProtection(ctx context.Context, p model.Position) ([]model.Activity, error) {
	b, ok := m.broker.(*BinanceBroker)
	if !ok {
		return nil, m.broker.PlaceTPSL(ctx, p)
	}
	var notices []model.Activity
	err := b.placeTPSL(ctx, p, func(id string, err error) {
		status := "NEW"
		if err != nil {
			status = "UNKNOWN"
			if e, ok := err.(*exchangeError); ok && orderreport.DefinitiveRejection(e.status, e.code) {
				status = "REJECTED"
			}
		}
		notices = append(notices, protectionActivity(p, b.cfg.Market.Universe, id, status))
	})
	return notices, err
}
