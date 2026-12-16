package venue

import (
	"context"
	"errors"
	"math"
	"math/big"
	"net/url"
	"slices"
	"sync"
	"time"
)

type instrument struct {
	Symbol, BaseAsset, QuoteAsset, ContractType, MarginAsset, Status string
	IsMarginTradingAllowed                                           bool
	BaseAssetPrecision                                               *int
	OrderTypes, TimeInForce                                          []string
	Filters                                                          []struct {
		FilterType, MinPrice, MaxPrice, TickSize string
		StepSize, MinQty, MaxQty                 string
		Notional, MinNotional, MaxNotional       string
	}
}

type assetInfo struct {
	AssetName, UserMinBorrow, UserMinRepay string
	IsBorrowable                           bool
	DelistTime                             int64
}

type crossPair struct {
	Base, Quote, Symbol                        string
	IsBuyAllowed, IsSellAllowed, IsMarginTrade bool
	DelistTime                                 int64
}

type rules struct {
	step, minQty, maxQty, tick, minPrice, maxPrice, minNotional, maxNotional float64
}

type marketRules struct {
	perp, spot                     rules
	borrowMin, repayMin, repayStep float64
	lendingBlocked                 string
	taker                          *float64
	updated                        time.Time
}

// Execute independent read-only requests in parallel, then read their results
// only after all workers have exited. Keep the first error in declaration order.
func collect(reads ...func() error) error {
	var wg sync.WaitGroup
	errs := make([]error, len(reads))
	for i, read := range reads {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = read() }()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *binance) loadRules(ctx context.Context, symbol string) (marketRules, error) {
	if m, ok := b.markets[symbol]; ok && time.Since(m.updated) < time.Minute {
		return m, nil
	}
	var spot, perp struct{ Symbols []instrument }
	var pairs []crossPair
	var assets []assetInfo
	var fee struct{ Symbol, TakerCommissionRate string }
	asset := base(symbol)
	err := collect(
		func() error { return b.get(ctx, "/api/v3/exchangeInfo", url.Values{"symbol": {symbol}}, &spot) },
		func() error { return b.get(ctx, "/fapi/v1/exchangeInfo", nil, &perp) },
		func() error { return b.get(ctx, "/sapi/v1/margin/allPairs", url.Values{"symbol": {symbol}}, &pairs) },
		func() error { return b.get(ctx, "/sapi/v1/margin/allAssets", url.Values{"asset": {asset}}, &assets) },
		func() error {
			_ = b.get(ctx, "/fapi/v1/commissionRate", url.Values{"symbol": {symbol}}, &fee)
			return nil
		},
	)
	if err != nil {
		return marketRules{}, err
	}
	var m marketRules
	if len(spot.Symbols) != 1 || spot.Symbols[0].Symbol != symbol {
		return m, errMalformed
	}
	sp := spot.Symbols[0]
	if sp.BaseAsset != asset || sp.QuoteAsset != "USDT" || sp.Status != "TRADING" || !sp.IsMarginTradingAllowed ||
		!slices.Contains(sp.OrderTypes, "LIMIT") || sp.BaseAssetPrecision == nil || *sp.BaseAssetPrecision < 0 || *sp.BaseAssetPrecision > 18 {
		return m, errors.New("不支持此全仓交易对或现货资产精度未知")
	}
	if m.spot, err = readRules(sp); err != nil {
		return m, err
	}
	for _, p := range perp.Symbols {
		if p.Symbol != symbol {
			continue
		}
		if m.perp.step != 0 || p.BaseAsset != asset || p.QuoteAsset != "USDT" || p.MarginAsset != "USDT" ||
			p.ContractType != "PERPETUAL" || p.Status != "TRADING" || !slices.Contains(p.OrderTypes, "LIMIT") || !slices.Contains(p.TimeInForce, "IOC") {
			return m, errors.New("需同一基础币种及可交易 USDT 永续")
		}
		if m.perp, err = readRules(p); err != nil {
			return m, err
		}
	}
	if m.perp.step == 0 {
		return m, errors.New("合约规则缺失")
	}
	if len(pairs) != 1 || pairs[0].Symbol != symbol || pairs[0].Base != asset || pairs[0].Quote != "USDT" || !pairs[0].IsMarginTrade || !pairs[0].IsBuyAllowed {
		return m, errors.New("全仓回购权限或交易对无效")
	}
	if len(assets) != 1 || assets[0].AssetName != asset {
		return m, errors.New("借贷资产规则缺失")
	}
	a := assets[0]
	if m.repayMin, err = nonnegative(a.UserMinRepay); err != nil {
		return m, err
	}
	// Margin reports minima rather than a loan lot size. Origination must
	// also be a valid spot lot. Do not increase a repayment to cover dust.
	m.repayStep = math.Pow10(-min(*sp.BaseAssetPrecision, 8))
	if m.borrowMin, err = nonnegative(a.UserMinBorrow); err != nil || !a.IsBorrowable || !pairs[0].IsSellAllowed || pairs[0].DelistTime > 0 || a.DelistTime > 0 {
		m.lendingBlocked = "该币种不可借卖或已列入下架计划"
	}
	if f, e := nonnegative(fee.TakerCommissionRate); e == nil && fee.Symbol == symbol && f < 1 {
		m.taker = &f
	}
	m.updated = time.Now()
	b.markets[symbol] = m
	return m, nil
}

