package venue

import (
	"context"
	"errors"
	"math"
	"net/url"
	"time"
)

type top struct {
	Symbol, BidPrice, AskPrice, BidQty, AskQty string
	Time                                       int64
}

func (t top) read(symbol string, perpetual bool) (bid, ask, bq, aq float64, err error) {
	if t.Symbol != symbol || perpetual && !signedFresh(t.Time) {
		err = errors.New("交易对错配或合约盘口已过期")
		return
	}
	if bid, err = nonnegative(t.BidPrice); err != nil {
		return
	}
	if ask, err = nonnegative(t.AskPrice); err != nil {
		return
	}
	if bq, err = nonnegative(t.BidQty); err != nil {
		return
	}
	if aq, err = nonnegative(t.AskQty); err != nil {
		return
	}
	if bid == 0 || ask <= bid || bq == 0 || aq == 0 {
		err = errors.New("盘口空缺或倒挂")
	}
	return
}

type marginAccount struct {
	Created, TradeEnabled, BorrowEnabled                              bool
	AccountType, TotalNetAssetOfBtc, TotalLiabilityOfBtc, MarginLevel string
	UserAssets                                                        []struct{ Asset, Free, Borrowed, Interest string }
}

func (a marginAccount) read(s *Snapshot, btcBid, btcAsk float64) error {
	if !a.Created || !a.TradeEnabled || a.AccountType != "MARGIN_1" || a.UserAssets == nil {
		return errors.New("需要可交易的经典全仓账户")
	}
	net, err := parse(a.TotalNetAssetOfBtc)
	if err != nil {
		return err
	}
	s.MarginEquity = net * btcBid
	if net < 0 {
		s.MarginEquity = net * btcAsk
	}
	if !finite(s.MarginEquity) {
		return errMalformed
	}
	liability, err := nonnegative(a.TotalLiabilityOfBtc)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, u := range a.UserAssets {
		if u.Asset == "" || seen[u.Asset] {
			return errMalformed
		}
		seen[u.Asset] = true
		free, err := nonnegative(u.Free)
		if err != nil {
			return err
		}
		principal, err := nonnegative(u.Borrowed)
		if err != nil {
			return err
		}
		interest, err := nonnegative(u.Interest)
		if err != nil {
			return err
		}
		debt := principal + interest
		if !finite(debt) {
			return errMalformed
		}
		if u.Asset == base(s.Symbol) {
			s.FreeBase = free
			s.DebtPrincipal = principal
			// Sum decimal balances before converting to the shared float
			// representation so a repayment does not lose its final 1e-8.
			s.Debt = decimalSum(principal, interest)
		} else if debt != 0 {
			s.OtherDebts[u.Asset] = debt
		}
		if u.Asset == "USDT" {
			s.AvailableMargin = free
		}
	}
	if !seen["USDT"] {
		return errors.New("全仓可用 USDT 未知")
	}
	hasDebt := s.Debt > 0 || len(s.OtherDebts) > 0
	if !hasDebt && liability > 0 {
		return errors.New("全仓负债明细不完整")
	}
	if hasDebt {
		if s.MarginLevel, err = nonnegative(a.MarginLevel); err != nil || s.MarginLevel == 0 {
			return errors.New("全仓风险率未知")
		}
	}
	if !a.BorrowEnabled {
		s.BorrowIssue = "账户借贷权限不可用"
	}
	return nil
}

type exposure struct {
	Symbol, PositionSide, PositionAmt, LiquidationPrice string
}

type perpAccount struct {
	AvailableBalance, TotalMarginBalance string
	Positions                            []exposure
}

