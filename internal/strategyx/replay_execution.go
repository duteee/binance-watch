package strategyx

import (
	"fmt"
	"math"
	"slices"
)

// ReplayExecution is historical input only. Quotes, accounting settlements and
// signal observations have different clocks and cannot stand in for each other.
type ReplayExecution struct {
	OrderBooks       []BookSnapshot      `json:"orderBooks,omitempty"`
	MaxBookAgeMS     int64               `json:"maxBookAgeMs,omitempty"`
	ParticipationPct float64             `json:"participationPct,omitempty"`
	Funding          []FundingSettlement `json:"funding,omitempty"`
	Margin           *ReplayMargin       `json:"margin,omitempty"`
}

type BookSnapshot struct {
	Symbol string      `json:"symbol"`
	TimeMS int64       `json:"timeMs"`
	Bids   []BookLevel `json:"bids"`
	Asks   []BookLevel `json:"asks"`
}

type BookLevel struct {
	Price float64 `json:"price"`
	Qty   float64 `json:"qty"`
}

type FundingSettlement struct {
	Symbol    string  `json:"symbol"`
	TimeMS    int64   `json:"timeMs"`
	RatePct   float64 `json:"ratePct"`
	MarkPrice float64 `json:"markPrice"`
}

func (f *FundingSettlement) UnmarshalJSON(raw []byte) error {
	// Zero is a valid settlement. A missing rate must not silently become zero.
	type wire FundingSettlement
	v := wire{RatePct: math.NaN()}
	if err := decodeStrictField(raw, &v); err != nil {
		return err
	}
	if math.IsNaN(v.RatePct) {
		return fmt.Errorf("资金费结算缺少 ratePct")
	}
	*f = FundingSettlement(v)
	return nil
}

type ReplayMargin struct {
	Leverage          float64 `json:"leverage"`
	MaintenancePct    float64 `json:"maintenancePct"`
	LiquidationFeePct float64 `json:"liquidationFeePct,omitempty"`
}

type ExecutionReport struct {
	WorkflowTrace        []WorkflowTraceItem `json:"workflowTrace,omitempty"`
	WorkflowTraceOmitted int                 `json:"workflowTraceOmitted,omitempty"`
	TotalFunding         float64             `json:"totalFundingUsdt,omitempty"`
	Liquidations         int                 `json:"liquidations,omitempty"`
	PartialFills         int                 `json:"partialFills,omitempty"`
	UnfilledOrders       int                 `json:"unfilledOrders,omitempty"`
}

func (x *ReplayExecution) Validate() error {
	if x == nil {
		return nil
	}
	if x.MaxBookAgeMS < 0 || x.MaxBookAgeMS > 60000 || x.MaxBookAgeMS > 0 && len(x.OrderBooks) == 0 {
		return fmt.Errorf("maxBookAgeMs 须配合历史盘口，最多 60000 毫秒")
	}
	if !formulaFinite(x.ParticipationPct) || x.ParticipationPct < 0 || x.ParticipationPct > 100 {
		return fmt.Errorf("participationPct 应在 0 至 100 之间")
	}
	if len(x.OrderBooks)+len(x.Funding) > 250000 {
		return fmt.Errorf("盘口和资金费结算合计最多 250000 条")
	}
	if m := x.Margin; m != nil {
		if !formulaFinite(m.Leverage) || m.Leverage < 1 || m.Leverage > 125 ||
			!formulaFinite(m.MaintenancePct) || m.MaintenancePct <= 0 || m.MaintenancePct >= 100/m.Leverage ||
			!formulaFinite(m.LiquidationFeePct) || m.LiquidationFeePct < 0 || m.LiquidationFeePct >= 100 {
			return fmt.Errorf("逐仓杠杆须在 1 至 125 之间，维持保证金百分比须为正且低于 100/杠杆，强平费百分比须在 [0,100)")
		}
	}
	last := map[string]int64{}
	previous := int64(0)
	validTime := func(symbol string, ms int64) bool {
		if !ValidMarketSymbol(symbol) || symbol != marketSymbol(symbol) || ms <= 0 || ms > 253402300799999 || ms < previous || ms <= last[symbol] {
			return false
		}
		previous, last[symbol] = ms, ms
		return true
	}
	for i, q := range x.OrderBooks {
		if !validTime(q.Symbol, q.TimeMS) || len(q.Bids)+len(q.Asks) == 0 || !validLevels(q.Bids, true) || !validLevels(q.Asks, false) ||
			len(q.Bids) > 0 && len(q.Asks) > 0 && q.Bids[0].Price >= q.Asks[0].Price {
			return fmt.Errorf("第 %d 条盘口无效，请按毫秒升序提供互不重复的标的快照，买价降序、卖价升序，每侧最多 100 档", i+1)
		}
	}
	clear(last)
	previous = 0
	for i, row := range x.Funding {
		if !validTime(row.Symbol, row.TimeMS) || !formulaFinite(row.RatePct) || math.Abs(row.RatePct) > 100 || !formulaFinite(row.MarkPrice) || row.MarkPrice <= 0 {
			return fmt.Errorf("第 %d 条资金费结算无效，请按毫秒升序提供互不重复的标的、费率百分比和标记价格", i+1)
		}
	}
	return nil
}

