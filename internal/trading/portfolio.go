package trading

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"time"

	"binance-trader/internal/execution"
)

const portfolioHost = "papi.binance.com"

// PAPI replaces only the private UM, CM and cross-margin routes. Price feeds
// and spot, option and Convert orders retain their original destinations.
func (x *exchange) usesPM(u string) bool { return x.portfolio && (u == "margin" || futures(u)) }
func (d *Desk) PortfolioEnabled() bool   { return d.x.portfolio }
func (x *exchange) orderRoute(u string) (route, error) {
	if !x.usesPM(u) {
		return x.route(u)
	}
	part := map[string]string{"futures": "um", "coinm": "cm", "margin": "margin"}[u]
	prefix := "/papi/v1/" + part
	return route{portfolioHost, prefix, prefix + "/order"}, nil
}

type PortfolioRisk struct {
	Status      string    `json:"status"`
	Equity      float64   `json:"equity"`
	Available   float64   `json:"available"`
	Initial     float64   `json:"initial"`
	Maintenance float64   `json:"maintenance"`
	UniMMR      float64   `json:"uniMMR"`
	Estimated   bool      `json:"estimated"`
	AsOf        time.Time `json:"asOf"`
}

func (x *exchange) pmSnapshot() PortfolioRisk {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.pm
}

// Reserve unrealized losses against the common paper collateral pool. Do not
// let unclosed gains fund a new order. Return a signed value for fill checks
// because the current order's reservation is already included in r.Reserved.
func (d *Desk) paperCollateral(r execution.RiskSnapshot) float64 {
	free := r.Cash - r.Reserved
	for _, p := range r.Positions {
		if d.x.usesPM(p.Universe) {
			free += min(0, p.UnrealizedPnL)
		}
	}
	return free
}

func (d *Desk) portfolioRisk(r execution.RiskSnapshot) PortfolioRisk {
	if d.x.mode != Paper {
		return d.x.pmSnapshot()
	}
	// The simulator shares collateral across books. It does not synthesize
	// Binance's maintenance tiers, asset haircuts or liquidation threshold.
	pm := PortfolioRisk{Status: "PAPER", Equity: r.Equity, Estimated: true, AsOf: r.AsOf, Available: max(0, d.paperCollateral(r))}
	for _, h := range d.s.Open {
		if d.x.usesPM(h.Position.Universe) {
			pm.Initial += h.Margin
		}
	}
	for _, o := range d.s.Pending {
		if o.Ticket.Portfolio && o.Ticket.Action == "OPEN" {
			pm.Initial += o.Reserve
		}
	}
	return pm
}

// Some PAPI accounts return an empty totalAvailableBalance. Never treat an
// explicitly reported zero as missing. Bound the estimate by collateral equity.
func (x *exchange) readPM(ctx context.Context) (pm PortfolioRisk, err error) {
	pm.AsOf = time.Now()
	defer func() {
		if err != nil {
			pm.Status = "UNAVAILABLE"
		}
		x.mu.Lock()
		if !pm.AsOf.Before(x.pm.AsOf) {
			x.pm = pm
		}
		x.mu.Unlock()
	}()
	var raw struct {
		AccountStatus                                                   string
		AccountEquity, AccountInitialMargin, AccountMaintMargin, UniMMR json.Number
		TotalAvailableBalance, TotalMarginOpenLoss                      json.RawMessage
	}
	if err = x.get(ctx, "futures", "/papi/v1/account", nil, &raw); err != nil {
		return pm, err
	}
	invalid := errors.New("组合保证金风险数据无效")
	pm.Status = raw.AccountStatus
	if pm.Status == "" {
		return pm, invalid
	}
	for dest, v := range map[*float64]json.Number{&pm.Equity: raw.AccountEquity, &pm.Initial: raw.AccountInitialMargin, &pm.Maintenance: raw.AccountMaintMargin, &pm.UniMMR: raw.UniMMR} {
		n, e := v.Float64()
		if e != nil || math.IsInf(n, 0) || math.IsNaN(n) {
			return pm, invalid
		}
		*dest = n
	}
	if pm.Initial < 0 || pm.Maintenance < 0 {
		return pm, invalid
	}
	optional := func(raw json.RawMessage) (float64, bool, error) {
		if len(raw) == 0 || string(raw) == `""` || string(raw) == "null" {
			return 0, false, nil
		}
		var val json.Number
		if json.Unmarshal(raw, &val) != nil {
			return 0, false, invalid
		}
		n, e := val.Float64()
		return n, true, e
	}
	loss, _, e := optional(raw.TotalMarginOpenLoss)
	if e != nil {
		return pm, invalid
	}
	avail, has, e := optional(raw.TotalAvailableBalance)
	if e != nil {
		return pm, invalid
	}
	pm.Available = max(0, pm.Equity-pm.Initial-math.Abs(loss))
	if has {
		pm.Available = min(pm.Available, max(0, avail))
	}
	pm.Estimated = !has
	return pm, nil
}

