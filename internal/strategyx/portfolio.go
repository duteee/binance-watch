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
	eng         *Engine
	strategy    int
	gate        poolGate
	lastPoolAt  int64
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
	// Intrabar signals can wait until the next primary open. Retain their
	// decision-time share even if a different member joins before then.
	eventShare bool
	entryTick  bool
}

type portfolioBook struct {
	chart            *replayChart
	replay           *replayClock
	fillMS           int64
	strategies       []*CompiledStrategy
	liquidity        *replayLiquidity
	margin           *ReplayMargin
	funding          []FundingSettlement
	result           *PortfolioResult
	assets           []*portfolioAsset
	data             *MarketData
	signalData       *MarketData
	period           int64
	cash, fee, slip  float64
	exposed          int
	exposedThisBar   bool
	observedDrawdown drawdown
	risk             riskBudgetReport
	slowFills        int
	warnings         Evaluator
}

// RunPortfolioBacktest 在统一的主周期时钟上按开盘成交、收盘判定的顺序回放。
// candles 只含可交易标的，opts.Market 另带预热段、参考标的和时间化的监控池成分。
func RunPortfolioBacktest(ctx context.Context, cs *CompiledStrategy, candles map[string][]model.Candle, opts BacktestOptions, portfolio PortfolioOptions) (*PortfolioResult, error) {
	return runPortfolio(ctx, cs, candles, opts, portfolio, nil)
}

func runPortfolio(ctx context.Context, cs *CompiledStrategy, candles map[string][]model.Candle, opts BacktestOptions, portfolio PortfolioOptions, chart *replayChart) (*PortfolioResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	book, err := newPortfolioBook(cs, candles, opts, portfolio)
	if err != nil {
		return nil, err
	}
	book.chart = chart
	if book.usesEvents() || opts.EventReplay != nil || opts.Execution != nil {
		if err := book.prepareClock(opts.EventReplay); err != nil {
			return nil, err
		}
		book.observedDrawdown.observe(book.cash)
	}
	r := book.result
	for i := range r.Bars {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t := r.StartTime + int64(i)*book.period
		book.exposedThisBar = false
		book.open(i, t)
		if book.replay != nil {
			book.observeRisk(book.value(t))
			if err := book.intrabar(ctx, i, t); err != nil {
				return nil, err
			}
		}
		book.close(i, t)
		if !formulaFinite(r.EquityCurve[i].Equity) || !formulaFinite(book.cash) || !formulaFinite(book.observedDrawdown.maxPct) {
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
	if err := ValidateReplayStrategies(cs, opts.AdditionalStrategies, opts.EventReplay, opts.Execution); err != nil {
		return nil, err
	}
	strategies := append([]*CompiledStrategy{cs}, opts.AdditionalStrategies...)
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
		Contributions: make([]Contribution, 0, len(p.Symbols)*len(strategies)), Trades: []PortfolioTrade{}, Allocations: []AllocationRecord{},
		MembershipMode: "fixed",
	}
	book := &portfolioBook{strategies: strategies, result: r, data: data, period: period, cash: capital, fee: fee, slip: slip}
	if err := book.configureExecution(opts.Execution); err != nil {
		return nil, err
	}
	signalData := data
	if data.History == nil {
		// 未指定历史成分的单标的事件回测沿用普通回测的比较组。合成的
		// 固定交易名单仅控制开仓，不能覆盖排名的监控池、显式作用域或仅跟踪名单。
		if (cs.Def.UsesEvents() || opts.Execution != nil) && len(strategies) == 1 && len(p.Symbols) == 1 && opts.Market != nil && len(cs.Def.Rankings) > 0 {
			signalData = &MarketData{Series: data.Series, Universe: data.Universe, Excluded: data.Excluded}
		}
		data.History, err = NewPoolHistory([]PoolSnapshot{{At: first, Symbols: p.Symbols}})
		if err != nil {
			return nil, err
		}
	} else {
		r.MembershipMode = "inline"
	}
	r.Membership, r.UnknownBars = data.History.Timeline(first+period, last+period, period)
	if book.usesEvents() {
		r.Membership = data.History.EventWindow(first, last+period).Snapshots()
	}
	if r.UnknownBars == r.Bars && (!book.usesEvents() || !data.History.HasKnown(first, last+period)) {
		return nil, fmt.Errorf("整个组合区间缺少历史监控池成分")
	}
	book.signalData = signalData
	if slices.ContainsFunc(strategies, func(c *CompiledStrategy) bool {
		return c.Def.Position.Sizing.Mode == "riskPct" && !usesSizingCap(c.Def)
	}) && p.Allocation != "strategy" {
		book.warnings.warn("当前分配方式覆盖策略的以损定仓，止损仍按策略判定。要按风险预算定仓，请选择按策略分配")
	}
	if book.usesEvents() && slices.ContainsFunc(r.Membership, func(row PoolSnapshot) bool { return row.Unknown }) {
		book.warnings.warn(fmt.Sprintf("回放区间存在历史监控池成分缺口，其中 %d 次主周期收盘成分未知。仅缺失时段禁止开仓，已有仓位继续执行退出", r.UnknownBars))
	} else if r.UnknownBars > 0 {
		book.warnings.warn(fmt.Sprintf("%d 根主周期缺少历史监控池成分，期间禁止开仓，已有仓位继续执行退出", r.UnknownBars))
	}
	engines := make([]*Engine, len(strategies))
	for i, c := range strategies {
		engines[i] = NewEngine(c)
		if len(strategies) > 1 {
			r.StrategyIDs = append(r.StrategyIDs, c.Def.ID)
		}
		for _, w := range c.Warnings {
			book.warnings.warn(w)
		}
	}
	for _, sym := range p.Symbols {
		bars := replayBars(series[sym], first, last)
		runs := marketRuns(bars, tf)
		for j, eng := range engines {
			summary := Contribution{Symbol: sym}
			if len(strategies) > 1 {
				summary.StrategyID = eng.cs.Def.ID
			}
			r.Contributions = append(r.Contributions, summary)
			state := NewState(sym)
			state.trace = &r.ExecutionReport
			book.assets = append(book.assets, &portfolioAsset{
				eng: eng, strategy: j, symbol: sym, state: state, summary: &r.Contributions[len(r.Contributions)-1], runs: runs, lastPoolAt: -1,
			})
		}
		if len(bars) == 0 {
			book.warnings.warn(sym + " 在组合区间内没有行情，未成交")
		}
	}
	return book, nil
}

func (b *portfolioBook) usesEvents() bool {
	return slices.ContainsFunc(b.strategies, func(cs *CompiledStrategy) bool { return cs.Def.UsesEvents() })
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
			a.ev.SetMarket(a.symbol, b.signalData)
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
			posted := b.posted(a)
			p.Positions++
			p.Invested += posted
			p.Equity += posted + a.fill.gross(pos, a.fill.qty, a.mark)
		}
	}
	return p
}

