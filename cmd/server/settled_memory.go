package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// A delayed opening and its full close can both settle between position
// snapshots. Keep these facts separate from the lossy market-event queues.
// Each one retires a real holding, including on an unselected market.
type settledClosures struct {
	mu      sync.Mutex
	pending []model.StrategyClose
}

func (r *liveRunner) queueStrategyClose(closed model.StrategyClose) {
	q := &r.clocks.closed
	q.mu.Lock()
	q.pending = append(q.pending, closed)
	q.mu.Unlock()
	select {
	case r.clocks.ready <- struct{}{}:
	default:
	}
}

// Consumed only by this account's runner. A failed initial load leaves the
// closures pending for the next reconciliation.
func (r *liveRunner) flushSettledMemory() {
	if r.memory.cache == nil {
		return
	}
	q := &r.clocks.closed
	q.mu.Lock()
	batch := q.pending
	q.pending = nil
	q.mu.Unlock()
	for _, closed := range batch {
		p := closed.Position
		var def strategyx.Strategy
		if p.StrategyID == "" || p.StrategyVersion <= 0 || p.EntryClientID == "" || p.Universe == "" || p.Symbol == "" ||
			closed.At.IsZero() || closed.At.Before(p.EntryTS) || json.Unmarshal(p.ExitPolicy, &def) != nil ||
			def.ID != p.StrategyID || def.Version != p.StrategyVersion || !def.UsesMemory() {
			continue
		}
		key := strategyx.MemoryKey{StrategyID: p.StrategyID, Version: p.StrategyVersion, Revision: def.SwitchRevision, Universe: p.Universe, Symbol: p.Symbol}
		r.applyStrategyClose(key, &def, p, closed.At.UnixMilli())
	}
}

func (r *liveRunner) applyStrategyClose(key strategyx.MemoryKey, def *strategyx.Strategy, p model.Position, ms int64) {
	r.mu.Lock()
	s := r.sessions[p.StrategyID+"|"+p.Symbol]
	r.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.memory != nil && s.memory.key == key {
			// Never close a replacement entry or repeat the ordinary close
			// callback after it has already advanced this very session.
			if s.state.Position != nil {
				if s.entryID == p.EntryClientID {
					s.confirmFlat(ms)
				}
				return
			}
			if s.entryID == p.EntryClientID || s.state.Memory.ChangedAtMS > ms {
				return
			}
			s.state.RestorePosition(p, len(s.candles)-1)
			s.entryID = p.EntryClientID
			s.confirmFlat(ms)
			return
		}
	}

	// The market or symbol left the active sessions. Derive the entry route
	// and the optional onExit destination from its own immutable policy.
	// Preserve the checkpoint's close watermarks and cooldowns.
	j := &r.memory
	j.mu.Lock()
	saved := j.cache[key]
	j.mu.Unlock()
	if saved.EntryID != "" && saved.EntryID != p.EntryClientID || saved.Memory.ChangedAtMS > ms {
		return
	}
	state := strategyx.NewState(p.Symbol)
	if err := state.RestoreCheckpoint(saved, def); err != nil {
		slog.Error("全平后无法恢复策略状态", "account", r.accountID, "strategy", key.StrategyID, "symbol", key.Symbol, "err", err)
		return
	}
	state.RestorePosition(p, -1)
	state.ConfirmExitAt(ms)
	saved.Memory, saved.EntryID = state.Memory, ""
	j.update(key, saved)
}

// A desk or the legacy reconciler may finish after runUntil's own drain.
// Called after both producers and the asynchronous journal writer have stopped.
func (r *liveRunner) drainSettledMemory() {
	if r.memory.cache == nil {
		q := &r.clocks.closed
		q.mu.Lock()
		pending := len(q.pending)
		q.mu.Unlock()
		if pending != 0 {
			slog.Error("停止时策略状态尚未读入，无法合并全平记录", "account", r.accountID, "pending", pending)
		}
		return
	}
	r.flushSettledMemory()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.memory.flush(ctx); err != nil {
		slog.Error("停止时未能保存最终成交状态", "account", r.accountID, "err", err)
	}
}
