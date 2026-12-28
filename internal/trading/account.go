package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"

	"binance-trader/internal/model"
)

type balance struct {
	Asset                                                                                       string
	Free, Locked, Borrowed, Interest, Available, AvailableBalance, InitialMargin, MarginBalance json.Number
}
type account struct {
	collateral                                     float64
	available, inventory, freeBase, debt, position float64
	hedge                                          bool
	leverage                                       int
}

func (x *exchange) inspect(ctx context.Context, t Ticket, i instrument, b book) (account, error) {
	if x.usesPM(t.Universe) {
		return x.inspectPM(ctx, t, i, b)
	}
	a := account{leverage: 1}
	var assets []balance
	switch t.Universe {
	case "spot":
		var s struct {
			CanTrade bool
			Balances []balance
		}
		if err := x.get(ctx, "spot", "/api/v3/account", nil, &s); err != nil {
			return a, err
		}
		if !s.CanTrade {
			return a, errors.New("现货账户不可交易")
		}
		assets = s.Balances
	case "margin":
		if t.MarginMode == "isolated" {
			var s struct {
				Assets []struct {
					Symbol                string
					BaseAsset, QuoteAsset balance
					TradeEnabled          bool
					MarginLevel           json.Number
				}
			}
			if err := x.get(ctx, "margin", "/sapi/v1/margin/isolated/account", url.Values{"symbols": {t.Symbol}}, &s); err != nil {
				return a, err
			}
			if len(s.Assets) != 1 || s.Assets[0].Symbol != t.Symbol || !s.Assets[0].TradeEnabled {
				return a, errors.New("逐仓账户未开通或不可交易")
			}
			v := s.Assets[0]
			if v.BaseAsset.Asset != i.Base || v.QuoteAsset.Asset != i.Quote {
				return a, errors.New("逐仓账户币种不匹配")
			}
			assets = []balance{v.BaseAsset, v.QuoteAsset}
		} else {
			var s struct {
				TradeEnabled bool
				UserAssets   []balance
			}
			if err := x.get(ctx, "margin", "/sapi/v1/margin/account", nil, &s); err != nil {
				return a, err
			}
			if !s.TradeEnabled {
				return a, errors.New("全仓账户不可交易")
			}
			assets = s.UserAssets
		}
	case "options":
		var s struct{ Asset []balance }
		if err := x.get(ctx, "options", "/eapi/v1/marginAccount", nil, &s); err != nil {
			return a, err
		}
		for _, v := range s.Asset {
			if v.Asset == i.Quote {
				a.available = number(v.Available) * b.fx
			}
		}
		var ps []struct {
			Symbol, Side string
			Quantity     json.Number
		}
		if err := x.get(ctx, "options", "/eapi/v1/position", params(t.Symbol), &ps); err != nil || ps == nil {
			return a, errors.New("无法确认期权持仓")
		}
		for _, p := range ps {
			if p.Symbol == t.Symbol {
				q, err := p.Quantity.Float64()
				if err != nil {
					return a, errors.New("期权持仓数量异常")
				}
				if p.Side == "SHORT" {
					q = -math.Abs(q)
				}
				a.position = q
			}
		}
		return a, nil
	case "coinm", "futures":
		r, _ := x.route(t.Universe)
		var mode struct{ DualSidePosition *bool }
		if err := x.get(ctx, t.Universe, r.prefix+"/positionSide/dual", nil, &mode); err != nil || mode.DualSidePosition == nil {
			return a, errors.New("无法确认合约持仓模式")
		}
		a.hedge = *mode.DualSidePosition
		asset, path := i.Quote, "/fapi/v3/account"
		if i.Inverse {
			asset, path = i.Base, "/dapi/v1/account"
		}
		var s struct {
			CanTrade  *bool
			Assets    []balance
			Positions []struct {
				Symbol, PositionSide  string
				PositionAmt, Leverage json.Number
			}
		}
		if err := x.get(ctx, t.Universe, path, nil, &s); err != nil {
			return a, err
		}
		if s.CanTrade != nil && !*s.CanTrade || s.Positions == nil {
			return a, errors.New("合约账户不可用")
		}
		for _, v := range s.Assets {
			if v.Asset == asset {
				a.available = number(v.AvailableBalance) * b.fx
				if i.Inverse {
					a.available *= b.mid()
				}
				if t.Action == "OPEN" && number(v.InitialMargin) > 0 && number(v.InitialMargin) >= number(v.MarginBalance)*0.8 {
					return a, errors.New("合约初始保证金占比达到 80%")
				}
			}
		}
		for _, p := range s.Positions {
			if p.Symbol != t.Symbol || a.hedge && p.PositionSide != t.Side {
				continue
			}
			v, err := p.PositionAmt.Float64()
			if err != nil {
				return a, errors.New("合约持仓数量异常")
			}
			a.position = v
			if number(p.Leverage) > 0 {
				a.leverage = int(number(p.Leverage))
			}
		}
		if t.Universe == "futures" {
			var cfg []struct {
				Symbol   string
				Leverage json.Number
			}
			if err := x.get(ctx, "futures", "/fapi/v1/symbolConfig", params(t.Symbol), &cfg); err != nil {
				return a, err
			}
			if len(cfg) != 1 || cfg[0].Symbol != t.Symbol || number(cfg[0].Leverage) < 1 {
				return a, errors.New("无法核对当前杠杆倍数")
			}
			a.leverage = int(number(cfg[0].Leverage))
		}
		if t.Action == "OPEN" && a.position != 0 {
			return a, errors.New("交易所已有该方向仓位，请先核对")
		}
		return a, nil
	default:
		return a, errors.New("未知账户类型")
	}
	if t.Universe == "margin" {
		return a.marginBalances(assets, t, i, b.fx)
	}
	for _, v := range assets {
		if v.Asset == i.Quote {
			a.available = number(v.Free) * b.fx
		}
		if v.Asset == i.Base {
			a.freeBase = number(v.Free)
			a.inventory = number(v.Free) + number(v.Locked)
			a.debt = number(v.Borrowed) + number(v.Interest)
		}
	}
	return a, nil
}