// Track only observed prices. Preserve a regular close-to-close return
// series for Sharpe and count each exposed primary bar at most once.
func (b *portfolioBook) observeRisk(p PortfolioPoint) {
	b.exposedThisBar = b.exposedThisBar || p.Positions > 0
	b.observedDrawdown.observe(p.Equity)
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
	ms := max(t*1000, b.fillMS)
	feeRate := b.fee
	var price float64
	switch e.Reason {
	case ReasonEndOfData:
		price = a.bar.Close
	case ReasonLiquidation:
		price, ms = e.Price, e.TimeMS
		feeRate += b.margin.LiquidationFeePct / 100
	default:
		f := b.matchPrice(a, ms, pos.Side == SideShort, 0, a.fill.qty*fraction, true)
		b.countLiquidity(f)
		if f.qty <= 0 {
			if e.Kind == "scaleOut" {
				delete(pos.ScaleOutDone, e.ScaleOutIdx)
			}
			return
		}
		price = f.price
		if f.reason != "" {
			fraction = min(fraction, f.qty/a.fill.qty)
		}
	}
	tr, released := a.fill.close(pos, i, t, price, fraction, feeRate, e.Reason, e.Detail)
	tr.StrategyID = a.summary.StrategyID
	released = b.released(a, &tr, released)
	if b.replay != nil {
		tr.EntryTimeMS = max(pos.EntryTimeMS, pos.EntryTime*1000)
		tr.EntrySignalTimeMS = a.fill.signalMS
		tr.ExitSignalTimeMS = e.TimeMS
		tr.ExitTimeMS = ms
		if e.Reason == ReasonEndOfData {
			tr.ExitTimeMS = (t + b.period) * 1000
			tr.ExitTime = t + b.period
		}
	}
	if tr.Qty == 0 {
		return
	}
	b.risk.observe(a.fill)
	b.cash += released
	a.summary.TradeCount++
	a.summary.PnL += tr.PnL
	b.result.Trades = append(b.result.Trades, PortfolioTrade{Symbol: a.symbol, Trade: tr})
	if b.chart != nil && a.bar != nil {
		e.Side = pos.Side
		b.chart.fill(a, e, price, tr.PnLPct)
	}
	fee := tr.Qty * price * feeRate
	b.result.TotalFees += fee
	a.summary.Fees += fee
	if a.fill.qty <= 0 {
		if e.Reason == ReasonEndOfData {
			a.state.ConfirmExit()
		} else {
			a.state.confirmReplayExit(ms)
		}
		a.fill = backtestFill{}
	} else {
		pos.Reduced = true
		if e.Kind == "scaleOut" {
			pos.ConfirmScaleOut(e.ScaleOutIdx)
		}
	}
}

