package main

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

type strategyManager interface {
	api.TradeManager
	WithTrackedSymbols(func(map[string]float64))
	RecordSignal(model.Signal) error
	RecordAudit(model.AuditEvent)
	Equity() float64
	Halted() bool
	OpenFromSignalWithSize(context.Context, model.Signal, float64) (*model.Order, error)
}

// liveRunner 实盘策略运行器：装载已启用策略 × 作用域币种，各（策略×币种）一个会话。
// 每会话自维护已收盘 K 线缓冲（策略周期），仅在新收盘 bar 到达时用 strategyx 纯函数
// 状态机评估一次；事件经现有 Manager 执行通道落单（开仓/全平/分批平），
// 与回测共用同一评估核心（docs/STRATEGY_DESIGN.md `9）。
type liveRunner struct {
	accountID    string
	accountMode  string
	publish      func(string, any)
	markSignal   func(model.Signal, time.Time)
	orders       sync.WaitGroup
	eng          *market.Engine
	mgr          strategyManager
	st           store.Store
	hub          *api.Hub
	nt           *notify.Notifier
	cfgMgr       *config.Manager
	stratStore   strategyx.StrategyStore
	marketSource func() (strategyRoute, api.KlinesFetcher)
	now          func() time.Time // wall clock for determining completed primary candles
	references   liveMarket
	sessionEpoch uint64

	mu           sync.Mutex
	sessions     map[string]*liveSession
	sigSeq       atomic.Int64
	reloadLogKey string // 上次 reload 日志指纹（会话集合未变时不重复打日志，5s 对账太频繁）
	activeLogKey string // 上次推送活跃目标池的指纹（无变化时不重复推送 WS）
}

type liveSession struct {
	entryID         string     // 当前仓位的开仓编号，异步退出不能认领同名新仓
	universe        string     // session bars and signals must stay in their source market
	mu              sync.Mutex // 保护 state 与 candles 的并发确认（执行 goroutine 回写成交）
	def             *strategyx.Strategy
	engine          *strategyx.Engine
	state           *strategyx.State
	candles         []model.Candle // 已收盘 bar（策略周期），追加式缓冲
	lastEvalTS      int64
	lastEvalWarning string
	alignEntry      bool // one-time alignment after a fill or ledger restoration
	exitOnly        bool
	inFlightEntry   bool // 避免异步开仓在途时跨分钟 bar 重复触发信号
}

func newLiveRunner(eng *market.Engine, mgr strategyManager, st store.Store, hub *api.Hub, nt *notify.Notifier, cfgMgr *config.Manager, stratStore strategyx.StrategyStore) *liveRunner {
	r := &liveRunner{
		eng: eng, mgr: mgr, st: st, hub: hub, nt: nt, cfgMgr: cfgMgr,
		stratStore: stratStore, sessions: map[string]*liveSession{}, now: time.Now,
	}
	// 信号序号种子：同订单序号，重启后从历史最大信号 ID 继续，避免 ID 与历史信号重复。
	if st != nil {
		var maxID int64
		for _, s := range st.LoadRecentSignals(0) {
			if s.ID > maxID {
				maxID = s.ID
			}
		}
		r.sigSeq.Store(maxID)
		if maxID > 0 {
			slog.Debug("signal id sequence seeded from history", "maxId", maxID)
		}
	}
	return r
}

func (r *liveRunner) dispatch(job func()) {
	r.orders.Add(1)
	go func() { defer r.orders.Done(); job() }()
}

func (r *liveRunner) broadcast(kind string, data any) {
	if r.publish != nil {
		r.publish(kind, data)
	} else if r.hub != nil {
		r.hub.BroadcastEvent(kind, data)
	}
}

func (r *liveRunner) notifySignal(title, message string) {
	if r.accountID != "" {
		message = fmt.Sprintf("[%s %s] %s", r.accountMode, r.accountID, message)
	}
	r.nt.SendAsync(title, message)
}

func (r *liveRunner) run(ctx context.Context) {
	r.runUntil(ctx, nil)
}

func (r *liveRunner) runUntil(ctx context.Context, stop <-chan struct{}) {
	defer r.orders.Wait()
	r.reload()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	ticks := 0
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			ticks++
			if ticks%5 == 0 {
				r.reload() // 策略增删/启停每 5s 对账一次
			}
			r.tickAll(ctx)
		}
	}
}

