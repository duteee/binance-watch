package trading

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

const feeRate = 0.001

var idPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{8,30}$")

func (d *Desk) validate(t Ticket, automatic bool) error {
	if t.Mode != d.x.mode || !idPattern.MatchString(t.RequestID) {
		return errors.New("环境或委托编号不匹配")
	}
	if _, err := d.x.route(t.Universe); err != nil {
		return err
	}
	if t.Portfolio != d.x.usesPM(t.Universe) || t.Portfolio && t.MarginMode == "isolated" {
		return errors.New("请按当前账户模式提交，组合保证金杠杆仅支持全仓")
	}
	if t.Universe == "convert" || !symbolPattern.MatchString(t.Symbol) {
		return errors.New("交易对无效")
	}
	if t.Action != "OPEN" && t.Action != "CLOSE" || t.Side != "LONG" && t.Side != "SHORT" {
		return errors.New("请明确指定开平仓和方向")
	}
	if t.Action == "CLOSE" && (t.EntryID == "" || t.Amount != 0 || !valid(t.ExpectedQty)) || t.Action == "OPEN" && (t.EntryID != "" || t.ExpectedQty != 0) {
		return errors.New("请核对原持仓编号")
	}
	if valid(t.Qty) == valid(t.Amount) || t.Qty < 0 || t.Amount < 0 {
		return errors.New("数量或 USDT 金额应且仅应填写一项正数")
	}
	if t.Side == "SHORT" {
		switch t.Universe {
		case "spot":
			return errors.New("现货不可做空")
		case "margin":
			if t.Action == "OPEN" && !t.Borrow {
				return errors.New("杠杆做空需明确授权借币")
			}
		}
	}
	if err := d.entryPermission(t, automatic); err != nil {
		return err
	}
	if t.Universe == "margin" {
		if t.MarginMode != "cross" && t.MarginMode != "isolated" {
			return errors.New("请选择全仓或逐仓")
		}
		if t.Borrow && t.Action != "OPEN" {
			return errors.New("未授权自动借币")
		}
	} else if t.MarginMode != "" || t.Borrow {
		return errors.New("该市场不支持杠杆借币参数")
	}
	if !slices.Contains([]string{"MARKET", "LIMIT", "STOP", "STOP_LIMIT", "TAKE_PROFIT", "TAKE_PROFIT_LIMIT", "TRAILING_STOP", "OCO"}, t.Type) {
		return errors.New("不支持的订单类型")
	}
	if t.Universe == "options" && t.Type != "LIMIT" && !automatic {
		return errors.New("期权只支持限价单")
	}
	if t.limit() {
		if !valid(t.Price) || !slices.Contains([]string{"GTC", "IOC", "FOK"}, t.TIF) {
			return errors.New("限价或有效期不正确")
		}
	} else if t.TIF != "" || t.Price != 0 && t.Type != "OCO" {
		return errors.New("该委托不接受限价或有效期")
	}
	if t.Type == "OCO" && (t.Action != "CLOSE" || !valid(t.Price)) {
		return errors.New("双向止盈止损仅用于平仓")
	}
	if t.Type == "TRAILING_STOP" {
		if t.Trail < 0.1 || t.Trail > 10 || t.Trigger != 0 {
			return errors.New("跟踪回调比例应为 0.1% 至 10%")
		}
	} else if t.Trail != 0 || t.conditional() != valid(t.Trigger) || t.Trigger < 0 {
		return errors.New("触发价参数错误")
	}
	return nil
}