func (b *portfolioBook) open(i int, t int64) {
	for _, a := range b.assets {
		a.advance(b, i, t)
	}
	b.settleFunding(i, t*1000)
	b.checkMargins(i, t*1000)
	b.liquidity.begin(t*1000, b.assets, nil)
	b.matchPending(i, t, b.assets)
	b.checkMargins(i, t*1000)
}

// 同一时刻的标的共用撮合批次。无论来自逐笔行情还是主周期开盘，
// 先平仓释放资金，再按同一份权益、优先级和仓位上限分配。
func (b *portfolioBook) matchPending(i int, t int64, assets []*portfolioAsset) {
	var entries []entryRequest
	type reversal struct {
		asset *portfolioAsset
		trade int
	}
	var reversals []reversal
	for _, a := range assets {
		keep := a.pending[:0]
		for _, e := range a.pending {
			if e.Kind == "entry" || e.Kind == "add" {
				if e.undo != nil && a.state.Position != nil {
					a.state.RollbackReverse(e)
					a.record(b, AllocationRecord{Time: t, Symbol: a.symbol, Side: e.Side, Reason: "反手退出尚未完成，已有持仓"})
					continue
				}
				if e.TimeMS > 0 {
					if !b.data.History.containsThrough(a.symbol, e.TimeMS/1000, t) {
						a.record(b, AllocationRecord{Time: t, Symbol: a.symbol, Side: e.Side, Reason: "成交前已移出监控池"})
						continue
					}
				}
				ready := e.Time+b.period == t
				if e.TimeMS > 0 {
					ready = e.TimeMS >= (t-b.period)*1000 && e.TimeMS <= max(t*1000, b.fillMS)
				}
				if a.bar == nil || !ready {
					a.record(b, AllocationRecord{Time: t, Symbol: a.symbol, Side: e.Side, Reason: "缺少紧邻的下一根开盘价，取消开仓"})
					continue
				}
				priority := 0
				if k, ok := a.eng.cs.EntryByIdx[e.RuleID]; ok {
					priority = a.eng.cs.Entry[k].Rule.Priority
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
		a.eventShare = false
	}
	if len(entries) > 0 {
		b.allocate(i, t, entries)
	}
	// 平仓与反向开仓独立撮合，后者可能缺价或未争取到资金和仓位。
	for _, rev := range reversals {
		if rev.asset.state.Position == nil || rev.asset.state.Position.Side == b.result.Trades[rev.trade].Side {
			b.result.Trades[rev.trade].unfilledReverse()
		}
	}
}

// 两次观察之间也可能先移出又重新加入。不能因期间恰好没有成交事件，
// 就把入池前的激活、确认或价格边沿带入新的资格区间。
func (a *portfolioAsset) poolEligible(b *portfolioBook, at int64) bool {
	row, _ := b.data.History.At(at)
	return a.applyMembership(b, row, at)
}

func (a *portfolioAsset) applyMembership(b *portfolioBook, row PoolSnapshot, at int64) bool {
	if b.replay == nil {
		return a.gate.restriction(a.state, row) == ""
	}
	rejoining := a.gate.outside
	prev := a.lastPoolAt
	a.lastPoolAt = at
	if a.gate.restriction(a.state, row) != "" {
		return false
	}
	if rejoining || prev >= 0 && row.At > prev && !b.data.History.containsThrough(a.symbol, prev, at) {
		a.state.RestartEntryObservation()
	}
	return true
}

// Only inspect a peer's data at the signal time. Evaluating a portfolio
// weight must not advance that peer's membership or confirmation state.
func (b *portfolioBook) entryWeight(a *portfolioAsset, at int64) (float64, string) {
	symbol := a.symbol
	var quote *float64
	tf := b.result.Interval
	if min := a.eng.cs.Def.Filters.MinQuoteVolume24h; min != nil && *min > 0 {
		quote = b.data.historicalQuote(SeriesKey{symbol, tf}, MarketClosedAt(at, tf))
	}
	if restriction := a.eng.cs.Def.EntryRestriction(symbol, quote); restriction != "" {
		return 0, restriction
	}
	if p := b.result.Portfolio; p.Allocation == "weights" {
		return p.Weights[symbol], ""
	}
	return 1, ""
}

func (p PortfolioOptions) weightDivisor(total float64) float64 {
	if p.Allocation == "equal" && p.MaxPositions > 0 {
		return float64(p.MaxPositions)
	}
	return total
}

// Assets are grouped by symbol. Multiple strategies eligible for the same
// symbol compete for its one share, without multiplying its portfolio weight.
type symbolWeights struct {
	last  string
	total float64
}

func (s *symbolWeights) include(symbol string, weight float64) {
	if weight > 0 && s.last != symbol {
		s.total += weight
		s.last = symbol
	}
}

func (b *portfolioBook) close(i int, t int64) {
	r := b.result
	row, _ := b.data.History.At(t + b.period)
	final := i == r.Bars-1
	exposed := false
	var weights symbolWeights
	for _, a := range b.assets {
		if a.bar != nil {
			a.mark = a.bar.Close
		}
	}
	b.checkMargins(i, (t+b.period)*1000)
	for _, a := range b.assets {
		eligible := a.applyMembership(b, row, t+b.period)
		weight := 0.
		if eligible {
			var restriction string
			weight, restriction = b.entryWeight(a, t+b.period)
			eligible = restriction == ""
			if !eligible {
				b.warnings.warn(restriction)
			}
			weights.include(a.symbol, weight)
		}
		if !a.eventShare {
			a.share = weight
		}
		pos := a.state.Position
		if pos != nil {
			exposed = true
		}
		if a.bar == nil {
			if pos != nil {
				b.warnings.warn(a.symbol + " 持仓缺少行情，按最近已知收盘价估值")
				if final {
					b.markUnclosed(a)
				}
			} else if eligible {
				b.warnings.warn(a.symbol + " 主图缺少部分 K 线，缺失期间不生成信号")
			}
			continue
		}
		// 空仓时末根的激活、切换也要记录。已有持仓仍走期末估值。
		if !final || pos == nil && a.eng.cs.Def.UsesMemory() {
			closes, complete := b.closeInputs(a, t+b.period)
			eligible = eligible && complete
			if len(a.pending) == 0 {
				a.pending = a.eng.StepWithEligibility(a.state, a.ev, i-a.base, eligible, closes...)
				if b.chart != nil {
					b.chart.observe(a, a.bar.Close, a.eng.cs.Def.Activation)
				}
				if b.replay != nil {
					for j := range a.pending {
						a.pending[j].TimeMS = (t + b.period) * 1000
					}
				}
			} else if len(closes) > 0 {
				// A prior intrabar intent owns the next execution opportunity.
				b.routeInput(a, i-a.base, closes[0], eligible, closes[1:]...)
			}
		} else if pos != nil {
			r.OpenAtEnd = true
			if b.liquidity != nil {
				b.markUnclosed(a)
			} else {
				b.sell(a, i, t, Event{Kind: "exit", Reason: ReasonEndOfData, Detail: endOfDataDetail(pos)})
			}
		}
	}
	point := b.value(t)
	if b.replay != nil {
		b.observeRisk(point)
	}
	if exposed || b.exposedThisBar {
		b.exposed++
	}
	// 分母固定于发出信号的收盘，不能借用下一根是否有数据或未来上市的标的。
	divisor := r.Portfolio.weightDivisor(weights.total)
	for _, a := range b.assets {
		if !a.eventShare && divisor > 0 {
			a.share /= divisor
		}
	}
	r.EquityCurve = append(r.EquityCurve, point)
}

func (b *portfolioBook) finish() {
	r := b.result
	points := make([]EquityPoint, len(r.EquityCurve))
	for i, p := range r.EquityCurve {
		points[i] = EquityPoint{Time: p.Time, Equity: p.Equity}
	}
	r.FinalEquity = points[len(points)-1].Equity
	if b.replay != nil {
		// A trade can already be closed at the first plotted point.
		points = append([]EquityPoint{{Time: r.StartTime, Equity: r.InitialCapital}}, points...)
	}
	r.Metrics = summarizeMetrics(len(r.Trades), func(i int) Trade { return r.Trades[i].Trade }, points, b.exposed, r.Bars, r.Interval)
	if b.replay != nil {
		r.Metrics.MaxDrawdownPct = b.observedDrawdown.maxPct
	}
	r.Metrics.TotalPnL = r.FinalEquity - r.InitialCapital
	r.Metrics.TotalReturnPct = pctOf(r.Metrics.TotalPnL, r.InitialCapital)
	for _, a := range b.assets {
		a.collectWarnings(b)
	}
	if r.UnclosedPositions > 0 {
		r.Warnings = append(r.Warnings, "期末部分持仓缺少可成交行情，按最近价格估值，未模拟卖出")
	}
	if b.slowFills > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("有 %d 笔开仓从信号到可用成交价的间隔超过 %.0f 秒。回放保留这些模拟成交，实时未发出的开仓信号会过期，请检查成交数据密度", b.slowFills, model.EventEntryTTL.Seconds()))
	}
	if r.Metrics.MaxDrawdownPct >= 100 && b.margin == nil {
		r.Warnings = append(r.Warnings, "观察到组合权益降至零或以下。回测未模拟强平，后续权益恢复不代表真实账户可以继续交易")
	}
	r.Warnings = b.risk.warnings(append(r.Warnings, b.warnings.Warnings()...))
}