// ActiveTargets 返回当前所有处于 ACTIVE（异动激活期）/ ARMED（观察确认期）/ IN_POSITION（持仓中）的策略标的。
func (r *liveRunner) ActiveTargets() []model.ActiveTarget {
	universe := r.cfgMgr.Get().Market.Universe
	posMap := map[string]model.Position{}
	if r.mgr != nil {
		for _, p := range r.mgr.Positions() {
			if p.Universe != "" && p.Universe != universe {
				continue
			}
			posMap[p.Symbol] = p
		}
	}
	r.mu.Lock()
	sessions := make([]*liveSession, 0, len(r.sessions))
	for _, s := range r.sessions {
		if s.universe != "" && s.universe != universe {
			continue
		}
		sessions = append(sessions, s)
	}
	r.mu.Unlock()

	out := make([]model.ActiveTarget, 0)
	for _, sess := range sessions {
		sess.mu.Lock()
		def := sess.def
		st := sess.state
		phase := st.Phase()
		if phase == "IDLE" {
			sess.mu.Unlock()
			continue
		}
		if phase == "ACTIVE" && def.Activation == nil {
			sess.mu.Unlock()
			continue
		}
		sym := st.Symbol
		remainBars := 0
		if def.Activation != nil && st.ActiveUntilIdx >= 0 && st.LastEvalIdx >= 0 {
			remainBars = st.ActiveUntilIdx - st.LastEvalIdx
			if remainBars < 0 {
				remainBars = 0
			}
		}
		actAt := st.ActivatedAt
		trigPx := st.ActivatedPrice
		waiting := ""
		if a := st.Armed; a != nil {
			remaining := max(0, a.ExpireIdx-st.LastEvalIdx)
			label := a.StageName
			if label == "" {
				label = a.RuleID
			}
			waiting = fmt.Sprintf("确认 %d/%d · %s · 余 %d 根", a.StageIdx+1, a.StageCount, label, remaining)
			if a.Next() != nil {
				waiting += " · 另有规则观察中"
			}
			if actAt == 0 && st.Position == nil && a.ArmedIdx >= 0 && a.ArmedIdx < len(sess.candles) {
				bar := sess.candles[a.ArmedIdx]
				actAt, trigPx = bar.TS, bar.Close
			}
		}
		var posSide string
		var posPnLPct float64
		if st.Position != nil {
			posSide = st.Position.Side
			if actAt == 0 {
				actAt = st.Position.EntryTime
			}
			if trigPx == 0 {
				trigPx = st.Position.EntryPrice
			}
		}
		sess.mu.Unlock()

		curPx, _ := r.eng.Price(sym)
		if p, ok := posMap[sym]; ok && (p.StrategyID == def.ID || (phase == "IN_POSITION" && p.StrategyID == "")) {
			if p.CurrentPrice > 0 {
				curPx = p.CurrentPrice
			}
			posSide = p.Side
			posPnLPct = p.UnrealizedPct
		}
		chgPct := 0.0
		if trigPx > 0 && curPx > 0 {
			chgPct = (curPx - trigPx) / trigPx * 100
		}
		mins := strategyx.IntervalMinutes(def.Timeframe)
		if mins <= 0 {
			mins = 1
		}
		var activatedTime, expiresTime time.Time
		if actAt > 0 {
			activatedTime = time.Unix(actAt, 0)
			if remainBars > 0 {
				expiresTime = time.Now().Add(time.Duration(remainBars*mins) * time.Minute)
			}
		}
		reason := "策略监控中"
		switch phase {
		case "IN_POSITION":
			reason = fmt.Sprintf("持仓中 (%s)", posSide)
			if waiting != "" {
				reason = "反向" + waiting
			}
		case "ARMED":
			reason = waiting
		case "ACTIVE":
			reason = fmt.Sprintf("异动激活 · 剩余 %d 根 (%s)", remainBars, def.Timeframe)
		}
		out = append(out, model.ActiveTarget{
			StrategyID:       def.ID,
			StrategyName:     def.Name,
			Timeframe:        def.Timeframe,
			Symbol:           sym,
			Phase:            phase,
			ActivatedAt:      activatedTime,
			ExpiresAt:        expiresTime,
			RemainBars:       remainBars,
			TriggerPrice:     trigPx,
			CurrentPrice:     curPx,
			ChangeFromActPct: chgPct,
			PositionSide:     posSide,
			PositionPnLPct:   posPnLPct,
			Reason:           reason,
		})
	}
	phaseRank := func(ph string) int {
		switch ph {
		case "IN_POSITION":
			return 0
		case "ARMED":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := phaseRank(out[i].Phase), phaseRank(out[j].Phase)
		if ri != rj {
			return ri < rj
		}
		if out[i].RemainBars != out[j].RemainBars {
			return out[i].RemainBars > out[j].RemainBars
		}
		return out[i].Symbol < out[j].Symbol
	})
	return out
}

