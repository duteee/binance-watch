package account

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Monitor is single-writer per account directory. Wait for Run to return
// before replacing it. Snapshot is safe alongside Run and Acknowledge.
type Monitor struct {
	mu                                             sync.Mutex
	running                                        atomic.Bool
	source                                         Source
	limits                                         Limits
	owns                                           func(string, string, int64) bool
	symbols                                        func() []string
	onChange                                       func()
	balances                                       Balances
	journal                                        journal
	storageErr, streamErr, snapshotErr, historyErr string
	lastEvent                                      time.Time
	connected                                      bool
	session, snapshotSession, historySession       uint64
	revision, checked                              uint64
	classifying                                    int
	refresh                                        chan struct{}
	catchup                                        chan struct{}
	heartbeat, renew, reconnect                    time.Duration
	snapshotDelay, historyDelay                    time.Duration
}

func New(c Config) (*Monitor, error) {
	if c.Dir == "" {
		return nil, fmt.Errorf("账户流水目录未指定")
	}
	if c.Source == nil {
		b, err := newBinance(c)
		if err != nil {
			return nil, err
		}
		c.Source = b
		c.AccountID = b.rest + "|" + b.key
	}
	if c.AccountID == "" {
		return nil, fmt.Errorf("未指定账户隔离标识")
	}
	limits := c.Limits
	if limits.MaxAgeSec == 0 {
		limits.MaxAgeSec = 45
	}
	if limits.MaxMarginPct == 0 {
		limits.MaxMarginPct = 80
	}
	if limits.MinLiquidationPct == 0 {
		limits.MinLiquidationPct = 10
	}
	if limits.MaxAgeSec < 10 || limits.MaxAgeSec > 3600 || !validNumbers(limits.MaxMarginPct, limits.MinLiquidationPct) ||
		limits.MaxMarginPct <= 0 || limits.MaxMarginPct > 100 || limits.MinLiquidationPct <= 0 || limits.MinLiquidationPct > 100 {
		return nil, fmt.Errorf("保证金和强平距离须在 (0,100]，快照时效为 10 到 3600 秒")
	}
	fingerprint := sha256.Sum256([]byte(c.AccountID))
	j, err := openJournal(filepath.Join(c.Dir, fmt.Sprintf("usdm-%x.jsonl", fingerprint[:12])))
	if err != nil {
		return nil, err
	}
	return &Monitor{source: c.Source, limits: limits, owns: c.Owns, symbols: c.Symbols, onChange: c.OnChange, journal: j,
		refresh: make(chan struct{}, 1), catchup: make(chan struct{}, 1),
		heartbeat: 15 * time.Second, renew: 30 * time.Minute, reconnect: 2 * time.Second, snapshotDelay: 2 * time.Second, historyDelay: 5 * time.Second}, nil
}

