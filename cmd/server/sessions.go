package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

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
		if err := def.ValidateLiveTimeframe(); err != nil {
			slog.Warn("unsupported live timeframe", "id", def.ID, "err", err)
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

	// Serialize the position read with OnPositionClosed, so a stale snapshot
	// cannot reattach an already-closed position to a session.
	r.mu.Lock()
	defer r.mu.Unlock()
	posBySym := map[string]model.Position{}
	for _, p := range r.mgr.Positions() {
		posBySym[p.Symbol] = p
	}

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
					if sess.inFlightEntry {
						sess.mu.Unlock()
						continue
					}
					if sess.def.Timeframe != def.Timeframe {
						// Bar indices, armed rules and cooldown all refer to the old period.
						r.sessions[key] = &liveSession{universe: universe, def: def, engine: engine, state: strategyx.NewState(sym)}
						sess.mu.Unlock()
						continue
					}
					sess.def = def
					sess.engine = engine
					sess.exitOnly = false
				}
				sess.mu.Unlock()
				continue
			}
			r.sessions[key] = &liveSession{
				universe: universe, def: def, engine: engine, state: strategyx.NewState(sym),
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
				if sess == nil || sess.def.Version != p.StrategyVersion || sess.def.Timeframe != frozen.Timeframe {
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
		if sess == nil && len(p.ExitPolicy) == 0 && desired[p.StrategyID] != nil {
			// Older ledgers did not freeze the definition. Keep the enabled
			// strategy available for exits even if its scope has since shrunk.
			sess = &liveSession{universe: universe, def: desired[p.StrategyID], engine: compiled[p.StrategyID], state: strategyx.NewState(sym)}
			r.sessions[key] = sess
		}
		if sess == nil {
			continue
		}
		sess.mu.Lock()
		// Deleting and recreating a definition can reuse both ID and version.
		sess.exitOnly = !desiredKeys[key] || !reflect.DeepEqual(desired[p.StrategyID], sess.def)
		if sess.state.Position == nil || sess.entryID != p.EntryClientID {
			sess.entryID = p.EntryClientID
			sess.alignEntry = true
			sess.state.ConfirmEntry(p.Side, p.RuleID, -1, p.EntryTS.Unix(), p.EntryPrice)
			sess.state.Position.Peak = max(p.HighestPrice, p.EntryPrice)
			if p.LowestPrice > 0 {
				sess.state.Position.Trough = p.LowestPrice
			}
		}
		for _, step := range p.ScaleOutSteps {
			if step > 0 {
				sess.state.Position.ScaleOutDone[step-1] = true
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

func (r *liveRunner) scopeSymbols(def *strategyx.Strategy) []string {
	var symbols []string
	if def.Scope.Type == "symbol" && len(def.Scope.Symbols) > 0 {
		for _, sym := range def.Scope.Symbols {
			if meta, ok := r.eng.Meta(sym); ok && !meta.ExitOnly {
				symbols = append(symbols, sym)
			}
		}
		return symbols
	}
	for _, meta := range r.eng.Metas() {
		if !meta.ExitOnly {
			symbols = append(symbols, meta.Symbol)
		}
	}
	return symbols
}

const liveBufferMax = model.MinuteHistoryLimit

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
	if pos := sess.state.Position; pos != nil && sess.alignEntry {
		// EntryIdx represents the last close at or before the fill, just as in
		// the backtest. For older entries count elapsed periods before the ring.
		period := int64(strategyx.IntervalMinutes(tf)) * 60
		aligned := -1
		if first := sess.candles[0].TS; pos.EntryTime > 0 && pos.EntryTime < first {
			aligned -= int(first/period - pos.EntryTime/period)
		} else {
			for i, c := range sess.candles {
				if c.TS+period > pos.EntryTime {
					break
				}
				aligned = i
			}
		}
		pos.EntryIdx, sess.state.LastEntryIdx = aligned, aligned
		// Late history can still append pre-entry bars until the first newer close.
		sess.alignEntry = sess.candles[len(sess.candles)-1].TS+period < pos.EntryTime
	}
}

// adjustStateIndices 缓冲裁剪后同步修正状态内 bar 下标（保持相对位置不变）。
func adjustStateIndices(st *strategyx.State, dropped int) {
	if st.Position != nil {
		// Negative indices preserve the elapsed bars beyond the ring window.
		st.Position.EntryIdx -= dropped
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