func (r *liveRunner) broadcastActiveIfChanged() {
	if r.hub == nil && r.publish == nil {
		return
	}
	targets := r.ActiveTargets()
	var b strings.Builder
	for _, t := range targets {
		fmt.Fprintf(&b, "%s|%s|%s|%d|%.4f|%q;", t.StrategyID, t.Symbol, t.Phase, t.RemainBars, t.PositionPnLPct, t.Reason)
	}
	key := b.String()
	r.mu.Lock()
	changed := key != r.activeLogKey
	if changed {
		r.activeLogKey = key
	}
	r.mu.Unlock()
	if changed {
		r.broadcast("activeTargets", targets)
	}
}

// OnPositionClosed 当某币种持仓被外部路径（手动平仓、紧急全平、全局止盈止损）平掉时，
// 同步清理对应策略会话的本地持仓状态，防止出现幽灵反手或后续无法入场。
func (r *liveRunner) OnPositionClosed(symbol string) {
	universe := r.cfgMgr.Get().Market.Universe
	r.mu.Lock()
	var matched []*liveSession
	for _, sess := range r.sessions {
		if sess.state.Symbol == symbol && (sess.universe == "" || sess.universe == universe) {
			matched = append(matched, sess)
		}
	}
	r.mu.Unlock()
	for _, sess := range matched {
		sess.mu.Lock()
		if sess.state.Position != nil {
			sess.state.ConfirmExit()
		}
		sess.mu.Unlock()
	}
	r.broadcastActiveIfChanged()
}

func (r *liveRunner) tickAll(ctx context.Context) {
	r.mu.Lock()
	sessions := make([]*liveSession, 0, len(r.sessions))
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()
	r.tickSessions(ctx, sessions)
	r.broadcastActiveIfChanged()
}

// 只有快照实际提供的字段可用于比较。有效零值与未收到过报价不同。
func strategyExtras(s model.Snapshot) map[string]float64 {
	extra := map[string]float64{}
	if s.HasSpread {
		extra["spreadPct"] = s.SpreadPct
	}
	if s.HasQuoteVolume24h {
		extra["quoteVolume24h"] = s.QuoteVolume24h
	}
	if s.HasChange24h {
		extra["change24hPct"] = s.Change24hPct
	}
	return extra
}

func (r *liveRunner) tickSession(ctx context.Context, sess *liveSession) {
	r.tickSessions(ctx, []*liveSession{sess})
}

