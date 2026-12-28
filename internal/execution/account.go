package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/account"
	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

type AccountMonitor interface {
	Snapshot() account.Snapshot
	Acknowledge() error
	Fills(string, int64) []account.Event
}

type accountGuard struct {
	monitor                   AccountMonitor
	accountProblem            string
	accountKey                string
	accountStart, accountPeak float64
	imported                  map[string]bool
	owned                     sync.Map
}
type ExchangeView struct {
	Account        *account.Snapshot `json:"account,omitempty"`
	AccountProblem string            `json:"accountProblem,omitempty"`
	AccountStart   float64           `json:"accountStart,omitempty"`
	AccountPeak    float64           `json:"accountPeak,omitempty"`
}

func (s ExchangeView) reason() string {
	if s.AccountProblem != "" {
		return s.AccountProblem
	}
	if s.Account != nil && s.Account.Blocked {
		if len(s.Account.Reasons) > 0 {
			return strings.Join(s.Account.Reasons, "，")
		}
		return "交易所账户不可用"
	}
	return ""
}
func (m *Manager) accountViewLocked() ExchangeView {
	v := ExchangeView{AccountStart: m.accountStart, AccountPeak: m.accountPeak, AccountProblem: m.accountProblem}
	if m.monitor != nil {
		s := m.monitor.Snapshot()
		v.Account = &s
	}
	return v
}
func (m *Manager) SetAccount(mon AccountMonitor, apiKey, problem string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.monitor = mon
	m.accountProblem = problem
	if apiKey == "" {
		return
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(apiKey)))
	if m.accountKey != "" && fingerprint != m.accountKey {
		if len(m.positions)+len(m.pending)+len(m.spotDust) > 0 {
			m.unreadable = true
			m.locks["market"] = "账户标识与原账本不一致"
			return
		}
		m.accountPeak, m.accountStart = 0, 0
		m.locks["review"] = "交易账户已变更，请先核对"
	}
	m.accountKey = fingerprint
	m.persistStateLocked()
}
func orderKey(sym string, id int64) string { return sym + "#" + strconv.FormatInt(id, 10) }
func (m *Manager) rememberOrder(sym, client string, id int64) {
	if client != "" {
		m.owned.Store(sym+"|"+client, true)
	}
	if id > 0 {
		m.owned.Store(orderKey(sym, id), true)
	}
}
func (m *Manager) OwnsOrder(sym, client string, id int64) bool {
	if client != "" {
		if _, ok := m.owned.Load(sym + "|" + client); ok {
			return true
		}
	}
	_, ok := m.owned.Load(orderKey(sym, id))
	return ok && id > 0
}
func (m *Manager) TrackedSymbols() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.positions)+len(m.pending))
	for sym := range m.positions {
		out = append(out, sym)
	}
	for sym := range m.pending {
		if m.positions[sym] == nil {
			out = append(out, sym)
		}
	}
	return out
}
func (m *Manager) checkExchangeLocked(c config.Config) bool {
	if m.monitor == nil {
		return false
	}
	v := m.monitor.Snapshot()
	if !positive(v.Equity) || v.AsOf.IsZero() || v.AsOf.UTC().Format("2006-01-02") != todayKey() {
		return false
	}
	changed := false
	if m.accountStart == 0 {
		m.accountStart = v.Equity
		changed = true
	}
	if m.accountPeak < v.Equity {
		m.accountPeak = v.Equity
		changed = true
	}
	if lim := dailyLimit(c, m.accountStart); lim > 0 && m.accountStart-v.Equity >= lim && m.locks["accountDaily"] == "" {
		m.locks["accountDaily"] = "交易所权益达到日亏限制"
		changed = true
	}
	if dd := c.Risk.MaxDrawdownPct; dd > 0 && v.Equity <= m.accountPeak*(1-dd/100) && m.locks["drawdown"] == "" {
		m.locks["drawdown"] = "交易所权益达到峰值回撤限制"
		changed = true
	}
	return changed
}
func (m *Manager) grossLimitLocked(c config.Config, amount float64) error {
	if c.Risk.MaxGrossPct == 0 {
		return nil
	}
	var gross float64
	for _, dust := range m.spotDust {
		gross += dust.Cost
	}
	for _, p := range m.positions {
		gross += p.Qty * max(p.EntryPrice, p.CurrentPrice)
	}
	eq := m.equityLocked()
	if m.monitor != nil {
		v := m.monitor.Snapshot()
		eq = min(eq, v.Equity)
		gross = max(gross, v.Gross)
	}
	if !positive(eq) || gross+amount > eq*c.Risk.MaxGrossPct/100 {
		return errors.New("提交后将超过组合总敞口限制")
	}
	return nil
}
func (m *Manager) AcknowledgeAccount() error {
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	m.mu.Lock()
	mon := m.monitor
	if mon == nil || len(m.pending) > 0 || len(m.closing) > 0 {
		m.mu.Unlock()
		return errors.New("账户未接入或有未决指令")
	}
	for k := range m.locks {
		if strings.HasPrefix(k, "discrepancy:") {
			m.mu.Unlock()
			return errors.New("仍有未对齐仓位，请先核实")
		}
	}
	m.locks["review"] = "账户流水正在核实，待人工恢复"
	err := m.persistStateLocked()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if err = mon.Acknowledge(); err != nil {
		return err
	}
	m.setLock("review", "已确认交易所流水，待人工恢复")
	return nil
}