func (d *Desk) Place(ctx context.Context, t Ticket) (*model.Order, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	return d.submit(ctx, t, model.Signal{Reason: "手动委托"}, 0, false)
}
func (d *Desk) submit(ctx context.Context, t Ticket, s model.Signal, scale int, automatic bool, prior ...model.Activity) (*model.Order, error) {
	if err := d.validate(t, automatic); err != nil {
		return nil, err
	}
	if t.Action == "OPEN" && d.identityPending() {
		return nil, errors.New("币安账户身份未通过核验，禁止开仓，请查看账户管理")
	}
	id := "bt-" + t.RequestID
	d.mu.Lock()
	if d.known(id) {
		d.mu.Unlock()
		return nil, errors.New("该编号已受理，请查原订单")
	}
	d.mu.Unlock()
	i, err := d.x.instrument(ctx, t.Universe, t.Symbol)
	if err != nil {
		return nil, err
	}
	b, err := d.x.depth(ctx, t.Universe, t.Symbol, i)
	if err != nil {
		return nil, err
	}
	if t.Action == "OPEN" && t.Universe == "options" && t.Side == "SHORT" && !i.Naked && d.x.mode != Paper {
		return nil, errors.New("此期权不允许卖方裸开仓")
	}
	a := account{leverage: 1, hedge: futures(t.Universe)}
	if d.x.mode != Paper {
		a, err = d.x.inspect(ctx, t, i, b)
		if err != nil {
			return nil, err
		}
	} else {
		d.mu.Lock()
		a.leverage = max(1, d.s.Leverages[t.Universe+"/"+t.Symbol])
		d.mu.Unlock()
	}
	c := d.cfg()
	price := b.price(t.buy())
	if automatic && (c.Execution.OrderType == "LIMIT_IOC" || t.Universe == "options") {
		bps := c.Execution.MaxSlippageBps
		if bps <= 0 {
			bps = 50
		}
		t.Type, t.TIF = "LIMIT", "IOC"
		t.Price = execution.IOCPrice(price, i.Tick, bps, t.buy())
		if !valid(t.Price) {
			return nil, errors.New("无法确认 IOC 限价")
		}
	}
	if t.Price != 0 && !multiple(t.Price, i.Tick) || t.Trigger != 0 && !multiple(t.Trigger, i.Tick) {
		return nil, fmt.Errorf("价格需为 %s 的整数倍", num(i.Tick))
	}
	if t.Type == "OCO" && (!(t.Trigger < price && price < t.Price) && !t.buy() || !(t.Price < price && price < t.Trigger) && t.buy()) {
		return nil, errors.New("请在当前价两侧分别设置止盈限价与止损触发价")
	}
	if t.limit() {
		price = t.Price
	} else if t.Trigger > 0 && t.Type != "OCO" {
		price = max(price, t.Trigger)
	}
	// A marketable short limit can execute far above the specified minimum.
	// Size and reserve using the larger value, then check the actual limit.
	budgetPrice := price
	if t.Action == "OPEN" && t.Side == "SHORT" {
		budgetPrice = max(price, b.price(false), t.Trigger)
	}
	qty := t.Qty
	if t.Amount > 0 {
		qty = i.size(t.Amount, budgetPrice, b.fx, t.Type == "MARKET")
	}
	now := time.Now()
	o := intent{Ticket: t, Info: i, Extreme: b.price(t.buy()), Signal: s, Scale: scale, priorActivities: prior,
		Order: model.Order{Symbol: t.Symbol, Universe: t.Universe, ClientID: id, Side: "SELL", Type: t.Type, Mode: t.Mode, Qty: qty, Price: t.Price, TS: now, UpdateTS: now, Status: "SUBMITTING", Reason: s.Reason}}
	if err = o.reprice(a, b, price, budgetPrice); err != nil {
		return nil, err
	}
	if t.buy() {
		o.Order.Side = "BUY"
	}
	if o.localTrigger() {
		o.Order.Status = "WAITING"
	}
	if err = d.reserve(&o, a, b); err != nil {
		return nil, err
	}
	defer d.release(id)
	return d.dispatchReserved(ctx, o, b)
}

// Only a fresh reservation reaches this point. A resting paper order may
// match again on every poll, and a restored order is never a new submission.
func (d *Desk) dispatchReserved(ctx context.Context, o intent, b book) (*model.Order, error) {
	if o.Order.Status == "WAITING" {
		// reserve prepared the exact observation before any trigger can
		// change quantity, price or attribution.
		if n := len(o.priorActivities); n != 0 {
			d.emit("activity", o.priorActivities[n-1])
		}
		return &o.Order, nil
	}
	if d.x.mode != Paper {
		return d.send(ctx, o)
	}
	d.emitReservation(&o)
	if err := o.Signal.CheckEntryTime(time.Now()); err != nil {
		return d.cancelUnsent(o, err)
	}
	return d.match(o, b)
}