func (r *liveRunner) evaluateSession(ctx context.Context, sess *liveSession, data *strategyx.MarketData) {
	if sess.universe != "" && sess.universe != r.cfgMgr.Get().Market.Universe {
		return
	}
	sym := sess.state.Symbol

	sess.mu.Lock()
	if len(sess.candles) == 0 {
		sess.mu.Unlock()
		return
	}
	idx := len(sess.candles) - 1
	barTS := sess.candles[idx].TS
	if barTS == sess.lastEvalTS {
		sess.mu.Unlock()
		return
	}
	sess.lastEvalTS = barTS
	barEnd := barTS + int64(strategyx.IntervalMinutes(sess.def.Timeframe))*60
	if pos := sess.state.Position; pos != nil && barEnd <= pos.EntryTime {
		sess.mu.Unlock()
		return
	}
	candles := sess.candles
	def := sess.def
	engine := sess.engine
	state := sess.state
	exitOnly := sess.exitOnly
	sess.mu.Unlock()

	now := r.now()
	cfgNow := r.cfgMgr.Get()
	snap, hasSnap := r.eng.Snapshot(sym, now, cfgNow.Scanner.VolumeSurgeWindowMin, cfgNow.ScannerWindows(), cfgNow.VolatilityWindow(), nil)
	if data != nil && data.QuoteVolume24h == nil {
		// A late position-management bar cannot observe today's live ticker.
		snap, hasSnap = model.Snapshot{}, false
	}

	var quote *float64
	if hasSnap && snap.HasQuoteVolume24h {
		quote = &snap.QuoteVolume24h
	}
	// Filters suppress new risk, never the management of an existing position.
	if !hasSnap || snap.ExitOnly || def.EntryRestriction(sym, quote) != "" || barEnd < now.Unix()/60*60 {
		exitOnly = true
	}
	if exitOnly {
		sess.mu.Lock()
		if state.Position == nil {
			state.ResetArmed()
			sess.mu.Unlock()
			return
		}
		sess.mu.Unlock()
	}

	ev := strategyx.NewEvaluator(candles, strategyExtras(snap))
	var policyMarket *strategyx.MarketData
	if data != nil {
		ev.SetMarket(sym, data)
		// Async orders only need the frozen membership, never full candle histories.
		policyMarket = &strategyx.MarketData{Universe: data.Universe, Excluded: data.Excluded}
	}

	metrics := ev.SnapshotMetrics(idx)
	if hasSnap {
		metrics["change1mPct"] = snap.Change1mPct
		metrics["change5mPct"] = snap.Change5mPct
		metrics["volatilityPct"] = snap.VolatilityPct
		metrics["volumeRatio"] = snap.VolumeRatio
	}

	sess.mu.Lock()
	prevRuleLast := map[string]int{}
	for k, v := range state.RuleLastIdx {
		prevRuleLast[k] = v
	}
	prevLastEntry := state.LastEntryIdx
	prevActIdx := state.ActivatedIdx
	events := engine.StepWithEligibility(state, ev, idx, !exitOnly)
	entryID := sess.entryID
	newlyActivated := def.Activation != nil && state.ActivatedIdx == idx && state.ActivatedIdx != prevActIdx
	observationKey := func(stage int) string {
		return fmt.Sprintf("%d/%d/%d", def.Version, candles[idx].TS, stage)
	}
	var observations []model.AuditEvent
	for a := state.Armed; a != nil; a = a.Next() {
		if a.ArmedIdx == idx {
			observations = append(observations, model.AuditEvent{
				Kind: "ARMED", ObservationKey: observationKey(a.StageIdx), Symbol: sym, Side: a.Side, StrategyID: def.ID, RuleID: a.RuleID,
				Price: candles[idx].Close, Reason: def.Name + " · " + a.Description(), Metrics: metrics,
			})
		}
	}
	if data != nil || state.Position != nil || state.Armed != nil {
		warning := strings.Join(ev.Warnings(), "，")
		if warning != "" && sess.lastEvalWarning != warning {
			observations = append(observations, model.AuditEvent{Kind: "STRATEGY_WARNING", ObservationKey: observationKey(0), Symbol: sym, StrategyID: def.ID, Reason: warning, Metrics: metrics})
		}
		sess.lastEvalWarning = warning
	} else {
		sess.lastEvalWarning = ""
	}
	inFlight := sess.inFlightEntry
	sess.mu.Unlock()

	if newlyActivated {
		r.mgr.RecordAudit(model.AuditEvent{
			Kind:           "ACTIVATED",
			ObservationKey: observationKey(0),
			Universe:       sess.universe,
			Symbol:         sym,
			StrategyID:     def.ID,
			Price:          candles[idx].Close,
			Reason:         fmt.Sprintf("策略%s触发异动激活（保持%d根%s）", def.Name, def.Activation.HoldBars, def.Timeframe),
			Metrics:        metrics,
		})
	}
	for _, event := range observations {
		event.Universe = sess.universe
		r.mgr.RecordAudit(event)
	}

	if len(events) == 0 {
		return
	}

	halted := r.mgr.Halted() || exitOnly
	for i := 0; i < len(events); i++ {
		e := events[i]
		switch e.Kind {
		case "entry":
			if halted {
				r.suppressed(sess, def, e, "开仓已暂停或标的仅跟踪")
				slog.Info("strategy entry suppressed while halted", "account", r.accountID, "strategy", def.ID, "symbol", sym)
				continue
			}
			if inFlight {
				r.suppressed(sess, def, e, "已有开仓请求正在处理")
				continue
			}
			sig := r.buildSignal(def, sess, e, snap, hasSnap, metrics)
			if !r.recordSignal(sig, def, now) {
				continue
			}
			sess.mu.Lock()
			sess.inFlightEntry = true
			sess.mu.Unlock()
			slog.Info("strategy signal", "account", r.accountID, "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", e.Side, "rule", e.RuleID, "reason", sig.Reason)
			if r.nt != nil {
				r.notifySignal("策略信号", fmt.Sprintf("%s %s %s · %s", sym, e.Side, def.Name, sig.Reason))
			}
			usdt := strategyx.SizingNotional(def, ev, e.Index, r.mgr.Equity(), e.Price)
			r.dispatch(func() { r.executeEntry(ctx, sess, def, e, sig, usdt, policyMarket) })
		case "exit":
			// 反手为 [exit, entry] 组合：必须先平后开，串行同 goroutine 执行。
			if i+1 < len(events) && events[i+1].Kind == "entry" {
				entryEv := events[i+1]
				i++
				if halted {
					r.suppressed(sess, def, entryEv, "停开期间只执行反手的退出步骤")
					r.dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
					continue
				}
				sig := r.buildSignal(def, sess, entryEv, snap, hasSnap, metrics)
				if !r.recordSignal(sig, def, now) {
					r.dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
					continue
				}
				revReason := fmt.Sprintf("反手触发：%s平仓 → 转%s (%s)", e.Side, entryEv.Side, sig.Reason)
				if e.Detail != "" {
					revReason = fmt.Sprintf("反手触发：%s (%s)", e.Detail, sig.Reason)
				}
				r.mgr.RecordAudit(model.AuditEvent{
					Kind:       "REVERSE",
					Symbol:     sym,
					Side:       entryEv.Side,
					StrategyID: def.ID,
					RuleID:     entryEv.RuleID,
					Price:      entryEv.Price,
					Reason:     revReason,
					Metrics:    metrics,
				})
				slog.Info("strategy reverse signal", "account", r.accountID, "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", entryEv.Side, "rule", entryEv.RuleID, "reason", sig.Reason)
				if r.nt != nil {
					r.notifySignal("策略反手信号", fmt.Sprintf("%s %s %s · %s", sym, entryEv.Side, def.Name, sig.Reason))
				}
				sess.mu.Lock()
				sess.inFlightEntry = true
				sess.mu.Unlock()
				usdt := strategyx.SizingNotional(def, ev, entryEv.Index, r.mgr.Equity(), entryEv.Price)
				r.dispatch(func() {
					prevLast, prevRule, reqUsdt, m := prevLastEntry, prevRuleLast, usdt, metrics
					if r.executeExitSync(ctx, sess, def, entryID, e, m) {
						r.executeEntry(ctx, sess, def, entryEv, sig, reqUsdt, policyMarket)
					} else {
						r.skipped(sig, "反手退出尚未完成")
						sess.mu.Lock()
						sess.inFlightEntry = false
						// 平仓失败未完成反手：恢复反向规则冷却下标以便下次重试
						if v, ok := prevRule[entryEv.RuleID]; ok {
							sess.state.RuleLastIdx[entryEv.RuleID] = v
						} else {
							delete(sess.state.RuleLastIdx, entryEv.RuleID)
						}
						sess.state.LastEntryIdx = prevLast
						sess.mu.Unlock()
					}
				})
				continue
			}
			r.dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
		case "scaleOut":
			// Step emits only scale-outs in this branch. Apply fractions in order
			// against the remaining quantity, just like the backtest.
			r.dispatch(func() { r.executeScaleOuts(ctx, sess, def, entryID, events, metrics) })
			return
		}
	}
}

