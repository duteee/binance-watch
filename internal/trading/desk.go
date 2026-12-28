package trading

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// A ticket is always tied to the environment and market visible at confirmation.
// Clients cannot supply marks, fees, exchange IDs or strategy attribution.
type Ticket struct {
	Portfolio   bool    `json:"portfolio,omitempty"`
	Mode        string  `json:"mode"`
	RequestID   string  `json:"requestId"`
	Universe    string  `json:"universe"`
	Symbol      string  `json:"symbol"`
	Action      string  `json:"action"`
	Side        string  `json:"side"`
	MarginMode  string  `json:"marginMode,omitempty"`
	Borrow      bool    `json:"borrow,omitempty"`
	Type        string  `json:"type"`
	TIF         string  `json:"timeInForce,omitempty"`
	Amount      float64 `json:"usdt,omitempty"`
	Qty         float64 `json:"qty,omitempty"`
	Price       float64 `json:"price,omitempty"`
	Trigger     float64 `json:"trigger,omitempty"`
	Trail       float64 `json:"trailPct,omitempty"`
	EntryID     string  `json:"entryClientId,omitempty"`
	ExpectedQty float64 `json:"expectedQty,omitempty"`
}

func (t Ticket) buy() bool         { return (t.Action == "OPEN") == (t.Side == "LONG") }
func (t Ticket) key() string       { return t.Universe + "/" + t.MarginMode + "/" + t.Symbol + "/" + t.Side }
func (t Ticket) conditional() bool { return t.Type != "MARKET" && t.Type != "LIMIT" }
func (t Ticket) limit() bool {
	return t.Type == "LIMIT" || t.Type == "STOP_LIMIT" || t.Type == "TAKE_PROFIT_LIMIT"
}

type intent struct {
	EntryCost, OtherFees                                  float64
	Acknowledged                                          bool
	SubmittedAt                                           time.Time
	Ticket                                                Ticket
	Order                                                 model.Order
	Info                                                  instrument
	Signal                                                model.Signal
	FX, Reference, Extreme, Reserve, Exposure, Underlying float64
	Leverage, Scale                                       int
	Hedge, Triggered                                      bool
	AlgoID                                                string
	ChildID                                               string
	BaseFee                                               float64
}
type holding struct {
	background                            *backgroundSession // 仅在该仓位离开前台市场期间保留，不写入账本
	EntryNotional                         float64
	Position                              model.Position
	Info                                  instrument
	FX, Margin, Fee, Exposure, Underlying float64
	Borrow, Hedge                         bool
	Updated                               time.Time
}

// Residual records inventory below the tradable lot after base-asset fees.
// Its cost remains invested, separate from cash and sellable positions.
type Residual struct {
	Universe   string  `json:"universe"`
	Symbol     string  `json:"symbol"`
	Asset      string  `json:"asset"`
	MarginMode string  `json:"marginMode,omitempty"`
	Qty        float64 `json:"qty"`
	Cost       float64 `json:"costUsdt"`
	Borrow     bool    `json:"borrow,omitempty"`
}
type state struct {
	Dust                 map[string]Residual `json:",omitempty"`
	P2P                  *p2pState           `json:",omitempty"`
	Settlements          []Settlement
	Portfolio            bool
	Version              int
	Mode, Account, Day   string
	Cash, Peak, DayStart float64
	Seq                  int64
	Locks                map[string]string
	Open                 map[string]holding
	Pending              map[string]intent
	Recent               []model.Order
	Assets               map[string]float64
	Rates                map[string]float64
	Leverages            map[string]int
	Quotes               map[string]Quote
}

// Missing values are corruption. Leveraged losses can produce a nonpositive
// opening equity, in which case we must still load the ledger to manage exits.
func decodeState(raw []byte, dst *state) error {
	v := struct {
		*state
		Cash, DayStart *float64
	}{state: dst}
	if err := json.Unmarshal(raw, &v); err != nil || v.DayStart == nil || v.Cash == nil {
		return errors.New("账本余额或日初权益缺失")
	}
	dst.Cash, dst.DayStart = *v.Cash, *v.DayStart
	return nil
}