func validLevels(levels []BookLevel, bid bool) bool {
	if len(levels) > 100 {
		return false
	}
	for i, v := range levels {
		if !formulaFinite(v.Price) || v.Price <= 0 || !formulaFinite(v.Qty) || v.Qty <= 0 {
			return false
		}
		if i > 0 && (bid && levels[i-1].Price <= v.Price || !bid && levels[i-1].Price >= v.Price) {
			return false
		}
	}
	return true
}

// One executable book per symbol, shared by all strategies and both legs of a
// reversal. A fresh snapshot replaces its predecessor. Never mutate the input.
type replayLiquidity struct {
	depth         bool
	ageMS         int64
	participation float64
	next          []BookSnapshot
	books         map[string]BookSnapshot
	volume        map[string]float64
}

func (b *portfolioBook) configureExecution(x *ReplayExecution) error {
	if x == nil {
		return nil
	}
	r := b.result
	b.margin = x.Margin
	b.funding = x.Funding
	inRange := func(symbol string, ms int64) bool {
		_, found := slices.BinarySearch(r.Symbols, symbol)
		return found && ms >= r.StartTime*1000 && ms < (r.EndTime+b.period)*1000
	}
	for i, row := range x.Funding {
		if !inRange(row.Symbol, row.TimeMS) {
			return fmt.Errorf("第 %d 条资金费结算超出回测标的或时间范围", i+1)
		}
	}
	if b.margin != nil {
		b.warnings.warn("线性逐仓模拟按开盘、收盘、逐笔成交、标记价格和结算价检查维持保证金。跳空强平按逐仓保证金封顶，不推断盘中高低点先后或交易所风险档位")
	}
	if len(x.OrderBooks) == 0 && x.ParticipationPct == 0 {
		return nil
	}
	l := &replayLiquidity{ageMS: x.MaxBookAgeMS, participation: x.ParticipationPct / 100, next: x.OrderBooks, depth: len(x.OrderBooks) > 0}
	b.liquidity = l
	if l.depth {
		if l.ageMS == 0 {
			l.ageMS = 1000
		}
		if l.participation == 0 {
			l.participation = 1
		}
		l.books = make(map[string]BookSnapshot)
		for i, row := range x.OrderBooks {
			if !inRange(row.Symbol, row.TimeMS) {
				return fmt.Errorf("第 %d 条盘口超出回测标的或时间范围", i+1)
			}
		}
		b.warnings.warn("按成交时可见且未过期的盘口逐档撮合，快照内已消耗的数量不可重复使用，未成交余量取消。强平按触发价格结算")
	} else {
		l.volume = make(map[string]float64)
		b.warnings.warn("成交量上限按当前逐笔成交量或上一根连续已收盘主图的成交量估算，缺少成交量不成交。强平按触发价格结算")
	}
	return nil
}

