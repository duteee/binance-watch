package main

import (
	"context"
	"encoding/json"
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

// liveRunner 实盘策略运行器：装载已启用策略 × 作用域币种，各（策略×币种）一个会话。
// 每会话自维护已收盘 K 线缓冲（策略周期），仅在新收盘 bar 到达时用 strategyx 纯函数
// 状态机评估一次；事件经现有 Manager 执行通道落单（开仓/全平/分批平），
// 与回测共用同一评估核心（docs/STRATEGY_DESIGN.md §9）。
type liveRunner struct {
	orders     sync.WaitGroup
	eng        *market.Engine
	mgr        *execution.Manager
	st         store.Store
	hub        *api.Hub
	nt         *notify.Notifier
	cfgMgr     *config.Manager
	stratStore strategyx.StrategyStore

	mu           sync.Mutex
	sessions     map[string]*liveSession
	sigSeq       atomic.Int64
	reloadLogKey string // 上次 reload 日志指纹（会话集合未变时不重复打日志，5s 对账太频繁）
	activeLogKey string // 上次推送活跃目标池的指纹（无变化时不重复推送 WS）
}

type liveSession struct {
	universe      string     // session bars and signals must stay in their source market
	mu            sync.Mutex // 保护 state 与 candles 的并发确认（执行 goroutine 回写成交）
	def           *strategyx.Strategy
	engine        *strategyx.Engine
	state         *strategyx.State
	candles       []model.Candle // 已收盘 bar（策略周期），追加式缓冲
	lastEvalTS    int64
	exitOnly      bool
	inFlightEntry bool // 避免异步开仓在途时跨分钟 bar 重复触发信号
}

func newLiveRunner(eng *market.Engine, mgr *execution.Manager, st store.Store, hub *api.Hub, nt *notify.Notifier, cfgMgr *config.Manager, stratStore strategyx.StrategyStore) *liveRunner {
	r := &liveRunner{
		eng: eng, mgr: mgr, st: st, hub: hub, nt: nt, cfgMgr: cfgMgr,
		stratStore: stratStore, sessions: map[string]*liveSession{},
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
			slog.Info("signal id sequence seeded from history", "maxId", maxID)
		}
	}
	return r
}

func (r *liveRunner) dispatch(job func()) {
	r.orders.Add(1)
	go func() { defer r.orders.Done(); job() }()
}

func (r *liveRunner) run(ctx context.Context) {
	defer r.orders.Wait()
	r.reload()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			ticks++
			if ticks%5 == 0 {
				r.reload() // 策略增删/启停每 5s 对账一次（文件存储，成本低）
			}
			r.tickAll(ctx)
		}
	}
}

