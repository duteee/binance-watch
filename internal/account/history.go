package account

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const maxGap = 6 * 24 * time.Hour

func (m *Monitor) historyLoop(ctx context.Context) {
	// Give the initial snapshot a chance to supply its positions, but keep
	// collecting fills and funding when that endpoint is unavailable.
	select {
	case <-ctx.Done():
		return
	case <-m.catchup:
	case <-time.After(m.historyDelay):
	}
	// Run even during a WS outage. Only a history scan started after a
	// successful connection is allowed to mark that session reconciled.
	for ctx.Err() == nil {
		m.mu.Lock()
		session := m.session
		connected := m.connected
		canAdvance := !m.balances.AsOf.IsZero() && (!connected || m.snapshotSession == session)
		start := m.journal.since
		if !m.journal.cursor.IsZero() && m.journal.cursor.Add(-5*time.Minute).After(start) {
			start = m.journal.cursor.Add(-5 * time.Minute)
		}
		end := time.Now().UTC()
		if end.Sub(start) > maxGap {
			const reason = "停机时间超出自动补录窗口，需人工核对遗漏流水"
			if !slices.Contains(m.journal.reviews, reason) {
				m.reviewLocked(reason)
			}
			start = end.Add(-maxGap)
		}
		m.mu.Unlock()
		req, cancel := context.WithTimeout(ctx, 60*time.Second)
		err := m.backfill(req, start.UnixMilli(), end.UnixMilli())
		cancel()
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		canAdvance = canAdvance && session == m.session
		if err == nil && canAdvance {
			err = m.recordLocked(Event{Kind: "CURSOR", TS: end, Source: "REST"})
		}
		if err != nil {
			m.historyErr = "成交或资金费补录失败，等待核对"
		} else if canAdvance {
			m.historyErr = ""
			if connected && m.connected {
				m.historySession = session
			}
		}
		m.mu.Unlock()
		m.notify()
		if err == nil && connected && canAdvance {
			m.RequestRefresh()
		}
		interval := 2 * time.Minute
		if err != nil {
			interval = 30 * time.Second
		}
		// Bound bursts from reconnects, funding and concurrent fill notices.
		if !pause(ctx, m.historyDelay) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-m.catchup:
		case <-time.After(interval - m.historyDelay):
		}
	}
}

func (m *Monitor) backfill(ctx context.Context, start, end int64) error {
	if start <= 0 || end < start {
		return badData
	}
	symbols := map[string]bool{}
	if m.symbols != nil {
		for _, s := range m.symbols() {
			symbols[s] = true
		}
	}
	m.mu.Lock()
	for _, p := range m.balances.Positions {
		symbols[p.Symbol] = true
	}
	for _, e := range m.journal.recent {
		if e.Symbol != "" && e.TS.UnixMilli() >= start {
			symbols[e.Symbol] = true
		}
	}
	m.mu.Unlock()
	income, err := m.source.Income(ctx, start, end)
	if err != nil {
		return err
	}
	for _, e := range income {
		if e.TS.UnixMilli() < start || e.TS.UnixMilli() > end {
			return badData
		}
		switch e.Kind {
		case "FUNDING_FEE":
			if err = m.record(e); err != nil {
				return err
			}
		case "REALIZED_PNL", "COMMISSION":
			if e.Symbol == "" || !validNumbers(e.Amount) {
				return badData
			}
			symbols[e.Symbol] = true
		default:
			return badData
		}
	}
	var names []string
	for s := range symbols {
		if s == "" || len(s) > 60 || strings.TrimSpace(s) != s {
			return badData
		}
		names = append(names, s)
	}
	slices.Sort(names)
	for _, s := range names {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		trades, err := m.source.Trades(ctx, s, start, end)
		if err != nil {
			return err
		}
		for _, e := range trades {
			if e.Kind != "FILL" || e.Symbol != s || e.TS.UnixMilli() < start || e.TS.UnixMilli() > end {
				return badData
			}
			if err := m.record(e); err != nil {
				return err
			}
		}
	}
	// Commission and realized income are cross-checks. The fill is the only
	// source of fee amounts. Account-update balance fields never add fees.
	for _, e := range income {
		if e.Kind == "FUNDING_FEE" {
			continue
		}
		m.mu.Lock()
		f, ok := m.journal.seen[fillKey(e.Symbol, e.TradeID)]
		m.mu.Unlock()
		if !ok {
			return fmt.Errorf("收支记录未匹配逐笔成交")
		}
		if e.Kind == "COMMISSION" && (math.Abs(f.Fee+e.Amount) > 1e-8 || f.Fee != 0 && f.Asset != e.Asset) ||
			e.Kind == "REALIZED_PNL" && math.Abs(f.Realized-e.Amount) > 1e-8 {
			return conflict
		}
	}
	return nil
}