func (r *liveRunner) recordSignal(sig model.Signal, def *strategyx.Strategy, now time.Time) bool {
	sig.Publication = &model.ActivityPublication{CaptureFirst: true}
	if r.mgr.RecordSignal(sig) != nil {
		r.unsubmitted(sig, "信号写入失败")
		return false
	}
	r.broadcast("signal", sig)
	until := now.Add(time.Duration(cooldownOf(def, sig.RuleID)) * time.Minute)
	if r.markSignal != nil {
		r.markSignal(sig, until)
	} else {
		r.eng.MarkTriggered(sig.Symbol, string(sig.Type), until)
	}
	return true
}

func cooldownOf(def *strategyx.Strategy, ruleID string) int {
	if ruleID == strategyx.ActivationRuleID {
		return 0
	}
	for _, r := range def.EntryRules {
		if r.ID == ruleID {
			return r.CooldownMin
		}
	}
	if len(def.EntryRules) > 0 {
		return def.EntryRules[0].CooldownMin
	}
	return 0
}

func entrySignal(def *strategyx.Strategy, sess *liveSession, e strategyx.Event) model.Signal {
	ruleName := e.RuleID
	if e.RuleID == strategyx.ActivationRuleID {
		if e.Side == strategyx.SideShort {
			ruleName = "入池当场开空"
		} else {
			ruleName = "入池当场开多"
		}
	} else {
		for _, er := range def.EntryRules {
			if er.ID == e.RuleID {
				ruleName = er.Name
			}
		}
	}
	tfSec := int64(strategyx.IntervalMinutes(def.Timeframe)) * 60
	if tfSec <= 0 {
		tfSec = 60
	}
	return model.Signal{
		Symbol: sess.state.Symbol, Universe: sess.universe,
		Type: model.SignalType(ruleName), Side: e.Side, Price: e.Price,
		Reason:     fmt.Sprintf("策略%s@%d·%s", def.Name, def.Version, ruleName),
		StrategyID: def.ID, StrategyName: def.Name, StrategyVersion: def.Version, SwitchRevision: def.SwitchRevision, RuleID: e.RuleID,
		TS: time.Unix(e.Time+tfSec, 0),
	}
}