func (m *Monitor) notify() {
	if m.onChange != nil {
		m.onChange()
	}
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// RequestRefresh coalesces demands for another signed account snapshot.
func (m *Monitor) RequestRefresh() { wake(m.refresh) }

func (m *Monitor) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked(time.Now())
}
func (m *Monitor) snapshotLocked(now time.Time) Snapshot {
	j := &m.journal
	s := Snapshot{Balances: m.balances, Limits: m.limits, Connected: m.connected, Review: len(j.reviews) > 0, Reasons: []string{},
		LastHistory: j.cursor, LastEvent: m.lastEvent, Since: j.since,
		Fees: maps.Clone(j.fees), Funding: maps.Clone(j.funding), Recent: slices.Clone(j.recent)}
	s.Positions = slices.Clone(s.Positions)
	if s.Positions == nil {
		s.Positions = []Position{}
	}
	if s.Recent == nil {
		s.Recent = []Event{}
	}
	block := func(msg string) {
		if msg != "" {
			s.Reasons = append(s.Reasons, msg)
		}
	}
	if !s.Connected {
		block("用户数据流未连接")
	}
	block(m.streamErr)
	block(m.snapshotErr)
	block(m.historyErr)
	block(m.storageErr)
	if m.classifying > 0 {
		block("正在核对新成交归属")
	}
	if s.LastHistory.IsZero() || m.session != m.historySession {
		block("等待断点成交与资金流水核对")
	}
	if !s.LastHistory.IsZero() && (now.Sub(s.LastHistory) > 5*time.Minute || now.Before(s.LastHistory)) {
		block("成交补录游标过期或时钟异常")
	}
	if s.AsOf.IsZero() {
		block("账户快照尚未就绪")
	} else {
		if m.revision != m.checked {
			block("账户有更新，等待完整快照")
		}
		if now.Sub(s.AsOf) > time.Duration(m.limits.MaxAgeSec)*time.Second || now.Before(s.AsOf) {
			block("账户快照过期或时钟异常")
		}
		if s.Equity <= 0 || s.Available <= 0 {
			block("账户权益或可用余额不足")
		}
		if s.MarginPct >= m.limits.MaxMarginPct || s.MaintenanceMargin >= s.Equity {
			block("保证金占用触及上限或维持保证金不足")
		}
		for _, pos := range s.Positions {
			if pos.LiquidationPrice == 0 {
				block(pos.Symbol + " 强平价未知")
			} else if pos.LiquidationPct <= m.limits.MinLiquidationPct {
				block(pos.Symbol + " 距强平价过近")
			}
		}
	}
	s.Ready = len(s.Reasons) == 0
	s.Reasons = append(s.Reasons, j.reviews...)
	s.Blocked = len(s.Reasons) > 0
	return s
}

// Acknowledge only removes an outstanding review. Disconnected, stale,
// incomplete or over-limit states cannot be acknowledged away.
func (m *Monitor) Acknowledge() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.snapshotLocked(time.Now())
	if !s.Ready {
		return fmt.Errorf("账户风险尚未消除，不能恢复")
	}
	if !s.Review {
		return nil
	}
	return m.recordLocked(Event{Kind: "ACK", TS: time.Now().UTC(), Source: "LOCAL", Reason: "已人工核对账户流水"})
}

// Run is blocking. All websocket, lease and reconciliation workers have
// exited before this call returns.
func (m *Monitor) Run(ctx context.Context) {
	if !m.running.CompareAndSwap(false, true) {
		return
	}
	defer m.running.Store(false)
	var workers sync.WaitGroup
	for _, f := range []func(context.Context){m.watch, m.historyLoop, m.snapshotLoop} {
		workers.Add(1)
		go func() { defer workers.Done(); f(ctx) }()
	}
	workers.Wait()
}

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (m *Monitor) snapshotLoop(ctx context.Context) {
	interval := min(15*time.Second, time.Duration(m.limits.MaxAgeSec)*time.Second/3)
	for ctx.Err() == nil {
		m.mu.Lock()
		rev := m.revision
		m.mu.Unlock()
		req, cancel := context.WithTimeout(ctx, min(12*time.Second, interval))
		s, err := m.source.Snapshot(req)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			s.Positions = slices.Clone(s.Positions)
			err = normalize(&s)
		}
		m.mu.Lock()
		if err != nil {
			m.snapshotErr = "账户或持仓查询失败，等待重新核对"
			if _, native := m.source.(*binance); native {
				m.snapshotErr = err.Error()
			}
		} else {
			m.snapshotErr = ""
			first := m.balances.AsOf.IsZero()
			m.balances = s
			m.checked = rev
			// Only advance the initial cursor after the symbol list includes
			// current positions. A pre-reconnect response is not sufficient.
			if m.connected && rev == m.revision && m.snapshotSession != m.session {
				m.snapshotSession = m.session
				wake(m.catchup)
			} else if first && !m.connected {
				wake(m.catchup)
			}
		}
		m.mu.Unlock()
		m.notify()
		// Coalesce bursts of private stream events. A snapshot for an older
		// revision can never release the entry gate.
		if !pause(ctx, m.snapshotDelay) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-m.refresh:
		case <-time.After(interval - m.snapshotDelay):
		}
	}
}
