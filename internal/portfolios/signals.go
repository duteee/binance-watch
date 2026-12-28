package portfolios

import (
	"sync"
	"time"

	"binance-trader/internal/model"
)

// SignalMarks are display metadata, never an order admission mechanism. The
// public market engine is shared, while each running account owns its marks.
type SignalMarks struct {
	mu       sync.Mutex
	bySymbol map[string]signalMark
}

type signalMark struct {
	universe, label string
	until           time.Time
}

func (m *SignalMarks) Mark(sig model.Signal, until time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bySymbol == nil {
		m.bySymbol = make(map[string]signalMark)
	}
	m.bySymbol[sig.Symbol] = signalMark{sig.Universe, string(sig.Type), until}
}

func (m *SignalMarks) Apply(rows []model.Snapshot, universe string, now time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range rows {
		row := &rows[i]
		if mark, ok := m.bySymbol[row.Symbol]; ok && mark.universe == universe {
			// As in the single-market engine, the last signal remains visible
			// even for a rule whose cooldown is zero.
			row.SignalType = mark.label
			row.InCooldown = mark.until.After(now)
			row.CooldownRemain = max(0, int64(mark.until.Sub(now).Seconds()))
		}
	}
}

func (m *SignalMarks) retain(symbols map[string]bool, universe string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for symbol, mark := range m.bySymbol {
		if !symbols[symbol] || mark.universe != universe {
			delete(m.bySymbol, symbol)
		}
	}
}

// RetainSignals mirrors the public pool lifecycle without coupling the
// market engine to any private account.
func RetainSignals(sessions []*Session, metas []model.SymbolMeta, universe string) {
	active := make(map[string]bool, len(metas))
	for _, meta := range metas {
		active[meta.Symbol] = true
	}
	for _, s := range sessions {
		if s.Signals != nil {
			s.Signals.retain(active, universe)
		}
	}
}