type Desk struct {
	portfolioStore                                     store.PortfolioStore
	closingAll                                         int
	haltEpoch                                          uint64
	recheckEntries                                     chan struct{}
	bindIdentity                                       func(int64) error
	identityIssue                                      string
	p2pMu                                              sync.Mutex
	agent, merchant                                    bool
	reviewedP2P                                        string
	nextSettlement                                     map[string]time.Time
	mu                                                 sync.Mutex
	routeMu                                            sync.RWMutex
	busy                                               map[string]bool
	cfg                                                func() config.Config
	eligible                                           func(string) bool
	x                                                  *exchange
	path                                               string
	s                                                  state
	st                                                 store.Store
	emit                                               func(string, any)
	auditSeq                                           atomic.Int64
	lastReconcile                                      time.Time
	auto, allowBorrow, allowShortOption, allowLeverage bool
	problems                                           map[string]string
}

func Enabled(c config.Config) bool {
	return c.Execution.Mode == Paper || c.Execution.Mode == Demo || c.Execution.Mode == Live && c.Binance.LiveTrading && c.Binance.MultiMarket
}
func New(cfg func() config.Config, dir string, st store.Store, emit func(string, any)) (*Desk, error) {
	return NewWithKeys(cfg, dir, st, emit, "", "")
}