func (o *intent) reprice(a account, b book, price, budgetPrice float64) error {
	t, i, qty := o.Ticket, o.Info, o.Order.Qty
	// One-way USD-M exits carry reduceOnly. The minimum notional
	// exemption does not change the lot size or apply to hedge orders.
	if t.Action == "CLOSE" && t.Universe == "futures" && (!a.hedge || t.Mode == Paper) {
		i.MinValue = 0
	}
	if err := i.check(qty, price, t.Type == "MARKET" || o.Triggered && !t.limit()); err != nil {
		return err
	}
	if a.leverage < 1 {
		return errors.New("无法确认杠杆倍数")
	}
	o.Hedge, o.Leverage = a.hedge, a.leverage
	o.Reference, o.FX, o.Underlying = price, b.fx, b.underlying
	v := i.value(qty, budgetPrice, b.fx)
	o.Exposure = v
	if t.Universe == "options" && t.Side == "SHORT" {
		o.Exposure = max(v, b.underlying*qty*i.Unit)
	}
	o.Reserve = o.Exposure/float64(a.leverage) + v*feeRate
	return nil
}

func (d *Desk) known(id string) bool {
	if _, ok := d.s.Dust[id]; ok {
		return true
	}
	if _, ok := d.s.Pending[id]; ok {
		return true
	}
	for _, h := range d.s.Open {
		if h.Position.EntryClientID == id {
			return true
		}
	}
	if slices.ContainsFunc(d.s.Recent, func(o model.Order) bool { return o.ClientID == id }) {
		return true
	}
	if journal, ok := d.st.(interface{ HasClientOrder(string) (bool, error) }); ok {
		seen, err := journal.HasClientOrder(id)
		if err != nil {
			d.s.Locks["storage"] = "无法核对历史委托编号"
			return true
		}
		return seen
	}
	return false
}
func (d *Desk) reserve(o *intent, a account, b book) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := o.Order.ClientID
	prev, exists := d.s.Pending[id]
	if o.Triggered {
		if !exists || prev.Order.Status != "WAITING" || !d.busy[id] {
			return errors.New("条件单状态已变更")
		}
	} else if d.known(id) {
		return errors.New("重复请求，请查原订单")
	}
	if time.Since(b.at) > 12*time.Second {
		return errors.New("盘口已过期，请重新提交")
	}
	if o.Info.expired(o.Ticket.Universe, o.Ticket.Symbol, time.Now()) {
		return errors.New("合约已到期")
	}
	t := o.Ticket
	h, held := d.s.Open[t.key()]
	for k, v := range d.s.Pending {
		if k == id {
			continue
		}
		same := v.Ticket.Universe == t.Universe && v.Ticket.Symbol == t.Symbol
		strategy := t.Action == "OPEN" && (v.Signal.StrategyID != "" || o.Signal.StrategyID != "")
		if v.Ticket.key() == t.key() || same && (strategy || !a.hedge && v.Ticket.MarginMode == t.MarginMode) {
			return errors.New("已有未完成委托，请先查单或撤单")
		}
	}
	if t.Action == "CLOSE" {
		if !held || h.Position.EntryClientID != t.EntryID || h.Position.Qty != t.ExpectedQty || o.Order.Qty > h.Position.Qty {
			return errors.New("持仓已变化，请刷新后再平仓")
		}
		if o.Scale > 0 && slices.Contains(h.Position.ScaleOutSteps, o.Scale) {
			return errors.New("该分批平仓步骤已经执行")
		}
		if d.x.mode != Paper && !a.matches(h) {
			return errors.New("交易所持仓不匹配，禁止平仓")
		}
		o.Ticket.Borrow = h.Borrow
	} else {
		if err := o.Signal.CheckEntryTime(time.Now()); err != nil {
			return err
		}
		if err := d.entryPermission(t, o.strategyEntry()); err != nil {
			return err
		}
		adding := o.Signal.IsAdd()
		if held && !adding {
			return errors.New("已有同方向仓位")
		}
		for key, other := range d.s.Open {
			if adding && key == t.key() {
				continue
			}
			p := other.Position
			if p.Universe == t.Universe && p.Symbol == t.Symbol && (p.MarginMode == t.MarginMode && !a.hedge || p.StrategyID != "" || o.Signal.StrategyID != "") {
				return errors.New("不可叠加单向或策略持仓")
			}
		}
		if adding {
			p := &h.Position
			if !held || h.Borrow || t.Borrow || h.Hedge != o.Hedge || p.Leverage != o.Leverage ||
				o.Info.Inverse != h.Info.Inverse || o.Info.Unit != h.Info.Unit ||
				o.Info.Quote != h.Info.Quote || o.Info.Base != h.Info.Base || o.Info.Step != h.Info.Step ||
				!o.Signal.MatchesScaleIn(p, false) {
				return errors.New("原仓不存在或合约规格、杠杆或借贷状态不符")
			}
			if d.x.mode != Paper && !a.matches(h) {
				return errors.New("交易所持仓与原仓不一致，禁止加仓")
			}
			// Refresh equity and exposure together before the portfolio checks.
			mark(&h, b.price(!t.buy()), b.fx, b.underlying)
			d.s.Open[t.key()] = h
		}
		r := d.risk()
		if adding {
			p := &h.Position
			if err := execution.CheckScaleIn(o.Signal, p, o.Exposure, r.Equity, p.CurrentPrice, h.entryValue()); err != nil {
				return err
			}
			o.AddBase = &entryBasis{Qty: p.Qty, Price: p.EntryPrice, Margin: h.Margin, Fee: h.Fee, Notional: h.entryValue()}
			r.Gross += max(0, h.Info.value(p.Qty, o.Reference, b.fx)-h.Exposure)
		}
		if exists {
			r.Reserved -= prev.Reserve
			r.Gross -= prev.Exposure
		}
		cfg := d.cfg()
		c := cfg.Risk
		if o.Signal.StrategyID != "" && (cfg.Market.Universe != t.Universe || d.eligible != nil && !d.eligible(t.Symbol)) {
			return errors.New("策略标的已退出当前监控池")
		}
		if execution.EntryExcluded(cfg.Market.ExcludeSymbols, t.Symbol, o.Info.Base) {
			return errors.New("该标的已被排除")
		}
		if r.Halted {
			return errors.New("风险暂停或有未确认委托，禁止新增风险")
		}
		count := len(r.Positions)
		for k, v := range d.s.Pending {
			if k != id && v.Ticket.Action == "OPEN" {
				if _, position := d.s.Open[v.Ticket.key()]; !position {
					count++
				}
			}
		}
		if count > c.MaxOpenPositions || !adding && count == c.MaxOpenPositions {
			return errors.New("达到全市场仓位上限")
		}
		if c.MaxSpreadPct > 0 && 100*(b.price(true)-b.price(false))/b.mid() > c.MaxSpreadPct {
			return errors.New("盘口价差超过风控限制")
		}
		if !valid(o.Exposure) || o.Exposure > c.MaxOrderUSDT+1e-9 {
			return errors.New("超过单笔名义风险上限")
		}
		if c.MaxGrossPct > 0 && r.Gross+o.Exposure > r.Equity*c.MaxGrossPct/100 {
			return errors.New("超过全市场总敞口上限")
		}
		if r.Cash-r.Reserved < o.Reserve {
			return errors.New("可用策略资金不足，含手续费和挂单预留")
		}
		if d.x.mode == Paper && t.Portfolio && d.paperCollateral(r) < o.Reserve {
			return errors.New("扣除模拟仓位浮亏后组合保证金不足")
		}
		if d.x.mode != Paper {
			if t.Portfolio && a.collateral < o.Reserve || !t.Borrow && a.available < o.Reserve {
				return errors.New("交易所可用资金不足")
			}
			if !adding && a.position != 0 || t.Universe == "margin" && a.debt > 0 {
				return errors.New("交易所已有仓位或借款，请先核实")
			}
			if t.Universe == "margin" && t.Side == "SHORT" && a.inventory > 0 {
				return errors.New("杠杆账户已有基础币余额，做空可能卖出原有资产")
			}
		}
	}
	if d.x.mode != Paper && (t.Universe == "spot" || t.Universe == "margin") {
		if t.buy() {
			if o.AddBase != nil && (a.freeBase+1e-12 < h.Position.Qty || a.inventory+1e-12 < d.protectedAsset(t, o.Info.Base, id)) {
				return errors.New("基础资产不足以覆盖已有仓位，禁止加仓")
			}
			protected := d.protectedAsset(t, o.Info.Quote, id)
			if protected > 0 && a.available+1e-10 < protected*b.fx+o.Reserve {
				return errors.New("报价资产已用于其他持仓、委托或闪兑")
			}
		} else if t.Action == "CLOSE" {
			protected := d.protectedAsset(t, o.Info.Base, id) - h.Position.Qty
			if a.inventory+1e-12 < protected+o.Order.Qty || a.freeBase+1e-12 < o.Order.Qty {
				return errors.New("可用基础资产不足，不能动用其他持仓")
			}
		}
	}
	if !exists {
		o.Order.ID = d.next()
	}
	if o.Order.Status == "SUBMITTING" {
		o.SubmittedAt = time.Now()
		o.Order.UpdateTS = o.SubmittedAt
	}
	if o.Order.Status == "WAITING" {
		a := o.orderActivity(d.orderOwnerLocked(*o))
		a.Original = new(model.ActivityPublication)
		o.priorActivities = append(o.priorActivities, a)
	}
	d.s.Pending[id] = *o
	d.busy[id] = true
	if err := d.saveReservation(o); err != nil {
		if exists {
			d.s.Pending[id] = prev
		} else {
			delete(d.s.Pending, id)
			delete(d.busy, id)
		}
		return err
	}
	return nil
}