// Borrowing can bypass the ordinary cash check. A missing asset or loan
// field must not be mistaken for proof that inventory and debt are zero.
func (a account) marginBalances(assets []balance, t Ticket, i instrument, fx float64) (account, error) {
	invalid := errors.New("杠杆账户余额或负债明细缺失或异常")
	var base, quote bool
	for _, v := range assets {
		if v.Asset != i.Base && v.Asset != i.Quote {
			continue
		}
		free, err := v.Free.Float64()
		if err != nil || free < 0 || math.IsInf(free, 0) || math.IsNaN(free) {
			return a, invalid
		}
		if v.Asset == i.Quote {
			if quote {
				return a, invalid
			}
			quote, a.available = true, free*fx
			continue
		}
		locked, e1 := v.Locked.Float64()
		borrowed, e2 := v.Borrowed.Float64()
		interest, e3 := v.Interest.Float64()
		total := free + locked + borrowed + interest
		if base || e1 != nil || e2 != nil || e3 != nil || locked < 0 || borrowed < 0 || interest < 0 || math.IsInf(total, 0) || math.IsNaN(total) {
			return a, invalid
		}
		base = true
		a.freeBase, a.inventory, a.debt = free, free+locked, borrowed+interest
	}
	if !base || !quote && (t.Action == "OPEN" || t.buy()) {
		return a, invalid
	}
	return a, nil
}

func (a account) matches(p holding) bool {
	pos := p.Position
	switch pos.Universe {
	case "spot", "margin":
		if pos.Side == "SHORT" {
			return a.debt >= pos.Qty-1e-12
		}
		return a.inventory >= pos.Qty-1e-12
	default:
		qty := pos.Qty
		if pos.Side == "SHORT" {
			qty = -qty
		}
		return a.hedge == p.Hedge && math.Abs(a.position-qty) < p.Info.Step*1e-6
	}
}
func (d *Desk) Leverage(ctx context.Context, mode, u, symbol string, n int) error {
	if mode != d.x.mode || !futures(u) || n < 1 || n > 125 || !symbolPattern.MatchString(symbol) || !d.permissions().Leverage {
		return errors.New("杠杆设置未授权或参数无效")
	}
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	d.mu.Lock()
	r := d.risk()
	d.mu.Unlock()
	if r.Halted || len(r.Pending)+len(r.Positions) > 0 {
		return errors.New("调整杠杆前须空仓且无未决订单")
	}
	if d.x.mode == Paper {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.s.Leverages == nil {
			d.s.Leverages = map[string]int{}
		}
		d.s.Leverages[u+"/"+symbol] = n
		return d.save()
	}
	i, err := d.x.instrument(ctx, u, symbol)
	if err != nil {
		return err
	}
	b, err := d.x.depth(ctx, u, symbol, i)
	if err != nil {
		return err
	}
	for _, side := range []string{"LONG", "SHORT"} {
		a, err := d.x.inspect(ctx, Ticket{Universe: u, Symbol: symbol, Side: side, Action: "OPEN"}, i, b)
		if err != nil {
			return err
		}
		if !a.hedge {
			break
		}
	}
	p := params(symbol)
	p.Set("leverage", strconv.Itoa(n))
	var res struct {
		Symbol   string
		Leverage int
	}
	rt, _ := d.x.orderRoute(u)
	if !d.permissions().Leverage {
		return errors.New("杠杆调整授权已关闭，未提交修改")
	}
	if err := d.x.call(ctx, u, "POST", rt.prefix+"/leverage", p, true, &res); err != nil || res.Symbol != symbol || res.Leverage != n {
		d.SetHalted(true, "杠杆修改结果未知，请在交易所核实")
		return errors.New("未确认杠杆变更，已暂停开仓")
	}
	d.RecordAudit(leverageEvent(symbol, n))
	return nil
}
func leverageEvent(symbol string, n int) model.AuditEvent {
	return model.AuditEvent{Kind: "LEVERAGE", Symbol: symbol, Reason: fmt.Sprintf("杠杆调整为 %d 倍", n)}
}

// Caller holds d.mu. Cross balances are shared between symbols, isolated
// balances are not. A held coin must not also finance a second order.
func (d *Desk) protectedAsset(t Ticket, asset, skipID string) float64 {
	same := func(u, mode, symbol string) bool {
		return t.Universe == u && t.MarginMode == mode && (mode != "isolated" || symbol == t.Symbol)
	}
	var qty float64
	if t.Universe == "spot" {
		qty += d.s.Assets[asset]
	}
	for _, h := range d.s.Open {
		p := h.Position
		if p.Side == "LONG" && h.Info.Base == asset && same(p.Universe, p.MarginMode, p.Symbol) {
			qty += p.Qty
		}
	}
	for _, v := range d.s.Dust {
		if v.Asset == asset && same(v.Universe, v.MarginMode, v.Symbol) {
			qty += v.Qty
		}
	}
	for id, o := range d.s.Pending {
		v := o.Ticket
		if id != skipID && v.buy() && o.Info.Quote == asset && same(v.Universe, v.MarginMode, v.Symbol) {
			qty += o.Reserve / o.FX
		}
	}
	if t.Universe == "spot" && asset == "USDT" {
		for _, q := range d.s.Quotes {
			if q.From == asset && (q.Status == "PROCESS" || q.Status == "UNKNOWN") {
				qty += q.Amount
			}
		}
	}
	return qty
}
