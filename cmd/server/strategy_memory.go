package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type checkpointStore interface {
	LoadStrategyMemory() (map[strategyx.MemoryKey]strategyx.MemoryCheckpoint, error)
	SaveStrategyMemory(context.Context, map[strategyx.MemoryKey]strategyx.MemoryCheckpoint) error
}

// One journal per account. The cache survives rebuilding sessions (switching
// markets, rotating the monitored pool, changing feeds). The trading loop only
// replaces one value under a short lock. It never waits on SQLite or a channel.
type memoryJournal struct {
	store checkpointStore
	wake  chan struct{}
	mu    sync.Mutex
	cache map[strategyx.MemoryKey]strategyx.MemoryCheckpoint
	dirty map[strategyx.MemoryKey]strategyx.MemoryCheckpoint
}

// Called by reload before acquiring the runner/session locks. Failed initial
// reads are retried on the next reconciliation, never interpreted as no state.
func (j *memoryJournal) load() error {
	if j.cache != nil {
		return nil
	}
	if j.store != nil {
		cache, err := j.store.LoadStrategyMemory()
		if err != nil {
			return err
		}
		j.cache = cache
	} else {
		j.cache = make(map[strategyx.MemoryKey]strategyx.MemoryCheckpoint)
	}
	j.dirty = make(map[strategyx.MemoryKey]strategyx.MemoryCheckpoint)
	return nil
}

func (j *memoryJournal) update(key strategyx.MemoryKey, checkpoint strategyx.MemoryCheckpoint) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.cache[key] = checkpoint
	if j.store != nil {
		j.dirty[key] = checkpoint
		select {
		case j.wake <- struct{}{}:
		default:
		}
	}
}

// Small transactions yield the shared writer to the order ledger. If an
// update arrives while a batch commits, only the older copy is acknowledged.
func (j *memoryJournal) flush(ctx context.Context) error {
	for {
		j.mu.Lock()
		batch := make(map[strategyx.MemoryKey]strategyx.MemoryCheckpoint, min(32, len(j.dirty)))
		for k, v := range j.dirty {
			batch[k] = v
			if len(batch) == 32 {
				break
			}
		}
		j.mu.Unlock()
		if len(batch) == 0 {
			return nil
		}
		if err := j.store.SaveStrategyMemory(ctx, batch); err != nil {
			return err
		}
		j.mu.Lock()
		for k, v := range batch {
			if j.dirty[k].Equal(v) {
				delete(j.dirty, k)
			}
		}
		j.mu.Unlock()
	}
}

func (j *memoryJournal) start(account string) func() {
	if j.store == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-j.wake:
			}
			for {
				err := j.flush(ctx)
				if err == nil || ctx.Err() != nil {
					break
				}
				slog.Error("策略状态保存失败，将重试", "account", account, "err", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
		drain, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := j.flush(drain); err != nil {
			slog.Error("停止时未能保存全部策略状态", "account", account, "err", err)
		}
	}
}

// The following methods require the session lock (or a new unshared session).
// The ledger is authoritative. A saved entry ID with no current position means
// the position closed while this strategy was not being observed.
func (r *liveRunner) bindMemory(s *liveSession, held bool) {
	j := &r.memory
	if !s.def.UsesMemory() || s.memory != nil {
		return
	}
	s.state.BindWorkflow(s.def)
	if j.cache == nil {
		s.exitOnly = true
		return
	}
	key := strategyx.MemoryKey{StrategyID: s.def.ID, Version: s.def.Version, Revision: s.def.SwitchRevision, Universe: s.universe, Symbol: s.state.Symbol}
	j.mu.Lock()
	previous, ok := j.cache[key]
	j.mu.Unlock()
	if ok {
		if err := s.state.RestoreCheckpoint(previous, s.def); err != nil {
			slog.Error("策略状态无效，暂停新开仓", "account", r.accountID, "strategy", key.StrategyID, "symbol", key.Symbol, "err", err)
			s.exitOnly = true
			return
		}
		if !held {
			// Do not replay a completed flat move. Held exits must still be
			// checked after restart if no closing fill reached the ledger.
			s.lastEvalTS = max(s.lastEvalTS, previous.LastBar)
			if previous.EntryID != "" {
				s.state.ConfirmExitAt(r.now().UnixMilli())
			}
		}
	}
	s.memory = &sessionCheckpoint{journal: j, key: key, saved: previous}
	if !held {
		s.checkpoint(0, false)
	}
}

type sessionCheckpoint struct {
	journal *memoryJournal
	key     strategyx.MemoryKey
	saved   strategyx.MemoryCheckpoint
}

func (s *liveSession) checkpoint(closeAt int64, signal bool) {
	m := s.memory
	if m == nil {
		return
	}
	id := ""
	if s.state.Position != nil {
		id = s.entryID
	}
	if !signal && m.saved.Memory == s.state.Memory && m.saved.EntryID == id {
		return
	}
	m.saved = s.state.Checkpoint(id, s.lastEvalTS, max(m.saved.LastClose, closeAt))
	m.journal.update(m.key, m.saved)
}

func (s *liveSession) restoreFill(p model.Position, idx int) {
	s.entryID, s.alignEntry, s.eventAsOf = p.EntryClientID, true, 0
	s.state.BindWorkflow(s.def)
	s.state.RestorePosition(p, idx)
	s.checkpoint(0, false)
}

func (s *liveSession) confirmFlat(ms int64) {
	s.state.ConfirmExitAt(ms)
	s.checkpoint(0, false)
}