func NewWithKeys(cfg func() config.Config, dir string, st store.Store, emit func(string, any), key, secret string) (*Desk, error) {
	c := cfg()
	x, err := exchangeWithKeys(c, key, secret)
	if err != nil {
		return nil, err
	}
	if emit == nil {
		emit = func(string, any) {}
	}
	d := &Desk{cfg: cfg, x: x, path: filepath.Join(dir, "portfolio.json"), st: st, emit: emit, busy: map[string]bool{}, problems: map[string]string{},
		recheckEntries: make(chan struct{}, 1),
		auto:           x.mode == Paper || os.Getenv("BT_AUTO_TRADE") == "1", allowBorrow: x.mode == Paper || os.Getenv("BT_ALLOW_BORROW") == "1",
		allowShortOption: x.mode == Paper || os.Getenv("BT_ALLOW_OPTION_SHORT") == "1", allowLeverage: x.mode == Paper || os.Getenv("BT_ALLOW_LEVERAGE") == "1"}
	account := fmt.Sprintf("%x", sha256.Sum256([]byte(x.mode+"|"+x.key)))
	d.portfolioStore, _ = st.(store.PortfolioStore)
	var b []byte
	if d.portfolioStore != nil {
		b, err = d.portfolioStore.LoadPortfolio()
	} else {
		b, err = os.ReadFile(d.path)
	}
	if errors.Is(err, os.ErrNotExist) {
		v := c.Risk.CapitalUSDT
		d.s = state{Version: 1, Mode: x.mode, Account: account, Day: today(), Cash: v, Peak: v, DayStart: v, Locks: map[string]string{}, Open: map[string]holding{}, Pending: map[string]intent{}, Quotes: map[string]Quote{}, Assets: map[string]float64{}, Rates: map[string]float64{}}
		d.s.Portfolio = x.portfolio
		if d.portfolioStore == nil {
			if err = os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
		}
		if err = d.save(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if decodeState(b, &d.s) != nil || d.s.Version != 1 || d.s.Mode != x.mode || d.s.Account != account ||
		d.s.Open == nil || d.s.Pending == nil || d.s.Locks == nil || d.s.Quotes == nil || d.s.Assets == nil ||
		!valid(d.s.Peak) {
		return nil, errors.New("交易账本损坏、环境或账户不匹配，已保留原文件")
	}
	if d.s.Dust == nil {
		d.s.Dust = map[string]Residual{}
	}
	for id, v := range d.s.Dust {
		if id == "" || (v.Universe != "spot" && v.Universe != "margin") || !valid(v.Qty) || !valid(v.Cost) || !assetPattern.MatchString(v.Asset) || !symbolPattern.MatchString(v.Symbol) {
			return nil, errors.New("零散余额账本异常")
		}
	}
	if d.s.Portfolio != x.portfolio {
		if len(d.s.Pending)+len(d.s.Open) > 0 {
			return nil, errors.New("原保证金模式仍有持仓或委托，禁止更换账户通道")
		}
		d.s.Portfolio = x.portfolio
		d.s.Leverages = nil
		if err = d.save(); err != nil {
			return nil, err
		}
	}
	if d.s.Rates == nil {
		return nil, errors.New("缺少闪兑资产估值")
	}
	for asset, qty := range d.s.Assets {
		if !assetPattern.MatchString(asset) || qty < 0 || !valid(d.s.Rates[asset]) {
			return nil, errors.New("闪兑账本异常")
		}
		if qty > 0 {
			d.problems["asset:"+asset] = "等待刷新闪兑资产估值"
		}
	}
	for k, h := range d.s.Open {
		p := h.Position
		key := Ticket{Universe: p.Universe, Symbol: p.Symbol, MarginMode: p.MarginMode, Side: p.Side}
		rt, routeErr := x.route(p.Universe)
		if routeErr != nil ||
			rt.order == "" ||
			k != key.key() ||
			!symbolPattern.MatchString(p.Symbol) ||
			p.Side != "LONG" && p.Side != "SHORT" ||
			p.EntryTS.IsZero() ||
			p.EntryClientID == "" ||
			!valid(p.Qty) ||
			!valid(p.EntryPrice) ||
			!valid(h.Info.Step) ||
			!valid(h.Info.Unit) ||
			!valid(h.FX) ||
			!valid(h.Margin) {
			return nil, errors.New("交易账本持仓异常")
		}
		// Older books could store a net buy smaller than a single lot as
		// a position. Preserve its full booked cost without changing cash.
		if p.Side == "LONG" && (p.Universe == "spot" || p.Universe == "margin") && p.Qty < h.Info.Step && !d.hasPending(k) {
			if _, exists := d.s.Dust[p.EntryClientID]; exists || !assetPattern.MatchString(h.Info.Base) {
				return nil, errors.New("零散余额与持仓记录不符")
			}
			d.s.Dust[p.EntryClientID] = Residual{Universe: p.Universe, Symbol: p.Symbol, Asset: h.Info.Base, MarginMode: p.MarginMode, Qty: p.Qty, Cost: h.Margin, Borrow: h.Borrow}
			delete(d.s.Open, k)
			continue
		}
		if h.EntryNotional == 0 {
			h.EntryNotional = h.entryValue()
			d.s.Open[k] = h
		}
		d.problems[k] = "恢复持仓，等待行情和账户核对"
	}
	for id, o := range d.s.Pending {
		t, ord := o.Ticket, o.Order
		rt, routeErr := x.route(t.Universe)
		side := "SELL"
		if t.buy() {
			side = "BUY"
		}
		if routeErr != nil ||
			rt.order == "" ||
			id != "bt-"+t.RequestID ||
			id != ord.ClientID ||
			!idPattern.MatchString(t.RequestID) ||
			t.Mode != x.mode ||
			t.Portfolio != x.usesPM(t.Universe) ||
			ord.Mode != x.mode ||
			t.Universe != ord.Universe ||
			t.Symbol != ord.Symbol ||
			side != ord.Side ||
			ord.Type != t.Type ||
			!active(ord.Status) ||
			!valid(ord.Qty) ||
			ord.FilledQty < 0 ||
			ord.FilledQty > ord.Qty ||
			o.Leverage < 1 ||
			!valid(o.FX) ||
			!valid(o.Info.Step) ||
			!valid(o.Info.Unit) {
			return nil, errors.New("未决委托身份异常")
		}
		if t.Action == "CLOSE" {
			if h, ok := d.s.Open[t.key()]; !ok || h.Position.EntryClientID != t.EntryID {
				return nil, errors.New("未决退出与持仓不匹配")
			}
		} else if t.Action != "OPEN" {
			return nil, errors.New("未决委托方向异常")
		}
		if ord.Status == "WAITING" && (!o.localTrigger() || o.Triggered || ord.FilledQty != 0) {
			return nil, errors.New("本地条件单状态异常")
		}
	}
	d.auditSeq.Store(time.Now().UnixMicro())
	d.nextSettlement = map[string]time.Time{}
	d.agent = x.mode == Live && os.Getenv("BT_P2P_AGENT") == "1"
	d.merchant = d.agent && os.Getenv("BT_P2P_MERCHANT") == "1"
	if err := d.initP2P(); err != nil {
		return nil, err
	}
	return d, nil
}
func today() string          { return time.Now().UTC().Format("2006-01-02") }
func (d *Desk) Mode() string { return d.x.mode }
func (d *Desk) SetEligible(check func(string) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.eligible = check
}
func (d *Desk) save() error {
	return d.commit(nil, nil)
}

func (d *Desk) commit(order *model.Order, trade *model.TradeRecord) error {
	var err error
	if d.portfolioStore != nil {
		err = d.portfolioStore.SavePortfolio(d.s, order, trade)
	} else {
		err = store.SaveJSON(d.path, d.s)
	}
	if err != nil {
		d.s.Locks["storage"] = "账本写入失败，请核查"
		return err
	}
	return nil
}
func (d *Desk) next() int64 { d.s.Seq++; return d.s.Seq }
func requestID() string     { var v [12]byte; rand.Read(v[:]); return hex.EncodeToString(v[:]) }
func (d *Desk) RecordSignal(sig model.Signal) error {
	if d.st != nil {
		if err := d.st.AppendSignal(sig); err != nil {
			d.failLog()
			return err
		}
	}
	return nil
}
func (d *Desk) failLog() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.s.Locks["storage"] = "流水写入失败"
	_ = d.save()
}
func (d *Desk) RecordAudit(ev model.AuditEvent) {
	ev.ID = d.auditSeq.Add(1)
	if ev.TS.IsZero() {
		ev.TS = time.Now()
	}
	if st, ok := d.st.(store.AuditStore); ok && st.AppendAudit(ev) != nil {
		d.failLog()
	}
	d.emit("audit", ev)
}
func (d *Desk) WithRoutingChange(fn func() (execution.Broker, error)) error {
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	_, err := fn()
	if err == nil {
		// 即使两次市场切换之间没有轮询，也不能把旧观察期带回后台。
		foreground := d.cfg().Market.Universe
		d.mu.Lock()
		for key, h := range d.s.Open {
			if h.background != nil && h.Position.Universe == foreground {
				h.background = nil
				d.s.Open[key] = h
			}
		}
		d.mu.Unlock()
	}
	return err
}
func (d *Desk) WithTrackedSymbols(apply func(map[string]float64)) {
	WithTrackedDesks([]*Desk{d}, apply)
}

// WithTrackedDesks holds each running ledger, in stable account order, until
// the feed has installed its new pool. Otherwise an entry could pass the old
// eligibility check while its symbol is being removed from the subscription.
func WithTrackedDesks(desks []*Desk, apply func(map[string]float64)) {
	m := map[string]float64{}
	for _, d := range desks {
		d.mu.Lock()
		defer d.mu.Unlock()
		u := d.cfg().Market.Universe
		for _, h := range d.s.Open {
			if h.Position.Universe == u {
				m[h.Position.Symbol] = h.Info.Tick
			}
		}
		for _, o := range d.s.Pending {
			if o.Ticket.Universe == u {
				m[o.Ticket.Symbol] = o.Info.Tick
			}
		}
	}
	apply(m)
}
func (d *Desk) HasPositionMap() map[string]bool {
	out := map[string]bool{}
	for _, p := range d.Positions() {
		if p.Universe == d.cfg().Market.Universe {
			out[p.Symbol] = true
		}
	}
	return out
}
func (d *Desk) Positions() []model.Position {
	d.mu.Lock()
	defer d.mu.Unlock()
	ps := []model.Position{}
	for _, h := range d.s.Open {
		p := h.Position
		p.ScaleOutSteps = slices.Clone(p.ScaleOutSteps)
		p.ExitPolicy = slices.Clone(p.ExitPolicy)
		ps = append(ps, p)
	}
	return ps
}
func (d *Desk) Cash() float64   { return d.RiskSnapshot().Cash }
func (d *Desk) Equity() float64 { return d.RiskSnapshot().Equity }
func (d *Desk) Halted() bool    { return d.RiskSnapshot().Halted }
func (d *Desk) RiskSnapshot() execution.RiskSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.riskView()
}