func (r *liveRunner) buildSignal(def *strategyx.Strategy, sess *liveSession, e strategyx.Event, snap model.Snapshot, hasSnap bool, metrics map[string]float64) model.Signal {
	sig := entrySignal(def, sess, e)
	sig.ID, sig.Metrics = r.sigSeq.Add(1), metrics
	if hasSnap {
		sig.Change1m, sig.Change5m = snap.Change1mPct, snap.Change5mPct
		sig.VolRatio, sig.SpreadPct = snap.VolumeRatio, snap.SpreadPct
	}
	return sig
}

func (r *liveRunner) executeEntry(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, sig model.Signal, usdt float64, data *strategyx.MarketData) {
	defer func() {
		sess.mu.Lock()
		sess.inFlightEntry = false
		sess.mu.Unlock()
	}()
	policy, err := strategyx.FreezePolicy(def, data)
	if err != nil {
		r.skipped(sig, "冻结退出规则失败")
		slog.Error("unable to freeze strategy", "account", r.accountID, "err", err)
		return
	}
	sig.ExitPolicy = policy
	// An account can opt out, or a new version can replace this definition,
	// between the last periodic reload and dispatch. Frozen exits are separate.
	if r.stratStore != nil {
		current, err := r.stratStore.Get(def.ID)
		if err != nil || current == nil || !current.Enabled || current.Version != def.Version || current.SwitchRevision != sig.SwitchRevision {
			r.skipped(sig, "策略已停用、版本变化或读取失败")
			slog.Info("策略已停用、版本变化或读取失败，跳过开仓", "account", r.accountID, "strategy", def.ID, "symbol", sig.Symbol)
			return
		}
	}
	order, err := r.mgr.OpenFromSignalWithSize(ctx, sig, usdt)
	if err != nil {
		if order == nil {
			r.skipped(sig, "开仓未确认，请核对风控和委托记录")
		}
		slog.Info("strategy signal not executed", "account", r.accountID, "strategy", def.ID, "symbol", sig.Symbol, "err", err)
		r.broadcast("signalRejected", map[string]any{"symbol": sig.Symbol, "error": err.Error()})
		return
	}
	sess.mu.Lock()
	if pos, ok := r.ownedPosition(sig.Symbol, def.ID, order.ClientID); ok && sess.state.Position == nil {
		sess.entryID = order.ClientID
		sess.alignEntry = true
		sess.state.RestorePosition(pos, e.Index)
	}
	sess.mu.Unlock()
	r.broadcastActiveIfChanged()
}

