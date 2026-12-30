package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// reload 依存储装载已启用策略并对账会话集（新增建会话、消失或缩容的销毁、空仓定义变更重置观察，已有持仓保留冻结退出策略）。
func (r *liveRunner) reload() {
	route, _ := r.currentSource()
	universe := route.universe
	list, err := r.stratStore.List()
	if err != nil {
		slog.Warn("strategy list failed", "account", r.accountID, "err", err)
	}
	memoryErr := r.memory.load()
	if memoryErr != nil {
		slog.Error("策略状态读取失败，暂停依赖记忆的策略入场", "account", r.accountID, "err", memoryErr)
	}
	desired := map[string]*strategyx.Strategy{}
	compiled := map[string]*strategyx.Engine{}
	order := []string{}
	for _, def := range list {
		if !def.Enabled || memoryErr != nil && def.UsesMemory() {
			continue
		}
		if err := def.ValidateLiveTimeframe(); err != nil {
			slog.Warn("unsupported live timeframe", "account", r.accountID, "id", def.ID, "err", err)
			continue
		}
		if err := def.ValidateLiveTriggers(universe); err != nil {
			slog.Warn("策略不支持当前市场，暂停入场", "account", r.accountID, "id", def.ID, "err", err)
			continue
		}
		cs, err := strategyx.Compile(def)
		if err != nil {
			slog.Warn("strategy compile failed, skipped", "account", r.accountID, "id", def.ID, "err", err)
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
		if p.Universe != "" && p.Universe != universe {
			continue
		}
		if prev, found := posBySym[p.Symbol]; found && prev.StrategyID != "" && p.StrategyID == "" {
			continue
		}
		posBySym[p.Symbol] = p
	}

	if universe != r.cfgMgr.Get().Market.Universe {
		return
	}
	if r.sessionEpoch != route.epoch {
		// A switch away and back between reconciliations can have the same
		// market name. Restore positions from the ledger on fresh clocks.
		clear(r.sessions)
		r.references = liveMarket{}
		r.sessionEpoch = route.epoch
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
			sess := r.sessions[key]
			if sess != nil {
				sess.mu.Lock()
				if p, held := posBySym[sym]; !held || p.StrategyID != id {
					if sess.inFlightEntry {
						sess.mu.Unlock()
						continue
					}
					if sess.state.Position != nil {
						// The ledger can change between the positions snapshot and
						// acquiring this session lock. Don't erase a newer fill.
						if _, present := r.ownedPosition(universe, sym, id, sess.entryID); present {
							sess.mu.Unlock()
							continue
						}
						sess.confirmFlat(r.now().UnixMilli())
					}
					changed := !reflect.DeepEqual(sess.def, def)
					if sess.def.Timeframe != def.Timeframe || changed && (sess.def.UsesMemory() || def.UsesMemory()) {
						// A new workflow can require confirmed bars and a longer
						// window even if the primary timeframe did not change.
						replacement := &liveSession{universe: universe, sourceEpoch: route.epoch, def: def, engine: engine, state: strategyx.NewState(sym)}
						if sess.def.Timeframe == def.Timeframe {
							// Re-fetch history without resubmitting the last consumed close.
							replacement.lastEvalTS = sess.lastEvalTS
						}
						r.bindMemory(replacement, false)
						r.sessions[key] = replacement
						sess.mu.Unlock()
						continue
					}
					// 规则名称和版本均可复用，旧条件产生的观察期不能交给新定义。
					if changed {
						sess.resetEventClocks()
						sess.state.ResetMemory()
						sess.memory = nil
					}
					sess.def = def
					sess.engine = engine
					sess.observePool(true)
					sess.exitOnly = false
					r.bindMemory(sess, false)
				}
				sess.mu.Unlock()
				continue
			}
			sess = &liveSession{
				universe: universe, sourceEpoch: route.epoch, def: def, engine: engine, state: strategyx.NewState(sym),
			}
			if p, held := posBySym[sym]; !held || p.StrategyID != id {
				r.bindMemory(sess, false)
			}
			r.sessions[key] = sess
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
		if len(p.ExitPolicy) > 0 {
			if err := json.Unmarshal(p.ExitPolicy, &frozen); err != nil || !p.MatchesFrozenStrategy(frozen.ID, frozen.Version) {
				// 持仓声明有冻结规则却无法读取时，不能借用同名策略产生新订单。
				slog.Error("invalid frozen strategy identity", "account", r.accountID, "symbol", sym, "strategy", p.StrategyID, "err", err)
				delete(desiredKeys, key)
				continue
			}
			if compiled, err := strategyx.CompileFrozen(&frozen); err == nil {
				if compiled.FrozenWarning != "" {
					if sess == nil || !reflect.DeepEqual(sess.def, compiled.Def) {
						slog.Warn("frozen strategy degraded", "account", r.accountID, "strategy", frozen.ID, "symbol", sym, "err", compiled.FrozenWarning)
					}
					frozen = *compiled.Def
				}
				if sess == nil || sess.def.Version != p.StrategyVersion || sess.def.Timeframe != frozen.Timeframe {
					sess = &liveSession{universe: universe, sourceEpoch: route.epoch, def: &frozen, engine: strategyx.NewEngine(compiled), state: strategyx.NewState(sym)}
					r.sessions[key] = sess
				} else {
					// A definition edited in place can retain the same version.
					sess.mu.Lock()
					if !reflect.DeepEqual(sess.def, &frozen) {
						sess.resetEventClocks()
						sess.state.ResetMemory()
						sess.memory = nil
					}
					sess.def = &frozen
					sess.engine = strategyx.NewEngine(compiled)
					sess.mu.Unlock()
				}
			} else {
				delete(desiredKeys, key)
				slog.Error("frozen strategy restore failed", "account", r.accountID, "strategy", p.StrategyID, "symbol", sym, "err", err)
				continue
			}
		}
		if sess == nil && len(p.ExitPolicy) == 0 && desired[p.StrategyID] != nil {
			// Older ledgers did not freeze the definition. Keep the enabled
			// strategy available for exits even if its scope has since shrunk.
			sess = &liveSession{universe: universe, sourceEpoch: route.epoch, def: desired[p.StrategyID], engine: compiled[p.StrategyID], state: strategyx.NewState(sym)}
			r.sessions[key] = sess
		}
		if sess == nil {
			continue
		}
		meta, monitored := r.eng.Meta(sym)
		sess.mu.Lock()
		sess.observePool(monitored && !meta.ExitOnly && sess.def.SupportsContract(meta.ContractType))
		// Deleting and recreating a definition can reuse both ID and version.
		sess.exitOnly = !desiredKeys[key] || !reflect.DeepEqual(desired[p.StrategyID], sess.def)
		r.bindMemory(sess, true)
		if sess.state.Position == nil || sess.entryID != p.EntryClientID {
			sess.restoreFill(p, -1)
		} else {
			sess.state.Position.SyncFills(p)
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
	r.installClocks(route, desired, compiled)
	if reloadKey != r.reloadLogKey {
		r.reloadLogKey = reloadKey
		slog.Info("live runner sessions reconciled", "account", r.accountID, "sessions", len(r.sessions), "strategies", len(order))
	}
}

func (s *liveSession) resetEventClocks() {
	s.eventVersion++
	s.eventCache = nil
	s.state.ResetEventState()
	s.eventAsOf = 0
	s.closeThrough = nil
	s.missingClose = nil
	s.retryClockAt = 0
	s.retryPrimaryAt = 0
	s.protectCloseAt = 0
	s.clockWarnings = nil
}

// Sync confirmed late and partial entries on the account loop before the
// next evaluation. The synchronous call owns its position until it returns.
// A replaced or edited policy must go through the full frozen-policy reload.
func (r *liveRunner) attachRecentFills() {
	r.flushSettledMemory()
	if !r.clocks.fillsChanged.Swap(false) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.mgr.Positions() {
		if p.StrategyID == "" || p.EntryClientID == "" {
			continue
		}
		s := r.sessions[p.StrategyID+"|"+p.Symbol]
		if s == nil || p.Universe != "" && p.Universe != s.universe || s.def.Version != p.StrategyVersion {
			continue
		}
		s.mu.Lock()
		if !s.inFlightEntry {
			if s.state.Position != nil && p.EntryClientID == s.entryID {
				s.state.Position.SyncFills(p)
			} else if s.state.Position == nil {
				var frozen strategyx.Strategy
				if json.Unmarshal(p.ExitPolicy, &frozen) == nil && reflect.DeepEqual(s.def, &frozen) {
					s.restoreFill(p, len(s.candles)-1)
				}
			}
		}
		s.mu.Unlock()
	}
}

func (r *liveRunner) scopeSymbols(def *strategyx.Strategy) []string {
	var symbols []string
	if def.Scope.Type == "symbol" {
		for _, sym := range def.Scope.Symbols {
			sym = strings.ToUpper(strings.TrimSpace(sym))
			if meta, ok := r.eng.Meta(sym); ok && !meta.ExitOnly && def.SupportsContract(meta.ContractType) {
				symbols = append(symbols, sym)
			}
		}
		return symbols
	}
	for _, meta := range r.eng.Metas() {
		if !meta.ExitOnly && def.SupportsContract(meta.ContractType) {
			symbols = append(symbols, meta.Symbol)
		}
	}
	return symbols
}

const liveBufferMax = model.MinuteHistoryLimit

// pollNewBars 从行情引擎取 1m bar、丢弃未收盘尾桶、重采样并把新收盘 bar 追加进会话缓冲。
func (r *liveRunner) pollNewBars(sess *liveSession, symbol string) {
	r.pollNewBarsBefore(sess, symbol, r.now().Unix()/60*60, nil)
}

func (r *liveRunner) pollNewBarsBefore(sess *liveSession, symbol string, nowMin int64, primary map[strategyx.SeriesKey][]model.Candle) {
	sess.mu.Lock()
	tf := sess.def.Timeframe
	period := int64(strategyx.IntervalMinutes(tf)) * 60
	dependent := len(sess.def.Sources)+len(sess.def.Rankings) > 0
	current := len(sess.candles) > 0 && !sess.alignEntry && sess.lastEvalTS > 0 && sess.lastEvalTS+period == strategyx.MarketClosedAt(nowMin, tf)
	sess.mu.Unlock()
	if current || period <= 0 {
		return
	}
	key := strategyx.SeriesKey{Symbol: symbol, Timeframe: tf}
	bars, ok := primary[key]
	if !ok {
		src := r.eng.Candles(symbol, liveBufferMax)
		bars = strategyx.ResampleClosedBefore(src, tf, nowMin)
		if dependent && primary != nil {
			primary[key] = bars
		}
	}
	if len(bars) == 0 {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.appendClosed(bars, period)
}

// Called under the session lock. Confirmed exchange series and legacy
// sampled primary series share exactly the same indexing and fill alignment.
func (sess *liveSession) appendClosed(bars []model.Candle, period int64) {
	var lastTS int64 = -1
	if n := len(sess.candles); n > 0 {
		lastTS = sess.candles[n-1].TS
	}
	for _, b := range bars {
		if b.TS > lastTS {
			if len(sess.candles) > 0 && b.TS != lastTS+period {
				sess.state.RestartWindow(int((b.TS - sess.candles[0].TS) / period))
				sess.candles = nil
			}
			sess.eventCache = nil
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
	st.ShiftArmed(dropped)
	if st.ActivatedIdx >= 0 {
		st.ActivatedIdx -= dropped
	}
	if st.ActiveUntilIdx >= 0 && !st.Memory.PermanentActive {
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