// Each trade is a separate opportunity. At an open, the current candle's
// volume is future information, so only a contiguous previous bar is usable.
func (l *replayLiquidity) begin(ms int64, assets []*portfolioAsset, ticks []MarketEvent) {
	if l == nil {
		return
	}
	if l.depth {
		for len(l.next) > 0 && l.next[0].TimeMS <= ms {
			snap := l.next[0]
			l.next = l.next[1:]
			snap.Bids, snap.Asks = slices.Clone(snap.Bids), slices.Clone(snap.Asks)
			for _, levels := range [][]BookLevel{snap.Bids, snap.Asks} {
				for i := range levels {
					levels[i].Qty *= l.participation
				}
			}
			l.books[snap.Symbol] = snap
		}
		return
	}
	clear(l.volume)
	if len(ticks) > 0 {
		for _, tick := range ticks {
			l.volume[tick.Symbol] = tick.Volume * l.participation
		}
		return
	}
	for _, a := range assets {
		if a.bar == nil || a.ev == nil {
			continue
		}
		period := int64(IntervalMinutes(a.eng.cs.Def.Timeframe)) * 60
		idx := int((a.bar.TS-a.ev.Candles[0].TS)/period) - 1
		if idx >= 0 && idx < len(a.ev.Candles) && a.ev.Candles[idx].TS+period == a.bar.TS {
			l.volume[a.symbol] = a.ev.Candles[idx].Vol * l.participation
		}
	}
}

type executionPrice struct {
	price, qty, notional float64
	reason               string
}

// A buy to cover a short is quantity limited. An opening short, like an
// opening long, is notional limited. Do not overrun the allocated amount.
// During allocation we preview the same sweep without consuming the depth.
func (b *portfolioBook) matchPrice(a *portfolioAsset, ms int64, buy bool, notional, qty float64, consume bool) executionPrice {
	l := b.liquidity
	byAmount := notional > 0
	var f executionPrice
	if l == nil || !l.depth {
		price := backtestPrice(a.bar.Open, b.slip, buy)
		if byAmount {
			qty = notional / price
		} else {
			notional = qty * price
		}
		if l != nil {
			v := l.volume[a.symbol]
			if v <= 0 || !formulaFinite(v) {
				return executionPrice{reason: "缺少可用成交量"}
			}
			if v < qty {
				qty, notional = v, v*price
				f.reason = "可成交量不足"
			}
			if consume {
				l.volume[a.symbol] -= qty
			}
		}
		f.price, f.qty, f.notional = price, qty, notional
		return f
	}
	snapshot, ok := l.books[a.symbol]
	if !ok || ms < snapshot.TimeMS || ms-snapshot.TimeMS > l.ageMS {
		return executionPrice{reason: "缺少有效期内的盘口"}
	}
	levels := snapshot.Bids
	if buy {
		levels = snapshot.Asks
	}
	for i := range levels {
		v := &levels[i]
		if v.Qty <= 0 {
			continue
		}
		price := backtestPrice(v.Price, b.slip, buy)
		remaining := qty - f.qty
		if byAmount {
			remaining = (notional - f.notional) / price
		}
		n := min(v.Qty, remaining)
		if n <= 0 {
			break
		}
		f.qty += n
		f.notional += n * price
		if consume {
			v.Qty -= n
		}
		if n == remaining {
			break
		}
	}
	if f.qty > 0 {
		f.price = f.notional / f.qty
	}
	if byAmount && f.notional < notional*(1-1e-12) || !byAmount && f.qty < qty*(1-1e-12) {
		f.reason = "盘口深度不足"
	}
	return f
}

func (b *portfolioBook) countLiquidity(f executionPrice) {
	if f.reason == "" {
		return
	}
	if f.qty > 0 {
		b.result.PartialFills++
	} else {
		b.result.UnfilledOrders++
	}
	b.warnings.warn(f.reason + "，未成交部分已取消")
}
