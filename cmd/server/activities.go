package main

import (
	"fmt"
	"strconv"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/strategyx"
)

// Project business facts before the terminal's foreground filter. Never use
// the selected account, switch revision or a browser connection for routing.
func (g *accountRunners) publishActivity(id, kind string, data any) {
	a, ok := projectActivity(kind, data)
	if !ok {
		return
	}
	g.notifications.Publish(id, g.withMode(id, a))
}

func (g *accountRunners) withMode(id string, a model.Activity) model.Activity {
	if a.Mode == "" {
		if r, found := g.byID.Load(id); found {
			a.Mode = r.(*liveRunner).accountMode
		}
		if id == "legacy" && g.legacyMode != nil {
			a.Mode = g.legacyMode()
		}
	}
	return a
}

// Use the same safe projection and identity as live publication. An order
// row alone cannot identify transitions (including partial fills).
func (g *accountRunners) journalAnnotation(id string, record any) []byte {
	var kind string
	var events []model.Activity
	switch v := record.(type) {
	case model.Order:
		if v.JournalActivities == nil {
			return nil
		}
		events = *v.JournalActivities
	case model.Signal:
		kind = "signal"
	case model.TradeRecord:
		kind = "trade"
	case model.AuditEvent:
		kind = "audit"
		if v.JournalActivities != nil {
			events = *v.JournalActivities
		}
	default:
		return nil
	}
	facts := make([]model.Activity, 0, len(events)+1)
	for _, a := range events {
		facts = append(facts, g.withMode(id, a))
	}
	if a, ok := projectActivity(kind, record); ok {
		facts = append(facts, g.withMode(id, a))
	}
	return g.notifications.Capture(id, facts...)
}

func signalActivity(s model.Signal) model.Activity {
	return model.Activity{Kind: "strategy.entry", Key: fmt.Sprintf("%d/%d", s.StrategyVersion, s.TS.UnixNano()), Mode: s.JournalMode, Universe: s.Universe, Symbol: s.Symbol,
		StrategyID: s.StrategyID, StrategyName: s.StrategyName, RuleID: s.RuleID, Price: s.Price, Side: s.Side, Action: "OPEN", TS: s.TS, Reason: string(s.Type)}
}

func projectActivity(kind string, data any) (model.Activity, bool) {
	switch kind {
	case "activity":
		a, ok := data.(model.Activity)
		return a, ok
	case "signal":
		if s, ok := data.(model.Signal); ok {
			a := signalActivity(s)
			a.Original = s.Publication
			return a, true
		}
	case "trade":
		if t, ok := data.(model.TradeRecord); ok {
			return model.Activity{Original: t.Publication, Kind: "trade.settled", Key: fmt.Sprintf("%d/%d", t.ID, t.ExitTS.UnixNano()), Mode: t.Mode, Symbol: t.Symbol, Universe: t.Universe, Side: t.Side,
				StrategyID: t.StrategyID, StrategyName: t.StrategyName, RuleID: t.RuleID, Qty: t.Qty, Price: t.ExitPrice, PnL: t.NetPnL, Action: "CLOSE", TS: t.ExitTS}, true
		}
	case "audit":
		ev, ok := data.(model.AuditEvent)
		if !ok {
			return model.Activity{}, false
		}
		key := ev.ObservationKey
		if key == "" {
			key = fmt.Sprintf("%d/%d", ev.ID, ev.TS.UnixNano())
		}
		a := model.Activity{Original: ev.Publication, Key: key, TS: ev.TS, Mode: ev.JournalMode, Universe: ev.Universe, Symbol: ev.Symbol, Side: ev.Side, StrategyID: ev.StrategyID,
			RuleID: ev.RuleID, Price: ev.Price, Qty: ev.Qty, PnL: ev.PnL}
		// Do not forward free-form audit detail, API errors or P2P counterparties.
		switch ev.Kind {
		case "ACTIVATED":
			a.Kind = "strategy.activated"
		case "ARMED":
			a.Kind = "strategy.armed"
		case "STRATEGY_WARNING":
			a.Kind = "strategy.warning"
			a.Reason = "请检查策略数据与计算留痕"
		case "DRAWDOWN_RESET":
			a.Kind = "risk.reset"
		case "SETTLEMENT":
			a.Kind = "trade.expiry"
			a.Action = "CLOSE"
			a.Status = ev.Kind
		default:
			return model.Activity{}, false
		}
		return a, true
	}
	return model.Activity{}, false
}

