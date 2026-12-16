package execution

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"sort"
	"strings"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

type RiskSnapshot struct {
	ExchangeView
	AsOf          time.Time           `json:"asOf"`
	LastReconcile time.Time           `json:"lastReconcile"`
	Locks         map[string]string   `json:"locks"`
	Pending       []model.OrderIntent `json:"pending"`
	Positions     []model.Position    `json:"positions"`
	Equity        float64             `json:"equity"`
	DayStart      float64             `json:"dayStart"`
	Cash          float64             `json:"cash"`
	DailyPnL      float64             `json:"dailyPnL"`
	DailyLimit    float64             `json:"dailyLimit"`
	Peak          float64             `json:"peak"`
	DrawdownPct   float64             `json:"drawdownPct"`
	Gross         float64             `json:"gross"`
	Net           float64             `json:"net"`
	Reserved      float64             `json:"reserved"`
	Halted        bool                `json:"halted"`
	Mode          string              `json:"mode"`
	Universe      string              `json:"universe"`
}

func dailyLimit(c config.Config, base float64) float64 {
	limit := c.Risk.DailyLossLimitUSDT
	if pct := base * c.Risk.DailyLossLimitPct / 100; pct > 0 && (limit <= 0 || pct < limit) {
		limit = pct
	}
	return limit
}

func (m *Manager) RiskSnapshot() RiskSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDayLocked()
	cfg := m.cfg()
	m.checkLimitsLocked(cfg)
	s := RiskSnapshot{AsOf: time.Now(), LastReconcile: m.lastReconcile, Locks: maps.Clone(m.locks), Equity: m.equityLocked(), DayStart: m.dayStart,
		Cash: m.ledger.Cash(), Peak: m.peak, Halted: m.blockedLocked(), Mode: m.broker.Mode(), Universe: cfg.Market.Universe,
		DailyLimit: dailyLimit(cfg, m.dayStart), Positions: []model.Position{}, Pending: []model.OrderIntent{}}
	s.DailyPnL = s.Equity - s.DayStart
	s.ExchangeView = m.accountViewLocked()
	if why := s.ExchangeView.reason(); why != "" {
		s.Locks["account"] = why
		s.Halted = true
	}
	if s.Peak > 0 {
		s.DrawdownPct = 100 * (1 - s.Equity/s.Peak)
	}
	for _, p := range m.positions {
		cp := *p
		cp.ExitPolicy = nil
		s.Positions = append(s.Positions, cp)
		n := p.Qty * p.CurrentPrice
		s.Gross += n
		if p.Side == "SHORT" {
			n = -n
		}
		s.Net += n
	}
	for _, in := range m.pending {
		if in.Kind == "OPEN" {
			s.Reserved += in.Qty * in.RefPrice
		}
		in.Signal = model.Signal{}
		s.Pending = append(s.Pending, in)
	}
	sort.Slice(s.Positions, func(i, j int) bool { return s.Positions[i].Symbol < s.Positions[j].Symbol })
	sort.Slice(s.Pending, func(i, j int) bool { return s.Pending[i].TS.Before(s.Pending[j].TS) })
	return s
}

func (m *Manager) blockedLocked() bool {
	return len(m.locks) > 0 || len(m.pending) > 0 || m.draining > 0 || m.accountViewLocked().reason() != ""
}
func (m *Manager) Halted() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.blockedLocked() }

func (m *Manager) checkLimitsLocked(cfg config.Config) {
	eq := m.equityLocked()
	changed := m.checkExchangeLocked(cfg)
	if eq > m.peak {
		m.peak = eq
		changed = true
	}
	if dd := cfg.Risk.MaxDrawdownPct; dd > 0 && eq <= m.peak*(1-dd/100) && m.locks["drawdown"] == "" {
		m.locks["drawdown"] = "影子权益达到峰值回撤限制"
		changed = true
	}
	if lim := dailyLimit(cfg, m.dayStart); (!positive(eq) || lim > 0 && eq-m.dayStart <= -lim) && m.locks["daily"] == "" {
		m.locks["daily"] = "当日权益损失达到限制或权益无效"
		changed = true
		if m.nt != nil {
			m.nt.SendAsync("日亏熔断", m.locks["daily"])
		}
	}
	if changed {
		m.persistStateLocked()
	}
}

func (m *Manager) setLock(key, reason string) {
	m.mu.Lock()
	m.locks[key] = reason
	m.persistStateLocked()
	m.mu.Unlock()
	m.auditControl(key + " " + reason)
}
func (m *Manager) auditControl(reason string) {
	m.RecordAudit(model.AuditEvent{Kind: "HALT", Symbol: "SYSTEM", Reason: reason})
	if m.nt != nil {
		m.nt.SendAsync("风控状态变更", reason)
	}
	m.emit("status", nil)
}
func (m *Manager) SetHalted(h bool, reason string) {
	if h {
		m.setLock("manual", reason)
		return
	}
	_ = m.Resume(reason)
}
func (m *Manager) Resume(reason string) error {
	m.mu.Lock()
	m.rollDayLocked()
	m.checkLimitsLocked(m.cfg())
	if why := m.accountViewLocked().reason(); why != "" {
		m.mu.Unlock()
		return fmt.Errorf("账户限制 %s", why)
	}
	if len(m.pending)+len(m.closing)+m.draining > 0 || m.locks["emergency"] != "" && len(m.positions) > 0 {
		m.mu.Unlock()
		return fmt.Errorf("尚有在途订单或紧急退出残仓")
	}
	for key, v := range m.locks {
		if key != "manual" && key != "emergency" && key != "review" {
			m.mu.Unlock()
			return fmt.Errorf("禁止恢复，%s", v)
		}
	}
	delete(m.locks, "manual")
	delete(m.locks, "emergency")
	delete(m.locks, "review")
	err := m.persistStateLocked()
	m.mu.Unlock()
	if err == nil {
		m.auditControl("人工恢复 " + reason)
	}
	return err
}