// A strategy can be disabled while the exchange is returning depth and
// balances. Only a committed reservation authorizes sending the entry.
func (d *Desk) saveReservation(o *intent) error {
	if d.portfolioStore == nil || !o.strategyEntry() {
		return d.save()
	}
	err := d.portfolioStore.SavePortfolioIf(d.s, nil, o.checkStrategy)
	if err != nil && !errors.Is(err, strategyx.ErrInactiveStrategy) {
		d.s.Locks["storage"] = "账本写入失败，请核查"
	}
	return err
}

func (o intent) strategyEntry() bool {
	return o.Ticket.Action == "OPEN" && o.Signal.StrategyID != ""
}

func (o intent) checkStrategy(tx *sql.Tx, accountID string) error {
	s := o.Signal
	return strategyx.CheckEntryActivation(tx, accountID, s.StrategyID, s.StrategyVersion, s.SwitchRevision)
}

func (d *Desk) release(id string) { d.mu.Lock(); delete(d.busy, id); d.mu.Unlock() }
func (d *Desk) claim(id string) (intent, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	o, ok := d.s.Pending[id]
	if !ok || d.busy[id] {
		return intent{}, false
	}
	d.busy[id] = true
	return o, true
}
func (o intent) localTrigger() bool {
	t := o.Ticket
	if o.nativeOCO() {
		return false
	}
	return t.Type == "OCO" || t.conditional() && (t.Mode == Paper || t.Type == "TRAILING_STOP" && !futures(t.Universe))
}
func (o intent) algo() bool {
	return futures(o.Ticket.Universe) && o.Ticket.conditional() && !o.Triggered
}