func (r *liveRunner) suppressed(sess *liveSession, def *strategyx.Strategy, e strategyx.Event, why string) {
	if r.publish == nil {
		return
	}
	// A blocked match must not allocate a signal ID or create a trade.
	s := entrySignal(def, sess, e)
	r.unsubmitted(s, why)
}
func (r *liveRunner) unsubmitted(s model.Signal, why string) {
	if r.publish == nil {
		return
	}
	a := signalActivity(s)
	a.Reason = why
	a.Status = "未提交"
	r.publish("activity", a)
	r.skipped(s, why)
}
func (r *liveRunner) skipped(s model.Signal, why string) {
	if r.publish == nil {
		return
	}
	a := signalActivity(s)
	a.Kind, a.Reason = "strategy.skipped", why
	r.publish("activity", a)
}

func (r *liveRunner) exitActivity(p model.Position, e strategyx.Event, failed bool) *model.Activity {
	if r.publish == nil {
		return nil
	}
	a := execution.StrategyExitActivity(p, e, failed)
	a.Original = new(model.ActivityPublication)
	r.publish("activity", a)
	return &a
}

func exitFacts(trigger, failed *model.Activity) *[]model.Activity {
	if trigger == nil || failed == nil {
		return nil
	}
	return &[]model.Activity{*trigger, *failed}
}

// Sample the backend monitoring loop, never HTTP reads. Compare each check
// independently so a persistent warning is not sent once per second.
type activityWatch struct {
	previous map[string]model.Status
	publish  func(string, model.Activity)
}

func newActivityWatch(c *notify.Center) *activityWatch { return &activityWatch{publish: c.Publish} }
func (w *activityWatch) observe(rows []model.Status) {
	current := make(map[string]model.Status, len(rows))
	for _, s := range rows {
		id := s.AccountID
		if id == "" {
			id = "legacy"
		}
		prior := w.previous[id]
		// Risk follows the account, but a new feed has no recovery history.
		if prior.Universe != s.Universe || prior.FeedMode != s.FeedMode {
			prior.Health.Tick, prior.Health.Weight, prior.FeedStatus = "", "", ""
		}
		// An in-flight order alone is not a risk event. It also cannot
		// establish that a previously halted account is ready to resume.
		if s.Halted && s.RiskCause == "" {
			s.RiskCause = prior.RiskCause
		}
		if prior.FeedStatus == "reconnecting" && s.FeedStatus == "connecting" {
			s.FeedStatus = prior.FeedStatus
		}
		current[id] = s
		send := func(kind, reason, status string) {
			now := time.Now()
			w.publish(id, model.Activity{Kind: kind, Key: reason + "/" + strconv.FormatInt(now.UnixNano(), 10), Mode: s.ExecMode, Universe: s.Universe, Reason: reason, Status: status, TS: now})
		}
		switch {
		case s.EmergencyHalted && !prior.EmergencyHalted:
			send("risk.emergency", "请核对残仓、未决委托与外部负债", "")
		case s.Halted && s.RiskCause != "" && prior.RiskCause != s.RiskCause:
			send("risk.halted", s.RiskCause, "")
		case !s.Halted && prior.RiskCause != "":
			send("risk.resumed", "已解除停开限制，开仓仍需核对交易条件", "")
		}
		change := func(group, check, before, after string) {
			if before == after {
				return
			}
			if after == "" {
				send(group+".recovered", check, "")
			} else {
				send(group+".warning", check, after)
			}
		}
		change("risk", "持仓数量 "+strconv.Itoa(s.OpenPositions), prior.Health.Positions, s.Health.Positions)
		change("risk", fmt.Sprintf("当日损益 %g USDT，日亏限额 %g USDT", s.DailyPnL, s.DailyLossLimit), prior.Health.DailyLoss, s.Health.DailyLoss)
		change("risk", "请核对单笔限额与日初权益", prior.BudgetWarning, s.BudgetWarning)
		change("market", fmt.Sprintf("行情延迟 %d ms", s.LastTickAgeMs), prior.Health.Tick, s.Health.Tick)
		change("market", fmt.Sprintf("行情请求权重 %d/%d", s.WeightPerMin, s.WeightLimit), prior.Health.Weight, s.Health.Weight)
		if s.FeedStatus == "reconnecting" && prior.FeedStatus != "reconnecting" {
			send("market.warning", "行情连接中断，正在重连", "")
		} else if s.FeedStatus == "connected" && prior.FeedStatus == "reconnecting" {
			send("market.recovered", "行情连接已恢复", "")
		}
	}
	w.previous = current
}