// riskView 仅读取当前估值。增加查询者不能改变权益峰值、交易日或风险锁。
func (d *Desk) riskView() execution.RiskSnapshot {
	c := d.cfg()
	r := execution.RiskSnapshot{AsOf: time.Now(), LastReconcile: d.lastReconcile, Mode: d.x.mode, Universe: c.Market.Universe, Locks: maps.Clone(d.s.Locks), Cash: d.s.Cash, Equity: d.s.Cash, Positions: []model.Position{}, Pending: []model.OrderIntent{}}
	if d.identityIssue != "" {
		r.Locks["identity"] = d.identityIssue
	}
	for k, problem := range d.problems {
		r.Locks["check:"+k] = problem
	}
	if d.s.P2P != nil && d.s.P2P.Unknown != "" {
		r.Locks["p2p"] = "P2P 广告操作待核对"
	}
	if d.x.portfolio && d.x.mode == Live {
		pm := d.x.pmSnapshot()
		if pm.Status != "NORMAL" || time.Since(pm.AsOf) > time.Minute {
			r.Locks["portfolio"] = "组合保证金账户未就绪或受限，请核实"
		}
	}
	for _, v := range d.s.Dust {
		r.Equity += v.Cost
		r.Gross += v.Cost
		r.Net += v.Cost
	}
	for k, n := range d.s.Assets {
		v := n * d.s.Rates[k]
		r.Equity += v
		r.Gross += v
		r.Net += v
	}
	for k, h := range d.s.Open {
		p := h.Position
		p.ExitPolicy = nil
		p.ScaleOutSteps = slices.Clone(p.ScaleOutSteps)
		r.Positions = append(r.Positions, p)
		if h.Info.expired(p.Universe, p.Symbol, r.AsOf) {
			r.Locks["expiry:"+k] = "合约已到期，等待交割回报"
		}
		r.Equity += h.Margin + p.UnrealizedPnL
		r.Gross += h.Exposure
		if p.Side == "SHORT" {
			r.Net -= h.Exposure
		} else {
			r.Net += h.Exposure
		}
		if time.Since(h.Updated) > 45*time.Second {
			r.Locks["stale:"+k] = "持仓估值过期"
		}
	}
	for _, o := range d.s.Pending {
		t := o.Ticket
		r.Pending = append(r.Pending, model.OrderIntent{ClientID: o.Order.ClientID, Symbol: t.Symbol, Universe: t.Universe, Mode: t.Mode, Kind: t.Action, OrderType: t.Type, Qty: o.Order.Qty, Side: o.Order.Side, RefPrice: o.Reference, TS: o.Order.TS})
		if t.Action == "OPEN" {
			r.Reserved += o.Reserve
			r.Gross += o.Exposure
		}
		if o.Order.Status == "UNKNOWN" || o.Order.Status == "SUBMITTING" {
			r.Locks["pending:"+o.Order.ClientID] = "委托结果待核对"
		}
	}
	for _, q := range d.s.Quotes {
		if q.Status == "PROCESS" || q.Status == "UNKNOWN" {
			r.Locks["convert:"+q.ID] = "闪兑待核账"
		}
	}
	r.Peak = max(d.s.Peak, r.Equity)
	r.DayStart = d.s.DayStart
	if d.s.Day != r.AsOf.UTC().Format(time.DateOnly) {
		r.DayStart = r.Equity
		delete(r.Locks, "daily")
	}
	r.DailyPnL = r.Equity - r.DayStart
	r.DailyLimit = c.Risk.DailyLossLimitUSDT
	if pct := r.DayStart * c.Risk.DailyLossLimitPct / 100; pct > 0 && (r.DailyLimit == 0 || pct < r.DailyLimit) {
		r.DailyLimit = pct
	}
	r.DrawdownPct = 100 * (1 - r.Equity/r.Peak)
	if !valid(r.Equity) || !valid(r.DayStart) {
		r.Locks["daily"] = "账户权益或日初权益非正，禁止新增风险"
	} else if r.DailyLimit > 0 && r.DailyPnL <= -r.DailyLimit {
		r.Locks["daily"] = "达到当日亏损限制"
	}
	if c.Risk.MaxDrawdownPct > 0 && r.DrawdownPct >= c.Risk.MaxDrawdownPct {
		r.Locks["drawdown"] = "达到回撤限制"
	}
	r.Halted = len(r.Locks) > 0
	r.BudgetWarning = execution.BudgetWarning(r.DayStart, r.DailyLimit, c.Risk.MaxOrderUSDT)
	r.CanResume = r.Halted && d.resumeErrorLocked(r) == nil
	sort.Slice(r.Positions, func(i, j int) bool { return r.Positions[i].EntryTS.Before(r.Positions[j].EntryTS) })
	sort.Slice(r.Pending, func(i, j int) bool { return r.Pending[i].TS.Before(r.Pending[j].TS) })
	return r
}