func (a perpAccount) read(s *Snapshot, positions []exposure) error {
	if positions == nil || a.Positions == nil {
		return errMalformed
	}
	var err error
	// Negative available balance is possible in drawdown. Exits may still
	// reduce risk. The opening guard requires a strictly positive balance.
	if s.AvailablePerp, err = parse(a.AvailableBalance); err != nil {
		return err
	}
	if s.PerpEquity, err = parse(a.TotalMarginBalance); err != nil {
		return err
	}
	reported := map[string]float64{}
	for _, p := range a.Positions {
		if p.Symbol == "" || p.PositionSide != "BOTH" {
			return errMalformed
		}
		if _, dup := reported[p.Symbol]; dup {
			return errMalformed
		}
		q, e := parse(p.PositionAmt)
		if e != nil {
			return e
		}
		reported[p.Symbol] = q
	}
	seen := map[string]bool{}
	for _, p := range positions {
		if p.Symbol == "" || p.PositionSide != "BOTH" || seen[p.Symbol] {
			return errMalformed
		}
		seen[p.Symbol] = true
		qty, e := parse(p.PositionAmt)
		if e != nil {
			return e
		}
		if reported[p.Symbol] != qty {
			return errors.New("合约持仓与账户数量不同步")
		}
		delete(reported, p.Symbol)
		if qty == 0 {
			continue
		}
		if p.Symbol == s.Symbol {
			s.PerpQty = qty
			if s.LiquidationPrice, err = nonnegative(p.LiquidationPrice); err != nil {
				return err
			}
		} else {
			s.OtherPositions[p.Symbol] = qty
		}
	}
	for _, q := range reported {
		if q != 0 {
			return errors.New("合约持仓快照缺行")
		}
	}
	return nil
}

type openOrder struct{ Symbol string }

func countOpen(s *Snapshot, orders []openOrder, perp bool) error {
	if orders == nil {
		return errMalformed
	}
	for _, o := range orders {
		if o.Symbol == "" {
			return errMalformed
		}
		if o.Symbol != s.Symbol {
			s.OtherOrderCount++
		} else if perp {
			s.PerpOpenOrders++
		} else {
			s.MarginOpenOrders++
		}
	}
	return nil
}

func (b *binance) lending(ctx context.Context, asset string, s *Snapshot) {
	if s.BorrowIssue != "" || s.PerpQty != 0 || s.Debt != 0 || s.AvailablePerp <= 0 || s.AvailableMargin <= 0 {
		return
	}
	var limit struct{ Amount string }
	var rate []struct{ Asset, NextHourlyInterestRate string }
	err := collect(
		func() error { return b.get(ctx, "/sapi/v1/margin/maxBorrowable", url.Values{"asset": {asset}}, &limit) },
		func() error {
			return b.get(ctx, "/sapi/v1/margin/next-hourly-interest-rate", url.Values{"assets": {asset}, "isIsolated": {"FALSE"}}, &rate)
		},
	)
	if err != nil || len(rate) != 1 || rate[0].Asset != asset {
		s.BorrowIssue = "未确认可借额度或下一小时利率"
		return
	}
	r, e := nonnegative(rate[0].NextHourlyInterestRate)
	if e != nil || r >= 1 {
		s.BorrowIssue = "借币利率异常"
		return
	}
	s.NextHourlyRate = &r
	limitQty, e := nonnegative(limit.Amount)
	if e != nil || limitQty == 0 {
		s.BorrowIssue = "无可用借币额度"
		return
	}
	s.Borrowable = limitQty
}

// A short read-only sweep can share global account calls across *different*
// symbols. Any submit, lookup, missing data or repeat of a symbol invalidates
// it. The original time always counts against the preflight's freshness.
type accountReads struct {
	started                              time.Time
	seen                                 map[string]bool
	margin                               marginAccount
	perp                                 perpAccount
	positions                            []exposure
	mode                                 struct{ DualSidePosition *bool }
	collateral                           struct{ MultiAssetsMargin *bool }
	perpOrders, algoOrders, marginOrders []openOrder
}

func (b *binance) accounts(ctx context.Context, symbol string) (*accountReads, error) {
	if c := b.batch; c != nil && !c.seen[symbol] && time.Since(c.started) < 500*time.Millisecond {
		return c, nil
	}
	c := &accountReads{started: time.Now(), seen: map[string]bool{}}
	err := collect(
		func() error { return b.get(ctx, "/sapi/v1/margin/account", nil, &c.margin) },
		func() error { return b.get(ctx, "/fapi/v3/account", nil, &c.perp) },
		func() error { return b.get(ctx, "/fapi/v3/positionRisk", nil, &c.positions) },
		func() error { return b.get(ctx, "/fapi/v1/positionSide/dual", nil, &c.mode) },
		func() error { return b.get(ctx, "/fapi/v1/multiAssetsMargin", nil, &c.collateral) },
		func() error { return b.get(ctx, "/fapi/v1/openOrders", nil, &c.perpOrders) },
		func() error { return b.get(ctx, "/fapi/v1/openAlgoOrders", nil, &c.algoOrders) },
		func() error { return b.get(ctx, "/sapi/v1/margin/openOrders", nil, &c.marginOrders) },
	)
	if err != nil {
		return nil, err
	}
	if c.mode.DualSidePosition == nil || *c.mode.DualSidePosition || c.collateral.MultiAssetsMargin == nil || *c.collateral.MultiAssetsMargin {
		return nil, errors.New("需核实合约为单向、单资产模式")
	}
	return c, nil
}

