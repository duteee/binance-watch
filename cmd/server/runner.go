package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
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
// 每个账户串行推进主周期收盘和显式触发事件，异步提交到统一交易通道。
// 只有成交回执和持仓账本可以改变已成交仓位。
type liveRunner struct {
	stopping     atomic.Bool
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
	bookChanges  chan<- struct{}
	now          func() time.Time // wall clock for determining completed primary candles
	references   liveMarket
	sessionEpoch uint64
	clocks       eventInbox
	memory       memoryJournal

	mu           sync.Mutex
	sessions     map[string]*liveSession
	sigSeq       atomic.Int64
	reloadLogKey string // 上次 reload 日志指纹（会话集合未变时不重复打日志，5s 对账太频繁）
	activeLogKey string // 上次推送活跃目标池的指纹（无变化时不重复推送 WS）
}

type liveSession struct {
	sourceEpoch     uint64
	entryID         string     // 当前仓位的开仓编号，异步退出不能认领同名新仓
	universe        string     // session bars and signals must stay in their source market
	mu              sync.Mutex // 保护 state 与 candles 的并发确认（执行 goroutine 回写成交）
	def             *strategyx.Strategy
	engine          *strategyx.Engine
	state           *strategyx.State
	memory          *sessionCheckpoint
	candles         []model.Candle // 已收盘 bar（策略周期），追加式缓冲
	lastEvalTS      int64
	lastEvalWarning string
	alignEntry      bool // one-time alignment after a fill or ledger restoration
	exitOnly        bool
	outsidePool     bool
	inFlightEntry   bool // 避免异步开仓在途时跨分钟 bar 重复触发信号
	inFlightExit    bool
	eventCache      *strategyx.Evaluator
	eventVersion    int64
	eventAsOf       int64
	retryClockAt    int64
	retryPrimaryAt  int64
	protectCloseAt  int64 // only protective actions after a partial close batch
	closeThrough    map[string]int64
	missingClose    map[string]int64
	clockWarnings   map[string]string
}