// 只在后台估值轮次、成交结算及写操作的风控检查中推进账本。调用方持有 d.mu。
func (d *Desk) advanceRiskLocked() (execution.RiskSnapshot, bool) {
	r := d.riskView()
	day := r.AsOf.UTC().Format(time.DateOnly)
	changed := d.s.Day != day || d.s.Peak != r.Peak
	if d.s.Day != day {
		d.s.Day, d.s.DayStart = day, r.DayStart
		delete(d.s.Locks, "daily")
	}
	d.s.Peak = r.Peak
	for _, k := range []string{"daily", "drawdown"} {
		if r.Locks[k] != "" && d.s.Locks[k] == "" {
			d.s.Locks[k] = r.Locks[k]
			changed = true
		}
	}
	return r, changed
}

func (d *Desk) risk() execution.RiskSnapshot {
	r, changed := d.advanceRiskLocked()
	if changed && d.save() != nil {
		return d.riskView()
	}
	return r
}

func (d *Desk) resumeErrorLocked(r execution.RiskSnapshot) error {
	if d.closingAll > 0 || len(r.Pending) > 0 || r.Locks["emergency"] != "" && len(r.Positions) > 0 {
		return errors.New("存在未决委托或紧急退出残仓")
	}
	for k, v := range r.Locks {
		if k != "manual" && k != "emergency" {
			return errors.New(v)
		}
	}
	return nil
}
func (d *Desk) SetHalted(stop bool, reason string) {
	if !stop {
		_ = d.Resume(reason)
		return
	}
	_ = d.PauseEntries(reason)
}

