package strategyx

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"

	"binance-trader/internal/model"
)

// 每个标的独立推进信号，只有组合账户能确认成交、变更现金。
type portfolioAsset struct {
	gate        poolGate
	symbol      string
	state       *State
	ev          *Evaluator
	runs        []*marketRun
	summary     *Contribution
	fill        backtestFill
	pending     []Event
	base        int // 当前连续行情段的起点在组合时钟中的下标
	bar         *model.Candle
	mark, share float64
}

type portfolioBook struct {
	cs              *CompiledStrategy
	eng             *Engine
	result          *PortfolioResult
	assets          []*portfolioAsset
	data            *MarketData
	period          int64
	cash, fee, slip float64
	exposed         int
	warnings        Evaluator
}

// RunPortfolioBacktest 在统一的主周期时钟上按开盘成交、收盘判定的顺序回放。
// candles 只含可交易标的，opts.Market 另带预热段、参考标的和时间化的监控池成分。
func RunPortfolioBacktest(ctx context.Context, cs *CompiledStrategy, candles map[string][]model.Candle, opts BacktestOptions, portfolio PortfolioOptions) (*PortfolioResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	book, err := newPortfolioBook(cs, candles, opts, portfolio)
	if err != nil {
		return nil, err
	}
	r := book.result
	for i := range r.Bars {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t := r.StartTime + int64(i)*book.period
		book.open(i, t)
		book.close(i, t)
		if !formulaFinite(r.EquityCurve[i].Equity) || !formulaFinite(book.cash) {
			return nil, fmt.Errorf("组合金额超出有效范围，请检查价格、资金和仓位设置")
		}
	}
	book.finish()
	return r, nil
}

func newPortfolioBook(cs *CompiledStrategy, candles map[string][]model.Candle, opts BacktestOptions, p PortfolioOptions) (*portfolioBook, error) {
	if cs == nil || cs.Def == nil || IntervalMinutes(cs.Def.Timeframe) <= 0 {
		return nil, fmt.Errorf("组合策略或周期无效")
	}
	if opts.Capital < 0 || !formulaFinite(opts.Capital) || !formulaFinite(opts.FeeRate) || opts.FeeRate >= 1 ||
		(opts.FeeRate < 0 && opts.FeeRate != -1) || !formulaFinite(opts.SlippageBps) || opts.SlippageBps < 0 || opts.SlippageBps >= 10000 {
		return nil, fmt.Errorf("组合初始资金、手续费或滑点无效")
	}
	series := make(map[string][]model.Candle, len(candles))
	for raw, bars := range candles {
		sym := marketSymbol(raw)
		if _, exists := series[sym]; exists {
			return nil, fmt.Errorf("标的 %s 行情重复", sym)
		}
		series[sym] = bars
	}
	if len(p.Symbols) == 0 {
		p.Symbols = slices.Sorted(maps.Keys(series))
	}
	p, err := normalizePortfolio(p)
	if err != nil {
		return nil, err
	}
	tf := cs.Def.Timeframe
	period := int64(IntervalMinutes(tf)) * 60
	first, last := int64(math.MaxInt64), int64(-1)
	data := historicalMarket(opts.Market)
	for _, sym := range p.Symbols {
		bars := series[sym]
		key := SeriesKey{sym, tf}
		if _, ok := data.Series[key]; !ok {
			data.Series[key] = bars
		}
		for i, c := range bars {
			if c.TS < 0 || c.TS > 253402300799 || MarketClosedAt(c.TS, tf) != c.TS || i > 0 && bars[i-1].TS >= c.TS {
				return nil, fmt.Errorf("%s 主周期行情未按时间网格严格递增", sym)
			}
			if c.Open <= 0 || !formulaFinite(c.Open) || c.Close <= 0 || !formulaFinite(c.Close) || !formulaFinite(c.Low) || !formulaFinite(c.High) || c.FromTicks {
				return nil, fmt.Errorf("%s 存在无效或未确认的主周期行情", sym)
			}
			if c.TS < opts.StartTime || opts.EndTime > 0 && c.TS > opts.EndTime {
				continue
			}
			first, last = min(first, c.TS), max(last, c.TS)
		}
	}
	if last < first {
		return nil, fmt.Errorf("组合区间内没有主周期行情")
	}
	if opts.StartTime > 0 {
		first = opts.StartTime
	}
	if opts.EndTime > 0 {
		last = opts.EndTime
	}
	if first < 0 || last < first || last > 253402300799 || MarketClosedAt(first, tf) != first || MarketClosedAt(last, tf) != last ||
		(last-first)/period >= 15000 {
		return nil, fmt.Errorf("组合时间范围应对齐主周期且不超过 15000 根")
	}
	capital, fee, slip := backtestSettings(opts)
	r := &PortfolioResult{
		StrategyID: cs.Def.ID, Interval: tf, Portfolio: p, Symbols: p.Symbols,
		InitialCapital: capital, StartTime: first, EndTime: last, Bars: int((last-first)/period) + 1,
		Contributions: make([]Contribution, len(p.Symbols)), Trades: []PortfolioTrade{}, Allocations: []AllocationRecord{},
		MembershipMode: "fixed",
	}
	if data.History == nil {
		data.History, err = NewPoolHistory([]PoolSnapshot{{At: first, Symbols: p.Symbols}})
		if err != nil {
			return nil, err
		}
	} else {
		r.MembershipMode = "inline"
	}
	r.Membership, r.UnknownBars = data.History.Timeline(first+period, last+period, period)
	if r.UnknownBars == r.Bars {
		return nil, fmt.Errorf("整个组合区间缺少历史监控池成分")
	}
	book := &portfolioBook{cs: cs, eng: NewEngine(cs), result: r, data: data, period: period, cash: capital, fee: fee, slip: slip}
	if r.UnknownBars > 0 {
		book.warnings.warn(fmt.Sprintf("%d 根主周期缺少历史监控池成分，期间禁止开仓，已有仓位继续执行退出", r.UnknownBars))
	}
	for _, w := range cs.Warnings {
		book.warnings.warn(w)
	}
	for i, sym := range p.Symbols {
		bars := series[sym]
		for len(bars) > 0 && bars[0].TS < first {
			bars = bars[1:]
		}
		for len(bars) > 0 && bars[len(bars)-1].TS > last {
			bars = bars[:len(bars)-1]
		}
		r.Contributions[i].Symbol = sym
		book.assets = append(book.assets, &portfolioAsset{
			symbol: sym, state: NewState(sym), summary: &r.Contributions[i], runs: marketRuns(bars, tf),
		})
		if len(bars) == 0 {
			book.warnings.warn(sym + " 在组合区间内没有行情，未成交")
		}
	}
	return book, nil
}