func readRules(s instrument) (rules, error) {
	var r rules
	for _, f := range s.Filters {
		var err error
		switch f.FilterType {
		case "PRICE_FILTER":
			if r.tick != 0 {
				return r, errMalformed
			}
			if r.tick, err = nonnegative(f.TickSize); err != nil {
				return r, err
			}
			if r.minPrice, err = nonnegative(f.MinPrice); err != nil {
				return r, err
			}
			if r.maxPrice, err = nonnegative(f.MaxPrice); err != nil {
				return r, err
			}
		case "LOT_SIZE":
			if r.step != 0 {
				return r, errMalformed
			}
			if r.step, err = nonnegative(f.StepSize); err != nil {
				return r, err
			}
			if r.minQty, err = nonnegative(f.MinQty); err != nil {
				return r, err
			}
			if r.maxQty, err = nonnegative(f.MaxQty); err != nil {
				return r, err
			}
		case "MIN_NOTIONAL", "NOTIONAL":
			raw := f.MinNotional
			if raw == "" {
				raw = f.Notional
			}
			value, e := nonnegative(raw)
			if e != nil {
				return r, e
			}
			r.minNotional = max(r.minNotional, value)
			if f.FilterType == "NOTIONAL" {
				if r.maxNotional, err = nonnegative(f.MaxNotional); err != nil {
					return r, err
				}
			}
		}
	}
	if !positive(r.step) || !positive(r.tick) || !positive(r.minNotional) || !positive(r.minQty) || r.maxQty < r.minQty ||
		r.maxPrice > 0 && r.maxPrice < r.minPrice || r.maxNotional > 0 && r.maxNotional < r.minNotional {
		return r, errors.New("交易所价格、数量或名义额规则不完整")
	}
	return r, nil
}

func multiple(v, step float64) bool {
	if !positive(v) || !positive(step) {
		return false
	}
	a, _ := new(big.Rat).SetString(num(v))
	d, _ := new(big.Rat).SetString(num(step))
	return a.Quo(a, d).IsInt()
}
func (r rules) allowed(qty, limit float64, reduce bool) bool {
	n := qty * limit
	return multiple(qty, r.step) && multiple(limit, r.tick) && positive(n) && qty >= r.minQty && qty <= r.maxQty &&
		limit >= r.minPrice && (r.maxPrice == 0 || limit <= r.maxPrice) && (reduce || n >= r.minNotional) && (r.maxNotional == 0 || n <= r.maxNotional)
}