// reload 依存储装载已启用策略并对账会话集（新增建会话、消失或缩容的销毁、定义变更换引擎保留状态）。
func (r *liveRunner) reload() {
	universe := r.cfgMgr.Get().Market.Universe
	list, err := r.stratStore.List()
	if err != nil {
		slog.Warn("strategy list failed", "err", err)
	}
	desired := map[string]*strategyx.Strategy{}
	compiled := map[string]*strategyx.Engine{}
	order := []string{}
	for _, def := range list {
		if !def.Enabled {
			continue
		}
		cs, err := strategyx.Compile(def)
		if err != nil {
			slog.Warn("strategy compile failed, skipped", "id", def.ID, "err", err)
			continue
		}
		desired[def.ID] = def
		compiled[def.ID] = strategyx.NewEngine(cs)
		order = append(order, def.ID)
	}

	posBySym := map[string]model.Position{}
	for _, p := range r.mgr.Positions() {
		posBySym[p.Symbol] = p
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if universe != r.cfgMgr.Get().Market.Universe {
		return
	}
	for k, s := range r.sessions {
		if s.universe != "" && s.universe != universe {
			delete(r.sessions, k)
		}
	}
	desiredKeys := map[string]bool{}
	for _, id := range order {
		def := desired[id]
		engine := compiled[id]
		for _, sym := range r.scopeSymbols(def) {
			key := id + "|" + sym
			desiredKeys[key] = true
			if sess, ok := r.sessions[key]; ok {
				sess.mu.Lock()
				if p, held := posBySym[sym]; !held || p.StrategyID != id {
					sess.def = def
					sess.engine = engine
					sess.exitOnly = false
				} else {
					sess.exitOnly = sess.def.Version != def.Version
				}
				sess.mu.Unlock()
				continue
			}
			st := strategyx.NewState(sym)
			// 重启恢复：若账本中已有归属本策略的在途持仓，回填至策略状态机，保证退出规则与时间止损接管
			if pos, ok := posBySym[sym]; ok && pos.StrategyID == id {
				st.ConfirmEntry(pos.Side, pos.RuleID, -1, pos.EntryTS.Unix(), pos.EntryPrice)
				if pos.HighestPrice > st.Position.Peak {
					st.Position.Peak = pos.HighestPrice
				}
				if pos.LowestPrice > 0 && (st.Position.Trough == 0 || pos.LowestPrice < st.Position.Trough) {
					st.Position.Trough = pos.LowestPrice
				}
			}
			r.sessions[key] = &liveSession{
				universe: universe, def: def, engine: engine, state: st,
			}
		}
	}
	// An open position owns its original exit policy, even across a restart,
	// a delayed fill, a filter change or removal of the strategy definition.
	for sym, p := range posBySym {
		if p.StrategyID == "" {
			continue
		}
		key := p.StrategyID + "|" + sym
		sess := r.sessions[key]
		var frozen strategyx.Strategy
		if len(p.ExitPolicy) > 0 && json.Unmarshal(p.ExitPolicy, &frozen) == nil && frozen.ID == p.StrategyID {
			if compiled, err := strategyx.Compile(&frozen); err == nil {
				if sess == nil || sess.def.Version != p.StrategyVersion {
					sess = &liveSession{universe: universe, def: &frozen, engine: strategyx.NewEngine(compiled), state: strategyx.NewState(sym)}
					r.sessions[key] = sess
				} else {
					// A definition edited in place can retain the same version.
					sess.mu.Lock()
					sess.def = &frozen
					sess.engine = strategyx.NewEngine(compiled)
					sess.mu.Unlock()
				}
			}
		}
		if sess == nil {
			continue
		}
		sess.mu.Lock()
		sess.exitOnly = !desiredKeys[key] || desired[p.StrategyID] == nil || desired[p.StrategyID].Version != sess.def.Version
		if sess.state.Position == nil {
			sess.state.ConfirmEntry(p.Side, p.RuleID, -1, p.EntryTS.Unix(), p.EntryPrice)
			sess.state.Position.Peak = max(p.HighestPrice, p.EntryPrice)
			if p.LowestPrice > 0 {
				sess.state.Position.Trough = p.LowestPrice
			}
		}
		sess.mu.Unlock()
		desiredKeys[key] = true
	}
	// Keep pending entries alive until their result is known.
	for key := range r.sessions {
		if !desiredKeys[key] {
			sess := r.sessions[key]
			sess.mu.Lock()
			sess.exitOnly = true
			if !sess.inFlightEntry {
				delete(r.sessions, key)
			}
			sess.mu.Unlock()
		}
	}
	reloadKey := strings.Join(order, ",") + "|sessions=" + fmt.Sprint(len(r.sessions))
	if reloadKey != r.reloadLogKey {
		r.reloadLogKey = reloadKey
		slog.Info("live runner sessions reconciled", "sessions", len(r.sessions), "strategies", len(order))
	}
}

// ActiveTargets 返回当前所有处于 ACTIVE（异动激活期）/ ARMED（观察确认期）/ IN_POSITION（持仓中）的策略标的。
func (r *liveRunner) ActiveTargets() []model.ActiveTarget {
	posMap := map[string]model.Position{}
	if r.mgr != nil {
		for _, p := range r.mgr.Positions() {
			posMap[p.Symbol] = p
		}
	}
	r.mu.Lock()
	sessions := make([]*liveSession, 0, len(r.sessions))
	for _, s := range r.sessions {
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
		case "ARMED":
			reason = "前置触发 · 等待二次确认"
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
	if r.hub == nil {
		return
	}
	targets := r.ActiveTargets()
	var b strings.Builder
	for _, t := range targets {
		fmt.Fprintf(&b, "%s|%s|%s|%d|%.4f;", t.StrategyID, t.Symbol, t.Phase, t.RemainBars, t.PositionPnLPct)
	}
	key := b.String()
	r.mu.Lock()
	changed := key != r.activeLogKey
	if changed {
		r.activeLogKey = key
	}
	r.mu.Unlock()
	if changed {
		r.hub.BroadcastEvent("activeTargets", targets)
	}
}

// OnPositionClosed 当某币种持仓被外部路径（手动平仓、紧急全平、全局止盈止损）平掉时，
// 同步清理所有策略会话的本地持仓状态，防止出现幽灵反手或后续无法入场。
func (r *liveRunner) OnPositionClosed(symbol string) {
	r.mu.Lock()
	var matched []*liveSession
	for _, sess := range r.sessions {
		if sess.state.Symbol == symbol {
			matched = append(matched, sess)
		}
	}
	r.mu.Unlock()
	for _, sess := range matched {
		sess.mu.Lock()
		sess.state.ConfirmExit()
		sess.mu.Unlock()
	}
	r.broadcastActiveIfChanged()
}

func (r *liveRunner) scopeSymbols(def *strategyx.Strategy) []string {
	if def.Scope.Type == "symbol" && len(def.Scope.Symbols) > 0 {
		return def.Scope.Symbols
	}
	return symbolsOf(r.eng.Metas())
}

func (r *liveRunner) tickAll(ctx context.Context) {
	r.mu.Lock()
	sessions := make([]*liveSession, 0, len(r.sessions))
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()
	for _, sess := range sessions {
		r.tickSession(ctx, sess)
	}
	r.broadcastActiveIfChanged()
}

const liveBufferMax = 1500

// pollNewBars 从行情引擎取 1m bar、丢弃未收盘尾桶、重采样并把新收盘 bar 追加进会话缓冲。
func (r *liveRunner) pollNewBars(sess *liveSession, symbol string) {
	sess.mu.Lock()
	tf := sess.def.Timeframe
	sess.mu.Unlock()
	src := r.eng.Candles(symbol, liveBufferMax)
	if len(src) == 0 {
		return
	}
	nowMin := time.Now().Unix() / 60 * 60
	closed1m := src
	if closed1m[len(closed1m)-1].TS >= nowMin {
		closed1m = closed1m[:len(closed1m)-1]
	}
	if len(closed1m) == 0 {
		return
	}
	bars := strategyx.ResampleClosedBefore(closed1m, tf, nowMin)
	if len(bars) == 0 {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	var lastTS int64 = -1
	if n := len(sess.candles); n > 0 {
		lastTS = sess.candles[n-1].TS
	}
	for _, b := range bars {
		if b.TS > lastTS {
			sess.candles = append(sess.candles, b)
			lastTS = b.TS
		}
	}
	if len(sess.candles) > liveBufferMax {
		dropped := len(sess.candles) - liveBufferMax
		sess.candles = sess.candles[dropped:]
		adjustStateIndices(sess.state, dropped)
	}
	// 重启恢复的持仓（EntryIdx == -1）：按入场时间戳对齐至 K 线缓冲下标，使时间止损准确生效
	if sess.state.Position != nil && sess.state.Position.EntryIdx < 0 && len(sess.candles) > 0 {
		entryTS := sess.state.Position.EntryTime
		aligned := 0
		for i, c := range sess.candles {
			if c.TS <= entryTS {
				aligned = i
			} else {
				break
			}
		}
		sess.state.Position.EntryIdx = aligned
		sess.state.LastEntryIdx = aligned
	}
}

// adjustStateIndices 缓冲裁剪后同步修正状态内 bar 下标（保持相对位置不变）。
func adjustStateIndices(st *strategyx.State, dropped int) {
	if st.Position != nil {
		st.Position.EntryIdx -= dropped
		if st.Position.EntryIdx < 0 {
			st.Position.EntryIdx = 0
		}
	}
	if st.Armed != nil {
		st.Armed.ArmedIdx -= dropped
		st.Armed.ExpireIdx -= dropped
	}
	if st.ActivatedIdx >= 0 {
		st.ActivatedIdx -= dropped
	}
	if st.ActiveUntilIdx >= 0 {
		st.ActiveUntilIdx -= dropped
	}
	if st.LastEvalIdx >= 0 {
		st.LastEvalIdx -= dropped
	}
	for k, v := range st.RuleLastIdx {
		st.RuleLastIdx[k] = v - dropped
	}
	st.LastEntryIdx -= dropped
}

func (r *liveRunner) tickSession(ctx context.Context, sess *liveSession) {
	if sess.universe != "" && sess.universe != r.cfgMgr.Get().Market.Universe {
		return
	}
	sym := sess.state.Symbol
	r.pollNewBars(sess, sym)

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
	candles := sess.candles
	def := sess.def
	engine := sess.engine
	state := sess.state
	hasPosition := state.Position != nil
	exitOnly := sess.exitOnly
	sess.mu.Unlock()

	now := time.Now()
	cfgNow := r.cfgMgr.Get()
	snap, hasSnap := r.eng.Snapshot(sym, now, cfgNow.Scanner.VolumeSurgeWindowMin, cfgNow.ScannerWindows(), cfgNow.VolatilityWindow(), nil)

	// Filters suppress new risk, never the management of an existing position.
	for _, ex := range def.Filters.ExcludeSymbols {
		if strings.EqualFold(ex, sym) {
			exitOnly = true
		}
	}
	if def.Filters.MinQuoteVolume24h != nil && (!hasSnap || snap.QuoteVolume24h < *def.Filters.MinQuoteVolume24h) {
		exitOnly = true
	}
	if barTS+int64(strategyx.IntervalMinutes(def.Timeframe)*60) < now.Unix()/60*60 {
		exitOnly = true
	}
	if exitOnly && !hasPosition {
		return
	}

	extra := map[string]float64{}
	if hasSnap {
		extra["spreadPct"] = snap.SpreadPct
		extra["quoteVolume24h"] = snap.QuoteVolume24h
		extra["change24hPct"] = snap.Change24hPct
	}
	ev := strategyx.NewEvaluator(candles, extra)

	metrics := ev.SnapshotMetrics(idx)
	if hasSnap {
		metrics["change1mPct"] = snap.Change1mPct
		metrics["change5mPct"] = snap.Change5mPct
		metrics["volatilityPct"] = snap.VolatilityPct
		metrics["volumeRatio"] = snap.VolumeRatio
		metrics["spreadPct"] = snap.SpreadPct
	}

	sess.mu.Lock()
	prevRuleLast := map[string]int{}
	for k, v := range state.RuleLastIdx {
		prevRuleLast[k] = v
	}
	prevLastEntry := state.LastEntryIdx
	prevActIdx := state.ActivatedIdx
	prevArmed := state.Armed != nil
	events := engine.Step(state, ev, idx)
	newlyActivated := def.Activation != nil && state.ActivatedIdx == idx && state.ActivatedIdx != prevActIdx
	newlyArmed := !prevArmed && state.Armed != nil
	armedSide, armedRule := "", ""
	if state.Armed != nil {
		armedSide, armedRule = state.Armed.Side, state.Armed.RuleID
	}
	inFlight := sess.inFlightEntry
	sess.mu.Unlock()

	if newlyActivated {
		r.mgr.RecordAudit(model.AuditEvent{
			Kind:       "ACTIVATED",
			Symbol:     sym,
			StrategyID: def.ID,
			Price:      candles[idx].Close,
			Reason:     fmt.Sprintf("策略%s触发异动激活（保持%d根%s）", def.Name, def.Activation.HoldBars, def.Timeframe),
			Metrics:    metrics,
		})
	}
	if newlyArmed {
		r.mgr.RecordAudit(model.AuditEvent{
			Kind:       "ARMED",
			Symbol:     sym,
			Side:       armedSide,
			StrategyID: def.ID,
			RuleID:     armedRule,
			Price:      candles[idx].Close,
			Reason:     fmt.Sprintf("策略%s前置触发，进入观察确认期", def.Name),
			Metrics:    metrics,
		})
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
				slog.Info("strategy entry suppressed while halted", "strategy", def.ID, "symbol", sym)
				continue
			}
			if inFlight {
				continue
			}
			sess.mu.Lock()
			sess.inFlightEntry = true
			sess.mu.Unlock()
			sig := r.buildSignal(def, sess, e, snap, hasSnap, metrics)
			r.st.AppendSignal(sig)
			r.hub.BroadcastEvent("signal", sig)
			r.eng.MarkTriggered(sym, string(sig.Type), now.Add(time.Duration(cooldownOf(def, e.RuleID))*time.Minute))
			slog.Info("strategy signal", "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", e.Side, "rule", e.RuleID, "reason", sig.Reason)
			if r.nt != nil {
				r.nt.SendAsync("策略信号", fmt.Sprintf("%s %s %s · %s", sym, e.Side, def.Name, sig.Reason))
			}
			usdt := strategyx.SizingNotional(def, ev, e.Index, r.mgr.Equity(), e.Price)
			r.dispatch(func() { r.executeEntry(ctx, sess, def, e, sig, usdt) })
		case "exit":
			// 反手为 [exit, entry] 组合：必须先平后开，串行同 goroutine 执行。
			if i+1 < len(events) && events[i+1].Kind == "entry" {
				entryEv := events[i+1]
				i++
				if halted {
					r.dispatch(func() { r.executeExit(ctx, sess, def, e, metrics) })
					continue
				}
				sig := r.buildSignal(def, sess, entryEv, snap, hasSnap, metrics)
				r.st.AppendSignal(sig)
				r.hub.BroadcastEvent("signal", sig)
				r.eng.MarkTriggered(sym, string(sig.Type), now.Add(time.Duration(cooldownOf(def, entryEv.RuleID))*time.Minute))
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
				slog.Info("strategy reverse signal", "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", entryEv.Side, "rule", entryEv.RuleID, "reason", sig.Reason)
				if r.nt != nil {
					r.nt.SendAsync("策略反手信号", fmt.Sprintf("%s %s %s · %s", sym, entryEv.Side, def.Name, sig.Reason))
				}
				sess.mu.Lock()
				sess.inFlightEntry = true
				sess.mu.Unlock()
				usdt := strategyx.SizingNotional(def, ev, entryEv.Index, r.mgr.Equity(), entryEv.Price)
				r.dispatch(func() {
					prevLast, prevRule, reqUsdt, m := prevLastEntry, prevRuleLast, usdt, metrics
					if r.executeExitSync(ctx, sess, def, e, m) {
						r.executeEntry(ctx, sess, def, entryEv, sig, reqUsdt)
					} else {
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
			r.dispatch(func() { r.executeExit(ctx, sess, def, e, metrics) })
		case "scaleOut":
			r.dispatch(func() { r.executeScaleOut(ctx, sess, def, e, metrics) })
		}
	}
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

func (r *liveRunner) buildSignal(def *strategyx.Strategy, sess *liveSession, e strategyx.Event, snap model.Snapshot, hasSnap bool, metrics map[string]float64) model.Signal {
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
	sig := model.Signal{
		ID: r.sigSeq.Add(1), Symbol: sess.state.Symbol, Universe: sess.universe,
		Type: model.SignalType(ruleName), Side: e.Side, Price: e.Price,
		Reason:     fmt.Sprintf("策略%s@%d·%s", def.Name, def.Version, ruleName),
		StrategyID: def.ID, StrategyName: def.Name, StrategyVersion: def.Version, RuleID: e.RuleID,
		Metrics: metrics,
		TS:      time.Unix(e.Time+tfSec, 0),
	}
	if hasSnap {
		sig.Change1m, sig.Change5m = snap.Change1mPct, snap.Change5mPct
		sig.VolRatio, sig.SpreadPct = snap.VolumeRatio, snap.SpreadPct
	}
	return sig
}

func (r *liveRunner) executeEntry(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, sig model.Signal, usdt float64) {
	defer func() {
		sess.mu.Lock()
		sess.inFlightEntry = false
		sess.mu.Unlock()
	}()
	policy, err := json.Marshal(def)
	if err != nil {
		slog.Error("unable to freeze strategy", "err", err)
		return
	}
	sig.ExitPolicy = policy
	order, err := r.mgr.OpenFromSignalWithSize(ctx, sig, usdt)
	if err != nil {
		slog.Info("strategy signal not executed", "strategy", def.ID, "symbol", sig.Symbol, "err", err)
		r.hub.BroadcastEvent("signalRejected", map[string]any{"symbol": sig.Symbol, "error": err.Error()})
		return
	}
	sess.mu.Lock()
	if sess.state.Position == nil {
		sess.state.ConfirmEntry(e.Side, e.RuleID, e.Index, e.Time, order.FilledPx)
	}
	sess.mu.Unlock()
	r.broadcastActiveIfChanged()
}

func (r *liveRunner) executeExit(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, metrics map[string]float64) {
	r.executeExitSync(ctx, sess, def, e, metrics)
}

// executeExitSync 执行离场并报告是否已回到空仓状态（反手串行编排用）。
// 仅当持仓归属本策略（或无归属旧单）时平仓；持仓已被其他路径平掉则同步清理状态。
func (r *liveRunner) executeExitSync(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, metrics map[string]float64) bool {
	sym := sess.state.Symbol
	pos, found := findPosition(r.mgr.Positions(), sym)
	clear := func() bool {
		sess.mu.Lock()
		sess.state.ConfirmExit()
		sess.mu.Unlock()
		r.broadcastActiveIfChanged()
		return true
	}
	if found && pos.StrategyID != "" && pos.StrategyID != def.ID {
		slog.Warn("strategy exit skipped: position owned by another strategy", "strategy", def.ID, "symbol", sym, "owner", pos.StrategyID)
		return clear()
	}
	if !found {
		return clear()
	}
	detail := e.Detail
	if detail == "" {
		detail = strategyx.ExitReasonLabel(e.Reason, pos.Side)
	}
	reason := fmt.Sprintf("策略退出:%s·%s", def.Name, detail)
	if _, _, err := r.mgr.ClosePositionWithMetrics(ctx, sym, reason, metrics); err != nil {
		if strings.Contains(err.Error(), "no open position") {
			return clear()
		}
		r.mgr.RecordAudit(model.AuditEvent{
			Kind:       "EXIT_FAILED",
			Symbol:     sym,
			Side:       pos.Side,
			StrategyID: def.ID,
			RuleID:     e.RuleID,
			Price:      e.Price,
			Reason:     reason,
			Detail:     err.Error(),
			Metrics:    metrics,
		})
		slog.Warn("strategy exit failed, will retry on next bar", "strategy", def.ID, "symbol", sym, "err", err)
		return false
	}
	return clear()
}

func (r *liveRunner) executeScaleOut(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, metrics map[string]float64) {
	sym := sess.state.Symbol
	pos, found := findPosition(r.mgr.Positions(), sym)
	if !found || (pos.StrategyID != "" && pos.StrategyID != def.ID) {
		return
	}
	reason := fmt.Sprintf("策略分批止盈:%s@%.2f%%", def.Name, e.AtPct)
	if e.Detail != "" {
		reason = fmt.Sprintf("策略分批止盈:%s·%s", def.Name, e.Detail)
	}
	if _, _, err := r.mgr.ClosePositionFractionWithMetrics(ctx, sym, reason, e.Fraction, metrics); err != nil {
		slog.Warn("strategy scale-out failed", "strategy", def.ID, "symbol", sym, "err", err)
		if !strings.Contains(err.Error(), "no open position") {
			sess.mu.Lock()
			if sess.state.Position != nil {
				delete(sess.state.Position.ScaleOutDone, e.ScaleOutIdx)
			}
			sess.mu.Unlock()
		}
		return
	}
	if _, still := findPosition(r.mgr.Positions(), sym); !still {
		sess.mu.Lock()
		sess.state.ConfirmExit()
		sess.mu.Unlock()
	}
}

func findPosition(list []model.Position, symbol string) (model.Position, bool) {
	for _, p := range list {
		if p.Symbol == symbol {
			return p, true
		}
	}
	return model.Position{}, false
}

func itoa(v int) string { return fmt.Sprintf("%d", v) }