func newLiveRunner(eng *market.Engine, mgr strategyManager, st store.Store, hub *api.Hub, nt *notify.Notifier, cfgMgr *config.Manager, stratStore strategyx.StrategyStore) *liveRunner {
	r := &liveRunner{
		eng: eng, mgr: mgr, st: st, hub: hub, nt: nt, cfgMgr: cfgMgr,
		stratStore: stratStore, sessions: map[string]*liveSession{}, now: time.Now, clocks: newEventInbox(),
	}
	if db, ok := stratStore.(checkpointStore); ok {
		r.memory.store, r.memory.wake = db, make(chan struct{}, 1)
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
	defer r.memory.start(r.accountID)()
	defer r.flushSettledMemory()
	defer r.orders.Wait()
	defer r.clocks.plan.Store(nil)
	defer r.stopping.Store(true)
	select {
	case <-stop:
		return
	default:
	}
	r.reload()
	if desk, ok := r.mgr.(backgroundDesk); ok {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		r.dispatch(func() { r.backgroundLoop(child, desk) })
	}
	r.tickAll(ctx)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	ticks := 0
	for !r.stopping.Load() {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case item := <-r.clocks.in:
			select {
			case <-stop:
				if item.ack != nil {
					item.ack <- false
				}
				return
			default:
			}
			r.receive(ctx, item)
		case <-r.clocks.ready:
			r.flushObservations(ctx)
		case <-t.C:
			ticks++
			if ticks%5 == 0 {
				r.reload() // 策略增删/启停每 5s 对账一次
			}
			r.tickAll(ctx)
			r.tickTimers(ctx)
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
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	for _, sess := range sessions {
		sess.mu.Lock()
		def := sess.def
		st := sess.state
		phase := st.Phase()
		memory := st.Memory
		exitOnly := sess.exitOnly || sess.outsidePool
		if exitOnly && st.Position == nil {
			sess.mu.Unlock()
			continue
		}
		closedAt := strategyx.MarketClosedAt(now.Unix(), def.Timeframe)
		if memory.ActiveUntil > 0 && (phase == "IDLE" || phase == "ACTIVE") {
			// A recovered finite window has no relative indices until the
			// first new primary close. Use its absolute clock in the meantime.
			phase = "IDLE"
			if memory.ActiveUntil >= closedAt {
				phase = "ACTIVE"
			}
		}
		workflowState := memory.StateName(def.Workflow)
		if def.Workflow != nil && phase == "IDLE" && def.Activation == nil && memory.Current != "" {
			phase = "ACTIVE"
		}
		if phase == "IDLE" {
			sess.mu.Unlock()
			continue
		}
		if phase == "ACTIVE" && def.Activation == nil && def.Workflow == nil {
			sess.mu.Unlock()
			continue
		}
		sym := st.Symbol
		remainBars := 0
		period := int64(max(1, strategyx.IntervalMinutes(def.Timeframe))) * 60
		if memory.ActiveUntil > 0 {
			remainBars = int(max(0, memory.ActiveUntil-closedAt) / period)
		} else if def.Activation != nil && !memory.PermanentActive && st.ActiveUntilIdx >= 0 && st.LastEvalIdx >= 0 {
			remainBars = max(0, st.ActiveUntilIdx-st.LastEvalIdx)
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
		var activatedTime, expiresTime time.Time
		if actAt > 0 {
			activatedTime = time.Unix(actAt, 0)
			expires := closedAt + (int64(remainBars)+1)*period
			if memory.ActiveUntil > 0 {
				expires = memory.ActiveUntil + period
			}
			if !memory.PermanentActive && (remainBars > 0 || memory.ActiveUntil > 0) && expires < 253402300800 {
				expiresTime = time.Unix(expires, 0)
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
			if memory.PermanentActive {
				reason = "永久激活"
			} else if def.Activation != nil {
				reason = fmt.Sprintf("异动激活 · 剩余 %d 根 (%s)", remainBars, def.Timeframe)
			}
			if def.Activation != nil && def.Activation.FirstSide != "" && !memory.FirstFilled {
				reason += " · 等待首次开" + strategyx.SideZh(def.Activation.FirstSide)
			}
		}
		if exitOnly {
			reason = "仅管理原持仓 · " + reason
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
			PermanentActive:  memory.PermanentActive && !exitOnly,
			FirstFilled:      memory.FirstFilled,
			WorkflowState:    workflowState,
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
		fmt.Fprintf(&b, "%t|%t|%q;", t.PermanentActive, t.FirstFilled, t.WorkflowState)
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
			// 平仓通知只带币种，送达前会话可能已接管同币新仓。
			// 与 executeEntry 保持相同锁序，核对账本到清仓之间不能插入成交回写。
			if _, held := r.ownedPosition(universe, symbol, sess.def.ID, sess.entryID); !held {
				sess.confirmFlat(r.now().UnixMilli())
			}
		}
		sess.mu.Unlock()
	}
	r.broadcastActiveIfChanged()
}

func (r *liveRunner) tickAll(ctx context.Context) {
	r.flushObservations(ctx)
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
	r.evaluatePrimary(ctx, sess, data, false, nil)
}

func (r *liveRunner) evaluatePrimary(ctx context.Context, sess *liveSession, data *strategyx.MarketData, protection bool, closes []strategyx.MarketEvent) {
	if sess.universe != "" && sess.universe != r.cfgMgr.Get().Market.Universe {
		return
	}
	sym := sess.state.Symbol

	sess.mu.Lock()
	if len(sess.candles) == 0 || sess.inFlightExit || sess.inFlightEntry && sess.def.UsesEvents() {
		sess.mu.Unlock()
		return
	}
	idx := len(sess.candles) - 1
	barTS := sess.candles[idx].TS
	if barTS <= sess.lastEvalTS {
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
	exitOnly := sess.exitOnly || protection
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
	if !hasSnap || snap.ExitOnly || !def.SupportsContract(snap.ContractType) || def.EntryRestriction(sym, quote) != "" || barEnd < now.Unix()/60*60 {
		exitOnly = true
	}
	if exitOnly && len(closes) == 0 {
		sess.mu.Lock()
		if state.Position == nil {
			state.ResetArmed()
			sess.mu.Unlock()
			return
		}
		sess.mu.Unlock()
	}

	ev := strategyx.NewEvaluator(candles, strategyExtras(snap))
	if data != nil {
		ev.SetMarket(sym, data)
	}

	metrics := ev.SnapshotMetrics(idx)
	if hasSnap {
		metrics["change1mPct"] = snap.Change1mPct
		metrics["change5mPct"] = snap.Change5mPct
		metrics["volatilityPct"] = snap.VolatilityPct
		metrics["volumeRatio"] = snap.VolumeRatio
	}

	sess.mu.Lock()
	if hasSnap {
		sess.observePool(!snap.ExitOnly && def.SupportsContract(snap.ContractType))
	}
	decision := sess.decision(now, exitOnly)
	prevActIdx := state.ActivatedIdx
	events := engine.StepWithEligibility(state, ev, idx, !exitOnly && !sess.inFlightEntry && !sess.inFlightExit, closes...)
	sess.checkpoint(barEnd, len(events) > 0)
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
	sess.mu.Unlock()

	if newlyActivated {
		window := fmt.Sprintf("保持%d根%s", def.Activation.HoldBars, def.Timeframe)
		if def.Activation.Permanent {
			window = "永久激活"
		}
		r.mgr.RecordAudit(model.AuditEvent{
			Kind:           "ACTIVATED",
			ObservationKey: observationKey(0),
			Universe:       sess.universe,
			Symbol:         sym,
			StrategyID:     def.ID,
			Price:          candles[idx].Close,
			Reason:         fmt.Sprintf("策略%s触发异动激活（%s）", def.Name, window),
			Metrics:        metrics,
		})
	}
	for _, event := range observations {
		event.Universe = sess.universe
		r.mgr.RecordAudit(event)
	}
	if len(events) > 0 && events[0].TriggerTimeframe != "" {
		for _, in := range closes {
			if in.Timeframe == events[0].TriggerTimeframe {
				metrics = eventMetrics(metrics, in)
				decision.exitOnly = decision.exitOnly || now.UnixMilli()-in.TimeMS > model.EventEntryTTL.Milliseconds()
				break
			}
		}
	}
	decision.snap, decision.hasSnap, decision.metrics = snap, hasSnap, metrics
	r.submitEvents(ctx, sess, def, ev, events, decision, data)
}

type strategyDecision struct {
	now      time.Time
	entryID  string
	exitOnly bool
	inFlight bool
	snap     model.Snapshot
	hasSnap  bool
	metrics  map[string]float64
}

// Called under the session lock, before either type of evaluation.
func (s *liveSession) decision(now time.Time, exitOnly bool) strategyDecision {
	return strategyDecision{now: now, entryID: s.entryID, exitOnly: exitOnly, inFlight: s.inFlightEntry}
}

func (r *liveRunner) submitEvents(ctx context.Context, sess *liveSession, def *strategyx.Strategy, ev *strategyx.Evaluator, events []strategyx.Event, decision strategyDecision, data *strategyx.MarketData) {
	if len(events) == 0 || r.stopping.Load() || ctx.Err() != nil {
		return
	}
	sym := sess.state.Symbol
	entryID, metrics := decision.entryID, decision.metrics
	var policyMarket *strategyx.MarketData
	if data != nil {
		// Async orders only need the frozen membership, never full candle histories.
		policyMarket = &strategyx.MarketData{Universe: data.Universe, Excluded: data.Excluded}
	}
	// An event may arrive while the broker still owns the previous exit.
	// Reserve once for the whole exit/reversal/scale-out batch.
	addsRisk := events[0].Kind == "entry" || events[0].Kind == "add"
	if !addsRisk {
		sess.mu.Lock()
		if sess.inFlightExit || sess.entryID != entryID || sess.state.Position == nil {
			sess.mu.Unlock()
			return
		}
		sess.inFlightExit = true
		sess.mu.Unlock()
	}
	dispatch := func(job func()) {
		r.dispatch(func() {
			defer func() {
				select {
				case r.clocks.ready <- struct{}{}:
				default:
				}
			}()
			if !addsRisk {
				defer func() {
					sess.mu.Lock()
					sess.inFlightExit = false
					sess.mu.Unlock()
				}()
			}
			job()
		})
	}

	halted := r.mgr.Halted() || decision.exitOnly
	for i := 0; i < len(events); i++ {
		e := events[i]
		switch e.Kind {
		case "entry", "add":
			if halted {
				r.suppressed(sess, def, e, "开仓已暂停或标的仅跟踪")
				slog.Info("strategy entry suppressed while halted", "account", r.accountID, "strategy", def.ID, "symbol", sym)
				continue
			}
			if decision.inFlight {
				r.suppressed(sess, def, e, "已有开仓请求正在处理")
				continue
			}
			sig := r.buildSignal(def, sess, e, decision.snap, decision.hasSnap, metrics)
			usdt := r.sizeEntry(def, ev, e, entryID, &sig)
			if e.Kind == "add" && !(usdt > 0) {
				r.suppressed(sess, def, e, "原仓位已变更或剩余加仓预算不足")
				continue
			}
			if !r.recordSignal(sig, def, decision.now) {
				continue
			}
			sess.mu.Lock()
			sess.inFlightEntry = true
			sess.mu.Unlock()
			slog.Info("strategy signal", "account", r.accountID, "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", e.Side, "rule", e.RuleID, "reason", sig.Reason)
			if r.nt != nil {
				r.notifySignal("策略信号", fmt.Sprintf("%s %s %s · %s", sym, e.Side, def.Name, sig.Reason))
			}
			dispatch(func() { r.executeEntry(ctx, sess, def, e, sig, usdt, policyMarket) })
		case "exit":
			// 反手为 [exit, entry] 组合：必须先平后开，串行同 goroutine 执行。
			if i+1 < len(events) && events[i+1].Kind == "entry" {
				entryEv := events[i+1]
				i++
				if halted {
					r.suppressed(sess, def, entryEv, "停开期间只执行反手的退出步骤")
					dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
					continue
				}
				sig := r.buildSignal(def, sess, entryEv, decision.snap, decision.hasSnap, metrics)
				if !r.recordSignal(sig, def, decision.now) {
					dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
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
				// Freeze the signal's closed bars, never the pre-exit balance.
				// The runner may reuse its indicator cache during settlement.
				sizing := strategyx.NewEvaluator(ev.Candles, nil)
				dispatch(func() {
					if r.executeExitSync(ctx, sess, def, entryID, e, metrics) {
						usdt := r.sizeEntry(def, sizing, entryEv, "", &sig)
						r.executeEntry(ctx, sess, def, entryEv, sig, usdt, policyMarket)
					} else {
						r.skipped(sig, "反手退出尚未完成")
						sess.mu.Lock()
						sess.inFlightEntry = false
						// 平仓失败未完成反手：恢复反向规则冷却下标以便下次重试
						sess.state.RollbackReverse(entryEv)
						sess.checkpoint(0, true)
						sess.mu.Unlock()
					}
				})
				continue
			}
			dispatch(func() { r.executeExitSync(ctx, sess, def, entryID, e, metrics) })
		case "scaleOut":
			// Step emits only scale-outs in this branch. Apply fractions in order
			// against the remaining quantity, just like the backtest.
			dispatch(func() { r.executeScaleOuts(ctx, sess, def, entryID, events, metrics) })
			return
		}
	}
}

func (r *liveRunner) sizeEntry(def *strategyx.Strategy, ev *strategyx.Evaluator, e strategyx.Event, entryID string, sig *model.Signal) float64 {
	equity := r.mgr.Equity()
	if e.Kind == "add" {
		p, ok := r.ownedPosition(sig.Universe, sig.Symbol, def.ID, entryID)
		if !ok || entryID == "" || p.Side != sig.Side || p.StrategyVersion != def.Version ||
			p.Reduced || len(p.ScaleOutSteps) != 0 || len(p.ScaleInSteps) != e.ScaleInIdx {
			return 0
		}
		sig.AddEntryID, sig.AddEntryTS, sig.AddStep = entryID, p.EntryTS, e.ScaleInIdx+1
		// The ledger rechecks the actual cost including contract units under its lock.
		return def.Position.AdditionNotional(e.ScaleInIdx, p.InitialNotional, equity, p.EntryMetrics[strategyx.RiskLimitMetric], 0)
	}
	size := strategyx.SizingNotional(def, ev, e.Index, equity, e.Price)
	if limit := def.RiskLimitPct(equity, size); limit > 0 {
		metrics := make(map[string]float64, len(sig.Metrics)+1)
		maps.Copy(metrics, sig.Metrics)
		metrics[strategyx.RiskLimitMetric] = limit
		sig.Metrics = metrics
	}
	return size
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
	ts := time.Unix(e.Time+tfSec, 0)
	var deadline int64
	if e.TimeMS > 0 {
		ts = time.UnixMilli(e.TimeMS)
	}
	if e.Kind == "add" {
		ruleName = e.Detail
	}
	if e.TimeMS > 0 || e.Kind == "add" {
		deadline = ts.Add(model.EventEntryTTL).UnixMilli()
	}
	return model.Signal{
		EntryDeadlineMS: deadline,
		Symbol:          sess.state.Symbol, Universe: sess.universe,
		Type: model.SignalType(ruleName), Side: e.Side, Price: e.Price,
		Reason:     fmt.Sprintf("策略%s@%d·%s", def.Name, def.Version, ruleName),
		StrategyID: def.ID, StrategyName: def.Name, StrategyVersion: def.Version, SwitchRevision: def.SwitchRevision, RuleID: e.RuleID,
		TS: ts,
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
		if sig.IsAdd() {
			r.clocks.fillsChanged.Store(true)
		}
	}()
	if !sig.IsAdd() {
		policy, err := strategyx.FreezePolicy(def, data)
		if err != nil {
			r.skipped(sig, "冻结退出规则失败")
			slog.Error("unable to freeze strategy", "account", r.accountID, "err", err)
			return
		}
		sig.ExitPolicy = policy
	}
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
	if r.stopping.Load() || ctx.Err() != nil {
		r.skipped(sig, "账户策略已停止")
		return
	}
	sess.mu.Lock()
	exitOnly := sess.exitOnly || sess.outsidePool
	sess.mu.Unlock()
	if exitOnly {
		r.skipped(sig, "原策略已转为仅退出或标的已移出监控池")
		return
	}
	if sess.universe != "" {
		route, _ := r.currentSource()
		// The selected market and the feed can change at different times,
		// especially while a reversal waits for a closing fill.
		if r.cfgMgr.Get().Market.Universe != sess.universe || route.universe != sess.universe || route.epoch != sess.sourceEpoch {
			r.skipped(sig, "策略信号的行情市场或数据源已变更")
			return
		}
	}
	if sig.EntryDeadlineMS != 0 {
		if err := sig.CheckEntryTime(r.now()); err != nil {
			r.skipped(sig, err.Error())
			return
		}
	}
	if usdt <= 0 || math.IsNaN(usdt) || math.IsInf(usdt, 0) {
		r.skipped(sig, "策略定仓金额无效或风险数据尚未就绪")
		return
	}
	order, err := r.mgr.OpenFromSignalWithSize(ctx, sig, usdt)
	// A partial fill can accompany a failed remainder. Protect any quantity
	// the ledger already owns, even when the original call returns an error.
	if order != nil && order.ClientID != "" {
		sess.mu.Lock()
		if sig.IsAdd() {
			if pos, ok := r.ownedPosition(sess.universe, sig.Symbol, def.ID, sig.AddEntryID); ok &&
				sess.entryID == sig.AddEntryID && pos.EntryTS.Equal(sig.AddEntryTS) && sess.state.Position != nil {
				sess.state.Position.SyncFills(pos)
			}
		} else if pos, ok := r.ownedPosition(sess.universe, sig.Symbol, def.ID, order.ClientID); ok && sess.state.Position == nil {
			sess.restoreFill(pos, e.Index)
		}
		sess.mu.Unlock()
		r.broadcastActiveIfChanged()
	}
	if err != nil {
		if order == nil {
			r.skipped(sig, "开仓未确认，请核对风控和委托记录")
		}
		slog.Info("strategy signal not executed", "account", r.accountID, "strategy", def.ID, "symbol", sig.Symbol, "err", err)
		r.broadcast("signalRejected", map[string]any{"symbol": sig.Symbol, "error": err.Error()})
		return
	}
}

// executeExitSync 执行离场并报告是否已回到空仓状态（反手串行编排用）。
// 仅允许反手本策略发起且开仓编号匹配的持仓。
func (r *liveRunner) executeExitSync(ctx context.Context, sess *liveSession, def *strategyx.Strategy, entryID string, e strategyx.Event, metrics map[string]float64) bool {
	sym := sess.state.Symbol
	pos, found := r.ownedPosition(sess.universe, sym, def.ID, entryID)
	if !found {
		return false
	}
	detail := e.Detail
	if detail == "" {
		detail = strategyx.ExitReasonLabel(e.Reason, pos.Side)
	}
	reason := fmt.Sprintf("策略退出:%s·%s", def.Name, detail)
	trigger := r.exitActivity(pos, e, false)
	order, _, err := r.mgr.ExitPosition(ctx, execution.ExitRequest{Symbol: sym, Reason: reason, EntryTS: pos.EntryTS, EntryClientID: entryID, Fraction: 1, Metrics: metrics, TriggerActivity: trigger})
	if err == nil {
		err = r.confirmClosed(sess, entryID, order)
	}
	if err != nil {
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
		slog.Warn("strategy exit not confirmed, check order status", "account", r.accountID, "strategy", def.ID, "symbol", sym, "err", err)
		return false
	}
	return true
}

// A broker acknowledgement can accompany a residual position (for example
// after lot rounding). Never let it unlock the opening leg of a reversal.
func (r *liveRunner) confirmClosed(sess *liveSession, entryID string, order *model.Order) error {
	if order == nil || !(order.FilledQty > 0) {
		return fmt.Errorf("未确认平仓成交数量")
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.entryID != entryID {
		return fmt.Errorf("平仓期间持仓身份已变化")
	}
	for _, p := range r.mgr.Positions() {
		if p.Symbol == sess.state.Symbol && (p.Universe == "" || sess.universe == "" || p.Universe == sess.universe) {
			return fmt.Errorf("账本仍有持仓，取消反手开仓")
		}
	}
	// OnPositionClosed usually performs this step before settlement returns.
	if sess.state.Position != nil {
		sess.confirmFlat(r.now().UnixMilli())
	}
	return nil
}

func (r *liveRunner) executeScaleOuts(ctx context.Context, sess *liveSession, def *strategyx.Strategy, entryID string, events []strategyx.Event, metrics map[string]float64) {
	sym := sess.state.Symbol
	pos, found := r.ownedPosition(sess.universe, sym, def.ID, entryID)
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
		current, stillHeld := r.ownedPosition(sess.universe, sym, def.ID, entryID)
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

func (r *liveRunner) ownedPosition(universe, symbol, strategyID, entryID string) (model.Position, bool) {
	for _, p := range r.mgr.Positions() {
		if (p.Universe == "" || universe == "" || p.Universe == universe) && p.Symbol == symbol && p.StrategyID == strategyID && p.EntryClientID == entryID {
			return p, true
		}
	}
	return model.Position{}, false
}

func itoa(v int) string { return fmt.Sprintf("%d", v) }