// WithRoutingChange fences a configuration change against every open/close.
// The callback must not call SetBroker, and may return nil to keep the channel.
func (m *Manager) WithRoutingChange(fn func() (Broker, error)) error {
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	m.mu.Lock()
	busy := len(m.positions)+len(m.pending)+len(m.closing)+m.draining > 0 || m.unreadable
	for k := range m.locks {
		if strings.HasPrefix(k, "discrepancy:") {
			busy = true
		}
	}
	m.mu.Unlock()
	if busy {
		return fmt.Errorf("账户尚有持仓、未决委托或对账差异，不能切换交易通道")
	}
	b, err := fn()
	if err != nil {
		return err
	}
	if b != nil {
		m.replaceBroker(b)
	}
	return nil
}
func (m *Manager) replaceBroker(b Broker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.broker = b
	m.lastReconcile = time.Time{}
	if b.Mode() == "live" && m.cfg().Binance.LiveTrading {
		m.locks["reconcile"] = "新通道待核账"
	} else {
		delete(m.locks, "reconcile")
	}
	m.persistStateLocked()
}
func (m *Manager) SetBroker(b Broker) {
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	m.replaceBroker(b)
}

// Reconcile resolves ambiguous submissions first. A position snapshot alone
// never supplies an execution price and must not manufacture a closing trade.
func (m *Manager) Reconcile(ctx context.Context) int {
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	if m.broker.Mode() != "live" {
		return 0
	}
	m.mu.Lock()
	if m.unreadable {
		m.mu.Unlock()
		return 0
	}
	var lookups []model.OrderIntent
	b, real := m.broker.(*BinanceBroker)
	for sym, in := range m.pending {
		if real && !m.closing[sym] && in.Universe == b.cfg.Market.Universe && in.Mode == "live" {
			m.closing[sym] = true
			lookups = append(lookups, in)
		}
	}
	m.mu.Unlock()
	for _, in := range lookups {
		o, err := b.Query(ctx, in)
		if !errors.Is(err, errUnknown) {
			m.settle(ctx, in, o, err, nil)
			m.setLock("review", "未决委托已收到终态，需确认后恢复")
		}
		m.finishFlight(in.Symbol)
	}
	m.mu.Lock()
	revision := m.revision
	var protected []model.Position
	if real {
		for _, p := range m.positions {
			if needsRemoteProtection(*p, b.cfg.Market.Universe) && !m.closing[p.Symbol] && m.pending[p.Symbol].ClientID == "" {
				protected = append(protected, *p)
			}
		}
	}
	m.mu.Unlock()
	rows, err := m.broker.FetchPositions(ctx)
	checks := map[string]error{}
	for _, p := range protected {
		checks[p.Symbol] = b.verifyProtection(ctx, p)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.revision || len(m.closing) > 0 {
		return 0
	}
	for sym, problem := range checks {
		p := m.positions[sym]
		key := "protection:" + sym
		if problem != nil {
			p.Protection = "unconfirmed"
			m.locks[key] = sym + " " + problem.Error()
		} else {
			p.Protection = "verified"
			if m.locks[key] != "" {
				delete(m.locks, key)
				m.locks["review"] = "保护单重新核对通过，请确认后恢复"
			}
		}
	}
	if err != nil {
		m.locks["reconcile"] = "拉取账户失败，等待重新核对"
		m.persistStateLocked()
		return 0
	}
	previous := false
	for k := range m.locks {
		if strings.HasPrefix(k, "discrepancy:") {
			previous = true
			delete(m.locks, k)
		}
	}
	delete(m.locks, "reconcile")
	remote := map[string]model.ExchangePosition{}
	issues := 0
	for _, ep := range rows {
		sym := ep.Symbol
		_, duplicate := remote[sym]
		remote[sym] = ep
		p := m.positions[sym]
		if duplicate || p == nil || !positive(ep.Qty) || math.Abs(ep.Qty-p.Qty) > 1e-9*max(p.Qty, ep.Qty) || (p.Side != ep.Side && !(p.Side == "LONG" && ep.Side == "SPOT")) {
			m.locks["discrepancy:"+sym] = fmt.Sprintf("交易所 %s %s 数量 %g 与本地不符", sym, ep.Side, ep.Qty)
			issues++
		}
	}
	for sym, p := range m.positions {
		if _, ok := remote[sym]; !ok {
			m.locks["discrepancy:"+sym] = fmt.Sprintf("本地 %s 持有 %g，交易所无持仓，缺少结算记录", sym, p.Qty)
			issues++
		}
	}
	if previous && issues == 0 {
		m.locks["review"] = "持仓差异已消失，请核对后恢复"
	}
	m.lastReconcile = time.Now()
	m.persistStateLocked()
	return issues
}