func (m *Manager) ResetDrawdown() error {
	m.mu.Lock()
	err := m.resetDrawdownLocked()
	mode := m.broker.Mode()
	m.mu.Unlock()
	if err == nil {
		now := time.Now()
		m.emit("activity", model.Activity{Kind: "risk.reset", Mode: mode, Key: strconv.FormatInt(now.UnixNano(), 10), TS: now})
	}
	return err
}

func (m *Manager) resetDrawdownLocked() error {
	if m.locks["drawdown"] == "" || m.locks["manual"] == "" || len(m.positions)+len(m.pending)+len(m.closing) != 0 || m.accountViewLocked().reason() != "" {
		return errors.New("需要在人工暂停、无持仓及未决指令且核对通过后重置")
	}
	for k := range m.locks {
		if strings.HasPrefix(k, "discrepancy:") {
			return errors.New("仍有未对齐仓位")
		}
	}
	previousAccountPeak, previousPeak, reason := m.accountPeak, m.peak, m.locks["drawdown"]
	if m.monitor != nil {
		v := m.monitor.Snapshot()
		if len(v.Positions) != 0 {
			return errors.New("交易所尚有持仓")
		}
		m.accountPeak = v.Equity
	}
	m.peak = m.equityLocked()
	delete(m.locks, "drawdown")
	if err := m.persistStateLocked(); err != nil {
		m.accountPeak, m.peak, m.locks["drawdown"] = previousAccountPeak, previousPeak, reason
		return err
	}
	return nil
}

// ImportExit is a reconciliation operation only. It cannot submit an order.
// It accepts a single externally completed USD-M exit only when its archived
// fills, signed final report and a fresh flat exchange position all agree.
func (m *Manager) ImportExit(ctx context.Context, sym string, id int64) error {
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	m.mu.Lock()
	b, ok := m.broker.(*BinanceBroker)
	p := m.positions[sym]
	mon := m.monitor
	if !ok || !b.Enabled() || b.cfg.Market.Universe != "futures" || mon == nil || m.unreadable || p == nil || id <= 0 || m.imported[orderKey(sym, id)] || m.locks["discrepancy:"+sym] == "" || len(m.pending) > 0 || len(m.closing) > 0 {
		m.mu.Unlock()
		return errors.New("没有符合补记条件的独立差异仓位")
	}
	pos := *p
	m.closing[sym] = true
	m.revision++
	m.mu.Unlock()
	defer m.finishFlight(sym)
	v := mon.Snapshot()
	if !v.Ready {
		return errors.New("账户快照或历史流水不完整")
	}
	fills := mon.Fills(sym, id)
	qty, px, last, err := verifiedExit(pos, id, v.LastHistory, fills)
	if err != nil {
		return err
	}
	raw, err := b.signedDo(ctx, http.MethodGet, "/fapi/v1/order", url.Values{"symbol": {sym}, "orderId": {strconv.FormatInt(id, 10)}})
	if err != nil {
		return err
	}
	var status struct {
		Symbol, Status, Side, ExecutedQty, AvgPrice, ClientOrderID string
		OrderID                                                    int64
	}
	if json.Unmarshal(raw, &status) != nil || status.Symbol != sym || status.OrderID != id || status.Side != fills[0].Side || status.Status != "FILLED" {
		return errors.New("交易所委托未完全成交或归属异常")
	}
	q, qErr := strconv.ParseFloat(status.ExecutedQty, 64)
	avg, pErr := strconv.ParseFloat(status.AvgPrice, 64)
	if qErr != nil || pErr != nil || q != qty || !positive(avg) || math.Abs(px-avg) > max(1e-8, px*1e-6) {
		return errors.New("成交量价与终态不符")
	}
	if needsRemoteProtection(pos, "futures") {
		if err := b.requireNoProtection(ctx, pos); err != nil {
			return err
		}
	}
	remote, err := b.FetchPositions(ctx)
	if err != nil {
		return err
	}
	for _, x := range remote {
		if x.Symbol == sym {
			return errors.New("交易所仍有该币种仓位")
		}
	}
	r := model.OrderIntent{ClientID: "external-" + strconv.FormatInt(id, 10), Kind: "IMPORT", Qty: qty, RefPrice: px, Symbol: sym, Side: status.Side, TS: last, Mode: "live", Universe: "futures", OrderType: "EXTERNAL", Reason: "按交易所逐笔回报补记完整退出"}
	_, _, err = m.settle(ctx, r, model.Order{FilledQty: qty, FilledPx: px, ExchangeID: id, TS: last}, nil, nil)
	return err
}
func verifiedExit(pos model.Position, id int64, cursor time.Time, fills []account.Event) (float64, float64, time.Time, error) {
	side := "SELL"
	if pos.Side == "SHORT" {
		side = "BUY"
	}
	var q, cash float64
	seen := map[int64]bool{}
	var last time.Time
	for _, f := range fills {
		if f.Kind != "FILL" || !f.External || f.Symbol != pos.Symbol || f.OrderID != id || seen[f.TradeID] || f.Side != side || f.TS.Before(pos.EntryTS) || f.TS.After(cursor) || !positive(f.Price) || !positive(f.Qty) {
			return 0, 0, last, errors.New("补记只接受期间内、同一编号、同一方向且完整的外部退出")
		}
		q += f.Qty
		cash += f.Price * f.Qty
		seen[f.TradeID] = true
		if last.Before(f.TS) {
			last = f.TS
		}
	}
	if !positive(q) || math.Abs(q-pos.Qty) > pos.Qty*1e-12 || !positive(cash) {
		return 0, 0, last, errors.New("数量不完整，禁止按估计价格补记")
	}
	return pos.Qty, cash / q, last, nil
}