// 每次断档后重新预热指标和观察期。持仓、已成交档位与按时间计算的冷却继续保留。
func (a *portfolioAsset) advance(b *portfolioBook, i int, t int64) {
	a.bar = nil
	for len(a.runs) > 0 {
		bars := a.runs[0].bars
		if t < bars[0].TS {
			return
		}
		if t > bars[len(bars)-1].TS {
			a.runs = a.runs[1:]
			continue
		}
		if t == bars[0].TS {
			a.collectWarnings(b)
			a.state.RestartWindow(i - a.base)
			a.base = i
			a.ev = NewEvaluator(bars, nil)
			a.ev.SetMarket(a.symbol, b.data)
		}
		a.bar = &bars[i-a.base]
		a.mark = a.bar.Open
		return
	}
}

func (a *portfolioAsset) collectWarnings(b *portfolioBook) {
	if a.ev != nil {
		for _, w := range a.ev.warnings {
			b.warnings.warn(a.symbol + " · " + w)
		}
	}
}

func (b *portfolioBook) value(ts int64) PortfolioPoint {
	p := PortfolioPoint{Time: ts, Cash: b.cash, Equity: b.cash}
	for _, a := range b.assets {
		if pos := a.state.Position; pos != nil {
			notional := pos.EntryPrice * a.fill.qty
			p.Positions++
			p.Invested += notional
			p.Equity += notional + a.fill.gross(pos, a.fill.qty, a.mark)
		}
	}
	return p
}

// 平仓收入在同一开盘批次可用，包括按剩余持仓比例减仓所释放的本金。
func (b *portfolioBook) sell(a *portfolioAsset, i int, t int64, e Event) {
	pos := a.state.Position
	if pos == nil {
		return
	}
	fraction := 1.
	if e.Kind == "scaleOut" {
		fraction = e.Fraction
		e.Reason = ReasonScaleOut
	}
	price := backtestPrice(a.bar.Open, b.slip, pos.Side == SideShort)
	if e.Reason == ReasonEndOfData {
		price = a.bar.Close
	}
	tr, released := a.fill.close(pos, i, t, price, fraction, b.fee, e.Reason, e.Detail)
	if tr.Qty == 0 {
		return
	}
	b.cash += released
	a.summary.TradeCount++
	a.summary.PnL += tr.PnL
	b.result.Trades = append(b.result.Trades, PortfolioTrade{Symbol: a.symbol, Trade: tr})
	fee := tr.Qty * price * b.fee
	b.result.TotalFees += fee
	a.summary.Fees += fee
	if a.fill.qty <= 0 {
		a.state.ConfirmExit()
		a.fill = backtestFill{}
	} else if e.Kind == "scaleOut" {
		pos.ConfirmScaleOut(e.ScaleOutIdx)
	}
}