// executeExitSync 执行离场并报告是否已回到空仓状态（反手串行编排用）。
// 仅允许反手本策略发起且开仓编号匹配的持仓。
func (r *liveRunner) executeExitSync(ctx context.Context, sess *liveSession, def *strategyx.Strategy, entryID string, e strategyx.Event, metrics map[string]float64) bool {
	sym := sess.state.Symbol
	pos, found := r.ownedPosition(sym, def.ID, entryID)
	if !found {
		return false
	}
	detail := e.Detail
	if detail == "" {
		detail = strategyx.ExitReasonLabel(e.Reason, pos.Side)
	}
	reason := fmt.Sprintf("策略退出:%s·%s", def.Name, detail)
	trigger := r.exitActivity(pos, e, false)
	if _, _, err := r.mgr.ExitPosition(ctx, execution.ExitRequest{Symbol: sym, Reason: reason, EntryTS: pos.EntryTS, EntryClientID: entryID, Fraction: 1, Metrics: metrics, TriggerActivity: trigger}); err != nil {
		failed := r.exitActivity(pos, e, true)
		r.mgr.RecordAudit(model.AuditEvent{
			JournalActivities: exitFacts(trigger, failed),
			Kind:              "EXIT_FAILED",
			Universe:          pos.Universe,
			Symbol:            sym,
			Side:              pos.Side,
			StrategyID:        def.ID,
			RuleID:            e.RuleID,
			Price:             e.Price,
			Reason:            reason,
			Detail:            err.Error(),
			Metrics:           metrics,
		})
		slog.Warn("strategy exit failed, will retry on next bar", "account", r.accountID, "strategy", def.ID, "symbol", sym, "err", err)
		return false
	}
	// OnPositionClosed clears the session before settlement returns.
	return true
}

func (r *liveRunner) executeScaleOuts(ctx context.Context, sess *liveSession, def *strategyx.Strategy, entryID string, events []strategyx.Event, metrics map[string]float64) {
	sym := sess.state.Symbol
	pos, found := r.ownedPosition(sym, def.ID, entryID)
	if !found {
		return
	}
	for i, e := range events {
		reason := fmt.Sprintf("策略分批止盈:%s@%.2f%%", def.Name, e.AtPct)
		if e.Detail != "" {
			reason = fmt.Sprintf("策略分批止盈:%s·%s", def.Name, e.Detail)
		}
		trigger := r.exitActivity(pos, e, false)
		order, _, err := r.mgr.ExitPosition(ctx, execution.ExitRequest{
			Symbol: sym, Reason: reason, EntryTS: pos.EntryTS, EntryClientID: entryID,
			Fraction: e.Fraction, ScaleOutStep: e.ScaleOutIdx + 1, Metrics: metrics, TriggerActivity: trigger,
		})
		// 部分成交可能同时返回错误。先以原仓位账本核对，未成交的委托不能推进退出公式。
		current, stillHeld := r.ownedPosition(sym, def.ID, entryID)
		sess.mu.Lock()
		if stillHeld && sess.state.Position != nil && sess.entryID == entryID {
			sess.state.Position.RestoreScaleOuts(current.ScaleOutSteps)
		}
		sess.mu.Unlock()
		if err != nil || order == nil || order.FilledQty <= 0 {
			r.exitActivity(pos, e, true)
			slog.Warn("strategy scale-out stopped", "account", r.accountID, "strategy", def.ID, "symbol", sym, "err", err)
			// Never advance later steps past an unresolved or failed order. The
			// ledger fences pending orders and remembers delayed fills on lookup.
			sess.mu.Lock()
			if sess.state.Position != nil && sess.entryID == entryID {
				for _, skipped := range events[i:] {
					if !sess.state.Position.ScaleOutFilled[skipped.ScaleOutIdx] {
						delete(sess.state.Position.ScaleOutDone, skipped.ScaleOutIdx)
					}
				}
			}
			sess.mu.Unlock()
			return
		}
		if !stillHeld || e.Fraction == 1 {
			return
		}
	}
}

func (r *liveRunner) ownedPosition(symbol, strategyID, entryID string) (model.Position, bool) {
	for _, p := range r.mgr.Positions() {
		if p.Symbol == symbol && p.StrategyID == strategyID && p.EntryClientID == entryID {
			return p, true
		}
	}
	return model.Position{}, false
}

func itoa(v int) string { return fmt.Sprintf("%d", v) }