func (x *exchange) inspectPM(ctx context.Context, t Ticket, i instrument, b book) (account, error) {
	a := account{leverage: 1}
	if t.Action == "OPEN" {
		pm, err := x.readPM(ctx)
		if err != nil {
			return a, err
		}
		if pm.Status != "NORMAL" || pm.Available <= 0 || pm.Maintenance > 0 && pm.UniMMR <= 1 {
			return a, errors.New("组合保证金状态异常或可用抵押不足")
		}
		a.collateral = pm.Available
		a.available = pm.Available
	}
	u := t.Universe
	if u == "margin" {
		if t.MarginMode != "cross" {
			return a, errors.New("组合保证金仅支持全仓")
		}
		var assets []struct {
			Asset                                                                        string
			CrossMarginFree, CrossMarginLocked, CrossMarginBorrowed, CrossMarginInterest json.Number
		}
		if err := x.get(ctx, u, "/papi/v1/balance", nil, &assets); err != nil {
			return a, err
		}
		if len(assets) == 0 {
			return a, errors.New("无法核实组合保证金资产")
		}
		rows := make([]balance, 0, len(assets))
		for _, v := range assets {
			rows = append(rows, balance{Asset: v.Asset, Free: v.CrossMarginFree, Locked: v.CrossMarginLocked,
				Borrowed: v.CrossMarginBorrowed, Interest: v.CrossMarginInterest})
		}
		return a.marginBalances(rows, t, i, b.fx)
	}
	rt, _ := x.orderRoute(u)
	var mode struct{ DualSidePosition *bool }
	if err := x.get(ctx, u, rt.prefix+"/positionSide/dual", nil, &mode); err != nil || mode.DualSidePosition == nil {
		return a, errors.New("组合保证金持仓模式未知")
	}
	a.hedge = *mode.DualSidePosition
	q := params(t.Symbol)
	if i.Inverse {
		q = url.Values{"pair": {i.pair()}}
	}
	var rows []struct {
		Symbol, PositionSide  string
		PositionAmt, Leverage json.Number
	}
	if err := x.get(ctx, u, rt.prefix+"/positionRisk", q, &rows); err != nil {
		return a, err
	}
	matched := false
	for _, v := range rows {
		if v.Symbol != t.Symbol || a.hedge && v.PositionSide != t.Side {
			continue
		}
		qty, e := v.PositionAmt.Float64()
		leverage, e2 := strconv.Atoi(v.Leverage.String())
		if e != nil || e2 != nil || leverage < 1 || matched || !a.hedge && v.PositionSide != "BOTH" {
			return a, errors.New("组合保证金持仓数据异常")
		}
		a.leverage = leverage
		a.position = qty
		matched = true
	}
	if !matched {
		return a, errors.New("组合保证金未返回目标合约风险记录")
	}
	if t.Action == "OPEN" && a.position != 0 {
		return a, errors.New("组合保证金已有同方向仓位")
	}
	return a, nil
}
