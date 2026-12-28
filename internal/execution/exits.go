package execution

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
)

// ExitRequest carries the position observed when the exit was decided.
// Zero-valued entry fields are for unconditional local closes only.
type ExitRequest struct {
	Symbol, Reason  string
	EntryTS         time.Time
	EntryClientID   string
	ExpectedQty     float64 // Multi-market manual confirmation, zero for strategy exits.
	Fraction        float64
	ScaleOutStep    int
	Metrics         map[string]float64
	TriggerActivity *model.Activity `json:"-"`
}

// TriggerActivities preserves the original rule, price, key and observation
// time without reconstructing a strategy event from the free-form reason.
func (e ExitRequest) TriggerActivities(mode string) []model.Activity {
	if e.TriggerActivity == nil {
		return nil
	}
	a := *e.TriggerActivity
	a.Mode = mode
	return []model.Activity{a}
}

func (m *Manager) ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error) {
	return m.ClosePositionFraction(ctx, symbol, reason, 1)
}

func (m *Manager) ClosePositionFraction(ctx context.Context, symbol, reason string, fraction float64) (*model.Order, float64, error) {
	return m.ExitPosition(ctx, ExitRequest{Symbol: symbol, Reason: reason, Fraction: fraction})
}

// ExitPosition verifies identity and claims the position in one critical section.
func (m *Manager) ExitPosition(ctx context.Context, exit ExitRequest) (*model.Order, float64, error) {
	symbol, fraction := exit.Symbol, exit.Fraction
	if !positive(fraction) || fraction > 1 {
		return nil, 0, fmt.Errorf("fraction must be in (0,1]")
	}
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	mode := m.broker.Mode()
	if mode == "off" {
		return nil, 0, fmt.Errorf("交易通道未启用")
	}
	m.mu.Lock()
	p := m.positions[symbol]
	if p == nil {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("no open position for %s", symbol)
	}
	// A partial manual exit changes the client ID but retains the entry time.
	// Only unconditional local exits may omit both identity fields.
	targeted := !exit.EntryTS.IsZero() || exit.EntryClientID != ""
	if targeted && (p.EntryClientID != exit.EntryClientID || !exit.EntryTS.IsZero() && !p.EntryTS.Equal(exit.EntryTS)) {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("%s 持仓已变更，请重新核对", symbol)
	}
	if exit.ScaleOutStep > 0 && (p.StrategyID == "" || slices.Contains(p.ScaleOutSteps, exit.ScaleOutStep)) {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("%s 分批止盈档位无效或已成交", symbol)
	}
	if m.closing[symbol] || m.pending[symbol].ClientID != "" || m.locks["market"] != "" || m.locks["discrepancy:"+symbol] != "" {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("%s 有未决订单或账户差异，先核对", symbol)
	}
	pos := *p
	dust := m.spotDust[symbol].Qty
	m.closing[symbol] = true
	m.revision++
	m.mu.Unlock()
	defer m.finishFlight(symbol)
	cur, ok := m.mkt.Price(symbol)
	if !ok || !positive(cur) {
		cur = pos.CurrentPrice
	}
	qty, kind := pos.Qty, "CLOSE"
	if fraction < 1 {
		kind = "SCALE"
		meta, _ := m.meta(symbol)
		qty = RoundDown(pos.Qty*fraction, meta.StepSize)
		if !positive(qty) || qty*cur < meta.MinNotional {
			return nil, 0, fmt.Errorf("分批平仓未达到数量或名义额下限")
		}
	}
	side := "SELL"
	if pos.Side == "SHORT" {
		side = "BUY"
	}
	prior := exit.TriggerActivities(mode)
	if b, ok := m.broker.(*BinanceBroker); ok {
		if pos.TPPrice > 0 || pos.SLPrice > 0 {
			// A crash between cancelling protection and submitting the exit must
			// never restore an apparently protected position.
			m.mu.Lock()
			p.Protection = "unconfirmed"
			m.locks["protection:"+symbol] = "平仓中，保护需重新核实"
			err := m.persistStateLocked()
			m.mu.Unlock()
			if err != nil {
				return nil, 0, err
			}
		}
		if err := b.cancelProtection(ctx, pos, dust, func(id string) {
			a := protectionActivity(pos, b.cfg.Market.Universe, id, "CANCELED")
			a.Original = new(model.ActivityPublication)
			prior = append(prior, a)
			m.emit("activity", a)
		}); err != nil {
			m.setLock("protection:"+symbol, "撤销保护单未确认，需立即核对")
			return nil, 0, err
		}
	} else if err := m.broker.CancelOpenOrders(ctx, symbol); err != nil {
		return nil, 0, err
	}
	in := model.OrderIntent{Symbol: symbol, Kind: kind, Qty: qty, RefPrice: cur, TickSize: pos.TickSize, Side: side, Reason: exit.Reason, ScaleOutStep: exit.ScaleOutStep}
	m.mu.Lock()
	m.rollDayLocked()
	err := m.reserveLocked(&in, m.cfg())
	m.mu.Unlock()
	if err != nil {
		return nil, 0, err
	}
	return m.submitReserved(ctx, in, exit.Metrics, prior...)
}

// CloseAll freezes entries before draining outstanding submissions.
func (m *Manager) CloseAll(ctx context.Context, reason string) int {
	m.mu.Lock()
	m.draining++
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.draining--; m.mu.Unlock() }()
	m.setLock("emergency", reason)
	m.openMu.Lock()
	defer m.openMu.Unlock()
	positions := m.Positions()
	var closed atomic.Int32
	var wg sync.WaitGroup
	for _, p := range positions {
		wg.Add(1)
		go func(symbol string) {
			defer wg.Done()
			if _, _, err := m.ClosePosition(ctx, symbol, reason); err == nil {
				closed.Add(1)
			} else {
				slog.Warn("close all failed for symbol", "symbol", symbol, "err", err)
			}
		}(p.Symbol)
	}
	wg.Wait()
	return int(closed.Load())
}