func (o intent) cancellableRemainder(p model.Position) bool {
	if o.Ticket.Action != "OPEN" || !cancelable(o.Order.Status) {
		return false
	}
	if o.Signal.IsAdd() {
		return o.matchesAdd(&p)
	}
	return o.Order.ClientID == p.EntryClientID && o.Order.Status == "PARTIALLY_FILLED"
}

func (d *Desk) ExitPosition(ctx context.Context, e execution.ExitRequest) (*model.Order, float64, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	// A strategy can receive a protective edge after only part of its
	// entry filled. Cancel only that entry, then re-read the final quantity.
	if e.TriggerActivity != nil && e.Fraction == 1 && e.ExpectedQty == 0 {
		d.mu.Lock()
		var remainder string
		for id, pending := range d.s.Pending {
			p := d.s.Open[pending.Ticket.key()].Position
			if pending.strategyEntry() && p.StrategyID == pending.Signal.StrategyID &&
				p.EntryClientID == e.EntryClientID && p.EntryTS.Equal(e.EntryTS) && p.Symbol == e.Symbol &&
				pending.cancellableRemainder(p) {
				remainder = id
				break
			}
		}
		d.mu.Unlock()
		if remainder != "" {
			if err := d.cancelEntryRemainder(ctx, remainder); err != nil {
				return nil, 0, err
			}
		}
	}
	return d.exitPosition(ctx, e)
}

