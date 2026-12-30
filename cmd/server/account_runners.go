package main

import (
	"context"
	"log/slog"
	"sync"

	"binance-trader/internal/api"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/trading"
)

// The selector controls only terminal visibility. Event delivery back to a
// strategy (especially an external exit) always follows the originating desk.
type accountRunners struct {
	accounts        *portfolios.Manager
	hub             *api.Hub
	notifications   *notify.Center
	legacyMode      func() string
	exposureChanges chan struct{}
	byID            sync.Map // account ID -> *liveRunner. No lock held while calling a runner.
}

func (g *accountRunners) currentTargets() []model.ActiveTarget {
	id := "legacy"
	if g.accounts != nil {
		id = g.accounts.Active().ID
	}
	if runner, ok := g.byID.Load(id); ok {
		return runner.(*liveRunner).ActiveTargets()
	}
	return []model.ActiveTarget{}
}

func (g *accountRunners) emit(id, kind string, data any) {
	// A waiting order may publish only an activity. Never wait for the
	// market worker or acquire a second account lock from a desk callback.
	switch kind {
	case "activity", "order", "positionClosed", "settledFill", "trade":
		select {
		case g.exposureChanges <- struct{}{}:
		default:
		}
	}
	if kind == "strategyPositionClosed" || kind == "settledFill" {
		if runner, found := g.byID.Load(id); found {
			r := runner.(*liveRunner)
			switch fact := data.(type) {
			case model.StrategyClose:
				r.queueStrategyClose(fact)
			case model.SettledFill:
				r.queueFill(fact)
			}
		}
		return
	}
	if g.notifications != nil {
		g.publishActivity(id, kind, data)
	}
	switch kind {
	case "positionClosed":
		if sym, ok := data.(string); ok {
			if r, found := g.byID.Load(id); found {
				r.(*liveRunner).OnPositionClosed(sym)
			}
		}
		return
	case "position":
		kind = "positions"
	case "status":
		kind, data = "statusPing", nil
	case "order", "trade", "audit", "signal", "signalRejected", "activeTargets":
	default:
		return
	}
	if g.accounts == nil {
		g.hub.BroadcastEvent(kind, data)
		return
	}
	selected := g.accounts.Active()
	if selected.ID == id {
		g.hub.BroadcastAccountEvent(selected.Revision, kind, data)
	}
}

func (g *accountRunners) start(ctx context.Context, session *portfolios.Session, r *liveRunner) func() {
	id := session.ID
	r.accountID, r.accountMode = id, session.Mode
	r.markSignal = session.Signals.Mark
	r.publish = func(kind string, v any) { g.emit(id, kind, v) }
	g.byID.Store(id, r)
	if session.Mode == trading.Live {
		slog.Warn("账户实盘运行中，签名委托将使用真实资金", "account", id)
	}
	slog.Info("启动账户策略与持仓监控", "account", id, "mode", session.Mode)
	drain := make(chan struct{})
	var tasks sync.WaitGroup
	tasks.Add(2)
	go func() { defer tasks.Done(); session.Desk.RunUntil(ctx, drain) }()
	go func() { defer tasks.Done(); r.runUntil(ctx, drain) }()
	return func() {
		r.stopping.Store(true)
		close(drain)
		tasks.Wait()
		r.drainSettledMemory()
		g.byID.CompareAndDelete(id, r)
		slog.Info("账户策略与持仓监控已停止", "account", id, "mode", session.Mode)
	}
}