func (b *portfolioBook) open(i int, t int64) {
	var entries []entryRequest
	type reversal struct {
		asset *portfolioAsset
		trade int
	}
	var reversals []reversal
	for _, a := range b.assets {
		a.advance(b, i, t)
		keep := a.pending[:0]
		for _, e := range a.pending {
			if e.Kind == "entry" {
				if a.bar == nil || e.Time+b.period != t {
					a.record(b, AllocationRecord{Time: t, Symbol: a.symbol, Side: e.Side, Reason: "缺少紧邻的下一根开盘价，取消开仓"})
					continue
				}
				priority := 0
				if k, ok := b.cs.EntryByIdx[e.RuleID]; ok {
					priority = b.cs.Entry[k].Rule.Priority
				}
				entries = append(entries, entryRequest{asset: a, event: e, priority: priority})
			} else if a.bar == nil {
				keep = append(keep, e)
				b.warnings.warn(a.symbol + " 缺少开盘价，退出顺延到下一次有效开盘")
			} else {
				before := len(b.result.Trades)
				b.sell(a, i, t, e)
				if e.Reason == ReasonReverse && len(b.result.Trades) > before {
					reversals = append(reversals, reversal{a, before})
				}
			}
		}
		a.pending = keep
	}
	if len(entries) > 0 {
		b.allocate(i, t, entries)
	}
	// 平仓与反向开仓独立撮合，后者可能缺价或未争取到资金和仓位。
	for _, rev := range reversals {
		if rev.asset.state.Position == nil {
			b.result.Trades[rev.trade].unfilledReverse()
		}
	}
}

func (b *portfolioBook) close(i int, t int64) {
	r := b.result
	row, _ := b.data.History.At(t + b.period)
	final := i == r.Bars-1
	exposed := false
	totalWeight := 0.
	for _, a := range b.assets {
		eligible := a.gate.restriction(a.state, row) == ""
		var quote *float64
		if min := b.cs.Def.Filters.MinQuoteVolume24h; eligible && min != nil && *min > 0 {
			quote = b.data.historicalQuote(SeriesKey{a.symbol, r.Interval}, t+b.period)
		}
		if eligible {
			restriction := b.cs.Def.EntryRestriction(a.symbol, quote)
			eligible = restriction == ""
			if !eligible {
				b.warnings.warn(restriction)
			}
		}
		a.share = 0
		if eligible {
			a.share = 1
			if r.Portfolio.Allocation == "weights" {
				a.share = r.Portfolio.Weights[a.symbol]
			}
			totalWeight += a.share
		}
		pos := a.state.Position
		if pos != nil {
			exposed = true
		}
		if a.bar == nil {
			if pos != nil {
				b.warnings.warn(a.symbol + " 持仓缺少行情，按最近已知收盘价估值")
				if final {
					r.OpenAtEnd = true
					r.UnclosedPositions++
					a.summary.Unrealized = a.fill.gross(pos, a.fill.qty, a.mark) - a.fill.openingFee*(a.fill.qty/a.fill.openedQty)
					a.summary.PnL += a.summary.Unrealized
				}
			} else if eligible {
				b.warnings.warn(a.symbol + " 主图缺少部分 K 线，缺失期间不生成信号")
			}
			continue
		}
		a.mark = a.bar.Close
		if !final {
			a.pending = b.eng.StepWithEligibility(a.state, a.ev, i-a.base, eligible)
		} else if pos != nil {
			r.OpenAtEnd = true
			b.sell(a, i, t, Event{Kind: "exit", Reason: ReasonEndOfData, Detail: endOfDataDetail(pos)})
		}
	}
	if exposed {
		b.exposed++
	}
	// 分母固定于发出信号的收盘，不能借用下一根是否有数据或未来上市的标的。
	if r.Portfolio.Allocation == "equal" && r.Portfolio.MaxPositions > 0 {
		totalWeight = float64(r.Portfolio.MaxPositions)
	}
	if totalWeight > 0 {
		for _, a := range b.assets {
			a.share /= totalWeight
		}
	}
	r.EquityCurve = append(r.EquityCurve, b.value(t))
}

func (b *portfolioBook) finish() {
	r := b.result
	points := make([]EquityPoint, len(r.EquityCurve))
	for i, p := range r.EquityCurve {
		points[i] = EquityPoint{Time: p.Time, Equity: p.Equity}
	}
	r.FinalEquity = points[len(points)-1].Equity
	r.Metrics = summarizeMetrics(len(r.Trades), func(i int) Trade { return r.Trades[i].Trade }, points, b.exposed, r.Bars, r.Interval)
	r.Metrics.TotalPnL = r.FinalEquity - r.InitialCapital
	r.Metrics.TotalReturnPct = pctOf(r.Metrics.TotalPnL, r.InitialCapital)
	for _, a := range b.assets {
		a.collectWarnings(b)
	}
	if r.UnclosedPositions > 0 {
		r.Warnings = append(r.Warnings, "期末部分持仓缺少末根行情，按最近收盘估值，未模拟卖出")
	}
	r.Warnings = append(r.Warnings, b.warnings.Warnings()...)
}