func (b *binance) Inspect(ctx context.Context, symbol string) (Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.check = preflight{}
	defer func() {
		if b.check.snap.Symbol == "" {
			b.batch = nil
		}
	}()
	if !validSymbol(symbol) {
		return Snapshot{}, errors.New("仅支持同名 USDT 期现配对")
	}
	m, err := b.loadRules(ctx, symbol)
	if err != nil {
		return Snapshot{}, err
	}
	s := Snapshot{Symbol: symbol, PerpMin: m.perp.minNotional, SpotMin: m.spot.minNotional,
		PerpMinQty: m.perp.minQty, SpotMinQty: m.spot.minQty, PerpMaxQty: m.perp.maxQty, SpotMaxQty: m.spot.maxQty,
		PerpTick: m.perp.tick, SpotTick: m.spot.tick, PerpStep: m.perp.step, SpotStep: m.spot.step,
		BorrowStep: math.Max(m.spot.step, m.repayStep), RepayStep: m.repayStep, BorrowMin: m.borrowMin, RepayMin: m.repayMin,
		BorrowIssue: m.lendingBlocked, OtherDebts: map[string]float64{}, OtherPositions: map[string]float64{}}
	if m.taker != nil {
		fee := *m.taker
		s.PerpTakerRate = &fee
	}
	var account *accountReads
	var spot, perp, btc top
	started := time.Now()
	// Capture debt, balances and both normal and conditional open orders
	// before offering a one-use permission to submit.
	err = collect(
		func() error { var e error; account, e = b.accounts(ctx, symbol); return e },
		func() error { return b.get(ctx, "/api/v3/ticker/bookTicker", url.Values{"symbol": {symbol}}, &spot) },
		func() error { return b.get(ctx, "/fapi/v1/ticker/bookTicker", url.Values{"symbol": {symbol}}, &perp) },
		func() error {
			if symbol == "BTCUSDT" {
				return nil
			}
			return b.get(ctx, "/api/v3/ticker/bookTicker", url.Values{"symbol": {"BTCUSDT"}}, &btc)
		},
	)
	if err != nil {
		return Snapshot{}, err
	}
	if account.started.Before(started) {
		started = account.started
	}
	if symbol == "BTCUSDT" {
		btc = spot
	}
	btcBid, btcAsk, _, _, err := btc.read("BTCUSDT", false)
	if err != nil {
		return Snapshot{}, err
	}
	if s.SpotBid, s.SpotAsk, s.SpotBidQty, s.SpotAskQty, err = spot.read(symbol, false); err != nil {
		return Snapshot{}, err
	}
	if s.PerpBid, s.PerpAsk, s.PerpBidQty, s.PerpAskQty, err = perp.read(symbol, true); err != nil {
		return Snapshot{}, err
	}
	if err = account.margin.read(&s, btcBid, btcAsk); err != nil {
		return Snapshot{}, err
	}
	if err = account.perp.read(&s, account.positions); err != nil {
		return Snapshot{}, err
	}
	if err = countOpen(&s, account.perpOrders, true); err != nil {
		return Snapshot{}, err
	}
	if err = countOpen(&s, account.algoOrders, true); err != nil {
		return Snapshot{}, err
	}
	if err = countOpen(&s, account.marginOrders, false); err != nil {
		return Snapshot{}, err
	}
	b.lending(ctx, base(symbol), &s)
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	if time.Since(started) > freshFor || !signedFresh(perp.Time) {
		return Snapshot{}, errors.New("配对账户或盘口快照过期")
	}
	s.TimeMS = min(started.UnixMilli(), perp.Time)
	account.seen[symbol] = true
	b.batch = account
	b.check = preflight{snap: s, checked: started, rules: m}
	return s, nil
}