func (d *Desk) cancelEntryRemainder(ctx context.Context, id string) error {
	canceled, err := d.cancel(ctx, d.x.mode, id)
	if err != nil || canceled == nil || active(canceled.Status) {
		return errors.New("策略退出前无法取消剩余开仓委托，请核对")
	}
	return nil
}

func (d *Desk) exitPosition(ctx context.Context, e execution.ExitRequest) (*model.Order, float64, error) {
	if !valid(e.Fraction) || e.Fraction > 1 || e.EntryClientID == "" || e.EntryTS.IsZero() {
		return nil, 0, errors.New("平仓参数不完整")
	}
	d.mu.Lock()
	var h holding
	for _, v := range d.s.Open {
		if v.Position.EntryClientID == e.EntryClientID && v.Position.EntryTS.Equal(e.EntryTS) && v.Position.Symbol == e.Symbol {
			h = v
			break
		}
	}
	d.mu.Unlock()
	p := h.Position
	if p.EntryClientID == "" {
		return nil, 0, errors.New("原持仓已变化")
	}
	if e.ExpectedQty > 0 && e.ExpectedQty != p.Qty {
		return nil, 0, errors.New("持仓数量已变化，请刷新后重试")
	}
	qty := execution.RoundDown(p.Qty*e.Fraction, h.Info.Step)
	t := Ticket{Mode: d.x.mode, RequestID: requestID(), Action: "CLOSE", Side: p.Side, EntryID: p.EntryClientID, Universe: p.Universe, Symbol: p.Symbol, Type: "MARKET", Qty: qty, MarginMode: p.MarginMode, ExpectedQty: p.Qty}
	t.Portfolio = d.x.usesPM(p.Universe)
	o, err := d.submit(ctx, t, model.Signal{Reason: e.Reason, StrategyID: p.StrategyID, Metrics: e.Metrics}, e.ScaleOutStep, true, e.TriggerActivities(d.x.mode)...)
	if err != nil || o == nil {
		return o, 0, err
	}
	if o.FilledQty <= 0 || o.FilledQty < qty {
		return o, 0, errors.New("退出未完全成交，请核对剩余持仓")
	}
	return o, h.Info.pnl(o.FilledQty, p.EntryPrice, o.FilledPx, h.FX, p.Side == "SHORT") - h.Fee*o.FilledQty/p.Qty - h.Info.value(o.FilledQty, o.FilledPx, h.FX)*feeRate, nil
}
func (d *Desk) CloseAll(ctx context.Context, reason string) int {
	d.mu.Lock()
	d.haltEpoch++
	d.closingAll++
	d.s.Locks["emergency"] = reason
	_ = d.save()
	d.mu.Unlock()
	// Drain accepted submissions and reconciliation before sampling quantities.
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	// A Resume queued before this writer must not remove the halt
	// while accepted orders drain or a concurrent CloseAll is pending.
	defer func() {
		d.mu.Lock()
		d.closingAll--
		d.mu.Unlock()
	}()
	for _, o := range d.RiskSnapshot().Pending {
		_, _ = d.cancel(ctx, d.x.mode, o.ClientID)
	}
	n := 0
	for _, p := range d.Positions() {
		if _, _, err := d.exitPosition(ctx, execution.ExitRequest{Symbol: p.Symbol, EntryTS: p.EntryTS, EntryClientID: p.EntryClientID, Reason: reason, Fraction: 1}); err == nil {
			n++
		}
	}
	return n
}
