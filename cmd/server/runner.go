package main

import (
	"context"
	"fmt"
	"log/slog"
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
	eng        *market.Engine
	mgr        *execution.Manager
	st         store.Store
	hub        *api.Hub
	nt         *notify.Notifier
	cfgMgr     *config.Manager
	stratStore strategyx.StrategyStore

	mu          sync.Mutex
	sessions    map[string]*liveSession
	sigSeq      atomic.Int64
	reloadLogKey string // 上次 reload 日志指纹（会话集合未变时不重复打日志，5s 对账太频繁）
}

type liveSession struct {
	mu         sync.Mutex // 保护 state 与 candles 的并发确认（执行 goroutine 回写成交）
	def        *strategyx.Strategy
	engine     *strategyx.Engine
	state      *strategyx.State
	candles    []model.Candle // 已收盘 bar（策略周期），追加式缓冲
	lastEvalTS int64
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

func (r *liveRunner) run(ctx context.Context) {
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

// reload 依存储装载已启用策略并对账会话集（新增建会话、消失的销毁、定义变更换引擎保留状态）。
func (r *liveRunner) reload() {
	list, err := r.stratStore.List()
	if err != nil {
		slog.Warn("strategy list failed", "err", err)
	}
	desired := map[string]*strategyx.Strategy{}
	order := []string{}
	for _, def := range list {
		// 内置策略的实盘启停与页头旧开关（config.strategy.enabled）联动，迁移期保持一致。
		if def.ID == strategyx.DefaultStrategyID {
			def.Enabled = r.cfgMgr.Get().Strategy.Enabled
		}
		if !def.Enabled {
			continue
		}
		if _, err := strategyx.Compile(def); err != nil {
			slog.Warn("strategy compile failed, skipped", "id", def.ID, "err", err)
			continue
		}
		desired[def.ID] = def
		order = append(order, def.ID)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	// 销毁不再期望的会话。
	for key, sess := range r.sessions {
		if _, ok := desired[sess.def.ID]; !ok {
			delete(r.sessions, key)
		}
	}
	for _, id := range order {
		def := desired[id]
		cs, err := strategyx.Compile(def)
		if err != nil {
			continue
		}
		engine := strategyx.NewEngine(cs)
		for _, sym := range r.scopeSymbols(def) {
			key := id + "|" + sym
			if sess, ok := r.sessions[key]; ok {
				sess.mu.Lock()
				sess.def = def
				sess.engine = engine
				sess.mu.Unlock()
				continue
			}
			r.sessions[key] = &liveSession{
				def: def, engine: engine, state: strategyx.NewState(sym),
			}
		}
	}
	reloadKey := strings.Join(order, ",") + "|sessions=" + fmt.Sprint(len(r.sessions))
	if reloadKey != r.reloadLogKey {
		r.reloadLogKey = reloadKey
		slog.Info("live runner sessions reconciled", "sessions", len(r.sessions), "strategies", len(order))
	}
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
}

const liveBufferMax = 1500

// pollNewBars 从行情引擎取 1m bar、丢弃未收盘尾桶、重采样并把新收盘 bar 追加进会话缓冲。
func (r *liveRunner) pollNewBars(sess *liveSession, symbol string) {
	sess.mu.Lock()
	tf := sess.def.Timeframe
	sess.mu.Unlock()
	src := r.eng.Candles(symbol, 500)
	if len(src) == 0 {
		return
	}
	// Engine.Candles1m 末桶为当前进行中分钟，未收盘不可判定，丢弃。
	closed1m := src[:len(src)-1]
	bars := strategyx.Resample(closed1m, tf)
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
}

// adjustStateIndices 缓冲裁剪后同步修正状态内 bar 下标（保持相对位置不变）。
func adjustStateIndices(st *strategyx.State, dropped int) {
	if st.Position != nil {
		st.Position.EntryIdx -= dropped
		if st.Position.EntryIdx < 0 {
			st.Position.EntryIdx = 0
		}
	}
	for k, v := range st.RuleLastIdx {
		st.RuleLastIdx[k] = v - dropped
	}
	st.LastEntryIdx -= dropped
}

func (r *liveRunner) tickSession(ctx context.Context, sess *liveSession) {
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
	sess.mu.Unlock()

	now := time.Now()
	cfgNow := r.cfgMgr.Get()
	snap, hasSnap := r.eng.Snapshot(sym, now, cfgNow.Strategy.VolumeSurgeWindowMin, cfgNow.ScannerWindows(), cfgNow.VolatilityWindow(), nil)

	// 前置过滤：黑名单/成交额不满足则本根跳过（状态不变）。
	for _, ex := range def.Filters.ExcludeSymbols {
		if strings.EqualFold(ex, sym) {
			return
		}
	}
	if def.Filters.MinQuoteVolume24h != nil && hasSnap && snap.QuoteVolume24h < *def.Filters.MinQuoteVolume24h {
		return
	}

	extra := map[string]float64{}
	if hasSnap {
		extra["spreadPct"] = snap.SpreadPct
		extra["quoteVolume24h"] = snap.QuoteVolume24h
		extra["change24hPct"] = snap.Change24hPct
	}
	ev := strategyx.NewEvaluator(candles, extra)

	sess.mu.Lock()
	events := engine.Step(state, ev, idx)
	sess.mu.Unlock()
	if len(events) == 0 {
		return
	}

	halted := r.mgr.Halted()
	for i := 0; i < len(events); i++ {
		e := events[i]
		switch e.Kind {
		case "entry":
			if halted {
				slog.Info("strategy entry suppressed while halted", "strategy", def.ID, "symbol", sym)
				continue
			}
			sig := r.buildSignal(def, sess, e, snap, hasSnap)
			r.st.AppendSignal(sig)
			r.hub.BroadcastEvent("signal", sig)
			r.eng.MarkTriggered(sym, string(sig.Type), now.Add(time.Duration(cooldownOf(def, e.RuleID))*time.Minute))
			slog.Info("strategy signal", "strategy", def.ID+"@"+itoa(def.Version), "symbol", sym, "side", e.Side, "rule", e.RuleID, "reason", sig.Reason)
			if r.nt != nil {
				r.nt.SendAsync("策略信号", fmt.Sprintf("%s %s %s · %s", sym, e.Side, def.Name, sig.Reason))
			}
			go r.executeEntry(ctx, sess, def, e, sig)
		case "exit":
			// 反手为 [exit, entry] 组合：必须先平后开，串行同 goroutine 执行。
			if i+1 < len(events) && events[i+1].Kind == "entry" {
				entryEv := events[i+1]
				i++
				if halted {
					go r.executeExit(ctx, sess, def, e)
					continue
				}
				sig := r.buildSignal(def, sess, entryEv, snap, hasSnap)
				r.st.AppendSignal(sig)
				r.hub.BroadcastEvent("signal", sig)
				go func() {
					if r.executeExitSync(ctx, sess, def, e) {
						r.executeEntry(ctx, sess, def, entryEv, sig)
					}
				}()
				continue
			}
			go r.executeExit(ctx, sess, def, e)
		case "scaleOut":
			go r.executeScaleOut(ctx, sess, def, e)
		}
	}
}

func cooldownOf(def *strategyx.Strategy, ruleID string) int {
	for _, r := range def.EntryRules {
		if r.ID == ruleID {
			return r.CooldownMin
		}
	}
	return def.EntryRules[0].CooldownMin
}

func (r *liveRunner) buildSignal(def *strategyx.Strategy, sess *liveSession, e strategyx.Event, snap model.Snapshot, hasSnap bool) model.Signal {
	ruleName := e.RuleID
	for _, er := range def.EntryRules {
		if er.ID == e.RuleID {
			ruleName = er.Name
		}
	}
	tfSec := int64(strategyx.IntervalMinutes(def.Timeframe)) * 60
	if tfSec <= 0 {
		tfSec = 60
	}
	sig := model.Signal{
		ID: r.sigSeq.Add(1), Symbol: sess.state.Symbol,
		Type: model.SignalType(ruleName), Side: e.Side, Price: e.Price,
		Reason:     fmt.Sprintf("策略%s@%d·%s", def.Name, def.Version, ruleName),
		StrategyID: def.ID, StrategyVersion: def.Version, RuleID: e.RuleID,
		TS: time.Unix(e.Time+tfSec, 0),
	}
	if hasSnap {
		sig.Change1m, sig.Change5m = snap.Change1mPct, snap.Change5mPct
		sig.VolRatio, sig.SpreadPct = snap.VolumeRatio, snap.SpreadPct
	}
	return sig
}

func (r *liveRunner) executeEntry(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event, sig model.Signal) {
	usdt := sizingUsdt(def, r.mgr.Equity())
	order, err := r.mgr.OpenFromSignalWithSize(ctx, sig, usdt)
	if err != nil {
		slog.Info("strategy signal not executed", "strategy", def.ID, "symbol", sig.Symbol, "err", err)
		r.hub.BroadcastEvent("signalRejected", map[string]any{"symbol": sig.Symbol, "error": err.Error()})
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.state.Position == nil {
		sess.state.ConfirmEntry(e.Side, e.RuleID, e.Index, e.Time, order.FilledPx)
	}
}

func (r *liveRunner) executeExit(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event) {
	r.executeExitSync(ctx, sess, def, e)
}

// executeExitSync 执行离场并报告是否已回到空仓状态（反手串行编排用）。
// 仅当持仓归属本策略（或无归属旧单）时平仓；持仓已被其他路径平掉则同步清理状态。
func (r *liveRunner) executeExitSync(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event) bool {
	sym := sess.state.Symbol
	pos, found := findPosition(r.mgr.Positions(), sym)
	clear := func() bool {
		sess.mu.Lock()
		sess.state.ConfirmExit()
		sess.mu.Unlock()
		return true
	}
	if found && pos.StrategyID != "" && pos.StrategyID != def.ID {
		slog.Warn("strategy exit skipped: position owned by another strategy", "strategy", def.ID, "symbol", sym, "owner", pos.StrategyID)
		return clear()
	}
	if !found {
		return clear()
	}
	reason := fmt.Sprintf("策略退出:%s(%s)", def.Name, e.Reason)
	if _, _, err := r.mgr.ClosePosition(ctx, sym, reason); err != nil {
		if strings.Contains(err.Error(), "no open position") {
			return clear()
		}
		slog.Warn("strategy exit failed, will retry on next bar", "strategy", def.ID, "symbol", sym, "err", err)
		return false
	}
	return clear()
}

func (r *liveRunner) executeScaleOut(ctx context.Context, sess *liveSession, def *strategyx.Strategy, e strategyx.Event) {
	sym := sess.state.Symbol
	pos, found := findPosition(r.mgr.Positions(), sym)
	if !found || (pos.StrategyID != "" && pos.StrategyID != def.ID) {
		return
	}
	reason := fmt.Sprintf("策略分批止盈:%s@%.2f%%", def.Name, e.AtPct)
	if _, _, err := r.mgr.ClosePositionFraction(ctx, sym, reason, e.Fraction); err != nil {
		slog.Warn("strategy scale-out failed", "strategy", def.ID, "symbol", sym, "err", err)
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

func sizingUsdt(def *strategyx.Strategy, equity float64) float64 {
	switch def.Position.Sizing.Mode {
	case "pctEquity":
		return equity * def.Position.Sizing.Value / 100
	default:
		return def.Position.Sizing.Value
	}
}

func itoa(v int) string { return fmt.Sprintf("%d", v) }