// PauseEntries leaves exit and reconciliation loops running. If persistence
// fails we remain halted in memory and surface the storage failure to the user.
func (d *Desk) PauseEntries(reason string) error {
	d.mu.Lock()
	d.haltEpoch++
	d.s.Locks["manual"] = reason
	err := d.save()
	d.mu.Unlock()
	d.RecheckStrategyEntries()
	d.RecordAudit(model.AuditEvent{Kind: "HALT", Reason: reason})
	if err != nil {
		return errors.New("已在内存中暂停开仓，暂停状态保存失败，请核查账本")
	}
	return nil
}
func (d *Desk) Resume(reason string) error {
	d.mu.Lock()
	epoch, closing := d.haltEpoch, d.closingAll > 0
	d.mu.Unlock()
	if closing {
		return errors.New("正在紧急退出，暂不可恢复")
	}
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.risk()
	if epoch != d.haltEpoch {
		return errors.New("暂停状态已更新，请重新核对")
	}
	if err := d.resumeErrorLocked(r); err != nil {
		return err
	}
	before := maps.Clone(d.s.Locks)
	delete(d.s.Locks, "manual")
	delete(d.s.Locks, "emergency")
	if err := d.save(); err != nil {
		maps.Copy(d.s.Locks, before)
		return err
	}
	return nil
}
func (d *Desk) ResetDrawdown() error {
	d.mu.Lock()
	r := d.risk()
	if r.Locks["manual"] == "" || r.Locks["drawdown"] == "" || len(r.Positions)+len(r.Pending) > 0 || !valid(r.Equity) {
		d.mu.Unlock()
		return errors.New("请先人工暂停，核对并结清持仓、闪兑资产与委托")
	}
	for _, qty := range d.s.Assets {
		if qty > 0 {
			d.mu.Unlock()
			return errors.New("请先结清闪兑资产")
		}
	}
	for _, dust := range d.s.Dust {
		if dust.Borrow {
			d.mu.Unlock()
			return errors.New("请先核对借币仓位的零散余额及负债")
		}
	}
	for _, q := range d.s.Quotes {
		if q.Status == "PROCESS" || q.Status == "UNKNOWN" {
			d.mu.Unlock()
			return errors.New("存在未核对闪兑")
		}
	}
	peak, reason := d.s.Peak, d.s.Locks["drawdown"]
	d.s.Peak = r.Equity
	delete(d.s.Locks, "drawdown")
	err := d.save()
	if err != nil {
		d.s.Peak, d.s.Locks["drawdown"] = peak, reason
	}
	d.mu.Unlock()
	if err == nil {
		d.RecordAudit(model.AuditEvent{Kind: "DRAWDOWN_RESET", Reason: "人工重置回撤基准"})
	}
	return err
}
func (d *Desk) OpenManual(ctx context.Context, u, symbol, side string, usdt float64) (*model.Order, error) {
	if d.x.mode != Paper {
		return nil, errors.New("请使用交易面板确认当前环境后下单")
	}
	return d.fromSignal(ctx, model.Signal{Universe: u, Symbol: symbol, Side: side, Reason: "手动委托"}, usdt)
}
func (d *Desk) OpenFromSignalWithSize(ctx context.Context, s model.Signal, v float64) (*model.Order, error) {
	if !d.auto {
		return nil, errors.New("当前环境未授权策略交易")
	}
	return d.fromSignal(ctx, s, math.Min(v, d.cfg().Risk.MaxOrderUSDT))
}
func (d *Desk) fromSignal(ctx context.Context, s model.Signal, v float64) (*model.Order, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	if s.Universe != d.cfg().Market.Universe {
		return nil, errors.New("策略行情市场已变更")
	}
	t := Ticket{Mode: d.x.mode, RequestID: requestID(), Action: "OPEN", Side: s.Side, Symbol: s.Symbol, Universe: s.Universe, Type: "MARKET", Amount: v}
	t.Portfolio = d.x.usesPM(t.Universe)
	if t.Universe == "margin" {
		t.MarginMode = "cross"
		t.Borrow = s.Side == "SHORT" && d.allowBorrow
	}
	return d.submit(ctx, t, s, 0, true)
}
