package strategyx

import (
	"context"
	"fmt"
	"slices"

	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
)

// EventReplay requires an explicit choice. No ordering of the high and low
// of a historical candle is evidence of the sequence of trades.
type EventReplay struct {
	Mode   string        `json:"mode"`
	Events []MarketEvent `json:"events,omitempty"`
}

func (p *EventReplay) UnmarshalJSON(raw []byte) error {
	type wire EventReplay
	return decodeStrictField(raw, (*wire)(p))
}

func requiresEventValue(kind string) bool {
	return kind == TriggerFill || kind == TriggerPosition || kind == TriggerFunding
}

func validEventValue(e MarketEvent) bool {
	return e.Value != nil && formulaFinite(*e.Value) && (e.Type == TriggerFunding ||
		e.Type == TriggerPosition && *e.Value >= 0 || e.Type == TriggerFill && *e.Value > 0)
}

func ValidateEventReplay(cs *CompiledStrategy, p *EventReplay) error {
	return ValidateReplayStrategies(cs, nil, p, nil)
}

// Validate all strategies against a single event file. A close-only strategy
// may coexist with a model or ticker rule in the same account.
func ValidateReplayStrategies(cs *CompiledStrategy, additional []*CompiledStrategy, p *EventReplay, x *ReplayExecution) error {
	if cs == nil || cs.Def == nil {
		return fmt.Errorf("缺少策略")
	}
	if err := x.Validate(); err != nil {
		return err
	}
	if len(additional) > 7 {
		return fmt.Errorf("共享资金回测最多 8 份策略")
	}
	seenID := map[string]bool{}
	var need []eventKey
	volumeRequired := false
	for _, c := range append([]*CompiledStrategy{cs}, additional...) {
		if c == nil || c.Def == nil || c.Def.Timeframe != cs.Def.Timeframe {
			return fmt.Errorf("共享资金策略须使用相同的主周期")
		}
		if len(additional) > 0 && (c.Def.ID == "" || seenID[c.Def.ID]) {
			return fmt.Errorf("共享资金策略 ID 不能为空或重复")
		}
		seenID[c.Def.ID] = true
		plan := c.eventWindows[eventKey{kind: TriggerTrade}]
		volumeRequired = volumeRequired || plan.volume || plan.tradeValue
		for _, tr := range c.Def.Triggers() {
			if tr.Type == TriggerBarClose {
				continue
			}
			need = append(need, tr.key(cs.Def.Timeframe))
			if p != nil && p.Mode == "sampled" && (tr.Type != TriggerTrade && tr.Type != TriggerTimer || tr.Type == TriggerTimer && tr.EverySec%60 != 0) {
				return fmt.Errorf("分钟近似仅支持最新成交价和整分钟定时规则，其他来源需提供事件文件")
			}
		}
	}
	if p == nil {
		if len(need) > 0 {
			return fmt.Errorf("请提供事件回放数据，或明确选择 1 分钟收盘近似，无法从 K 线推断盘中路径")
		}
		return nil
	}
	if len(need) == 0 && (x == nil || p.Mode != "events") {
		return fmt.Errorf("本策略只需要已收盘行情，请移除事件回放选项")
	}
	if p.Mode == "sampled" {
		if len(p.Events) > 0 || cs.Def.Timeframe != "1m" {
			return fmt.Errorf("分钟近似须使用 1m 主周期并且不附加事件")
		}
		return nil
	}
	if p.Mode != "events" || len(p.Events) < 1 || len(p.Events) > 250000 {
		return fmt.Errorf("回放模式应为 events，支持 1 至 250000 条事件")
	}
	var prev int64
	seen := map[eventKey]bool{}
	for i, e := range p.Events {
		bad := func(why string) error { return fmt.Errorf("第 %d 条回放事件%s", i+1, why) }
		if e.TimeMS < 1000000000000 || e.TimeMS < prev || e.TimeMS > 253402300799999 {
			return bad("时间无效或未按毫秒升序排列")
		}
		prev = e.TimeMS
		if !ValidMarketSymbol(e.Symbol) || e.Symbol != marketSymbol(e.Symbol) || e.Price <= 0 || !formulaFinite(e.Price) || e.Volume < 0 || !formulaFinite(e.Volume) || e.Sequence < 0 || e.Sequence > 1<<53-1 || len(e.ID) > 256 || e.Timeframe != "" || len(e.Candles) > 0 || e.Value != nil && !formulaFinite(*e.Value) {
			return bad("标的、价格、数量、序号或字段无效")
		}
		if e.Type != TriggerExternal && (e.Model != "" || len(e.Features) > 0) {
			return bad("仅外部事件能提供模型特征")
		}
		if !requiresEventValue(e.Type) && e.Value != nil {
			return bad("仅成交回报、持仓变动和资金费率可填写 value，逐笔成交量请填写 volume")
		}
		switch e.Type {
		case TriggerExternal:
			if !modelsignal.ValidName(e.Model) || !modelsignal.ValidValues(e.Features) {
				return bad("模型名或特征无效")
			}
		case TriggerFill, TriggerPosition, TriggerFunding:
			if !validEventValue(e) {
				return bad("缺少有效的事件数值")
			}
		case TriggerTrade:
			if e.missingVolume && volumeRequired {
				return bad("缺少策略所需的逐笔成交量 volume")
			}
		case TriggerMark, TriggerTimer:
		default:
			return bad("来源无效，K 线收盘由回测器生成")
		}
		seen[eventKey{kind: e.Type, model: e.Model}] = true
	}
	for _, k := range need {
		if !seen[k] {
			return fmt.Errorf("文件缺少 %s %s 事件", k.kind, k.model)
		}
	}
	return nil
}

type replayClock struct {
	sampled bool
	events  []MarketEvent
	assets  map[string][]*portfolioAsset
	clocks  []Trigger
}

type replaySource struct {
	symbol, kind, model string
}

type replayID struct {
	source replaySource
	id     string
}

func (b *portfolioBook) prepareClock(p *EventReplay) error {
	c := &replayClock{assets: map[string][]*portfolioAsset{}}
	for _, cs := range b.strategies {
		for _, tr := range cs.Def.Triggers() {
			if tr.Type == TriggerBarClose && !slices.Contains(c.clocks, tr) {
				c.clocks = append(c.clocks, tr)
			}
		}
	}
	b.replay = c
	for _, a := range b.assets {
		c.assets[a.symbol] = append(c.assets[a.symbol], a)
		if a.strategy != 0 {
			continue
		}
		for _, tr := range c.clocks {
			if tr.Type != TriggerBarClose {
				continue
			}
			key := SeriesKey{a.symbol, tr.Timeframe}
			if _, ok := b.data.Series[key]; !ok {
				if minutes := b.data.Series[SeriesKey{a.symbol, "1m"}]; len(minutes) > 0 {
					b.data.Series[key] = Resample(minutes, tr.Timeframe)
				}
			}
		}
	}
	if p == nil {
		return nil
	}
	if p.Mode == "sampled" {
		c.sampled = true
		b.warnings.warn("分钟近似回放，仅按已收盘的 1 分钟价格和成交量采样，可能错过盘中突破、回落和持续时间。信号在下一根开盘模拟成交。")
		return nil
	}
	r := b.result
	last := map[replaySource]MarketEvent{}
	ids := make(map[replayID]bool)
	for i, e := range p.Events {
		if c.assets[e.Symbol] == nil || e.TimeMS < r.StartTime*1000 || e.TimeMS >= (r.EndTime+b.period)*1000 {
			return fmt.Errorf("第 %d 条事件的标的或时间超出实际回测范围", i+1)
		}
		k := replaySource{symbol: e.Symbol, kind: e.Type, model: e.Model}
		old, ok := last[k]
		if e.ID != "" {
			id := replayID{source: k, id: e.ID}
			if ids[id] {
				return fmt.Errorf("第 %d 条事件编号重复", i+1)
			}
			ids[id] = true
		}
		if ok && old.TimeMS == e.TimeMS && e.Sequence <= old.Sequence && (e.Sequence != 0 || e.ID == "") {
			return fmt.Errorf("第 %d 条同毫秒事件需要递增 sequence 或独立 id", i+1)
		}
		last[k] = e
	}
	c.events = p.Events
	b.warnings.warn("历史事件回放，信号用下一笔可用成交价或下一根主周期开盘价模拟成交。未模拟盘口排队、网络延迟和实际风控拒单。")
	return nil
}

// Trade observations establish the next executable price. Neither a model
// score nor a mark price can be used as an actual exchange fill.
func (b *portfolioBook) matchTicks(i int, ticks []MarketEvent) {
	if len(ticks) == 0 {
		return
	}
	var assets []*portfolioAsset
	var saved []*model.Candle
	b.liquidity.begin(ticks[0].TimeMS, nil, ticks)
	for _, e := range ticks {
		for _, a := range b.replay.assets[e.Symbol] {
			a.mark = e.Price
			b.checkMargin(a, i, e.TimeMS)
			if len(a.pending) == 0 {
				continue
			}
			assets = append(assets, a)
			saved = append(saved, a.bar)
			simulated := *a.bar
			simulated.Open = e.Price
			a.bar = &simulated
		}
	}
	if len(assets) > 0 {
		b.fillMS = ticks[0].TimeMS
		b.matchPending(i, b.fillMS/1000, assets)
		b.fillMS = 0
		for j, a := range assets {
			a.bar = saved[j]
			b.checkMargin(a, i, ticks[0].TimeMS)
		}
	}
	b.observeRisk(b.value(ticks[0].TimeMS / 1000))
}

// 不同标的的同毫秒成交按批次共享资金。同一标的内只有下一笔
// 成交才能撮合当前信号，不能把触发这条信号的那笔再当作成交。
func (b *portfolioBook) dispatchObservations(i int, events []MarketEvent) error {
	apply := func(e MarketEvent) {
		for _, a := range b.replay.assets[e.Symbol] {
			if e.Type == TriggerMark && b.margin != nil {
				a.mark = e.Price
				b.checkMargin(a, i, e.TimeMS)
			}
			// The tick used as the entry fill cannot trigger its own exit. All
			// following file records for this symbol have a proven order, even
			// if the exchange timestamp has not advanced.
			e.orderedAfterEntry = !a.entryTick
			a.entryTick = false
			b.routeInput(a, i-a.base-1, e, b.eventEligibility(a, e.TimeMS/1000))
		}
		if e.Type == TriggerMark && b.margin != nil {
			b.observeRisk(b.value(e.TimeMS / 1000))
		}
	}
	for _, e := range events {
		if b.replay.assets[e.Symbol][0].bar == nil {
			return fmt.Errorf("%s 的事件 %d 位于主周期行情缺口，无法可靠回放", e.Symbol, e.TimeMS)
		}
	}
	if len(events) == 1 {
		if events[0].Type == TriggerTrade {
			b.matchTicks(i, events)
		}
		apply(events[0])
		return nil
	}
	// 保留文件在每个标的内的顺序。第 n 笔成交前的模型、报价等
	// 先求值，第 n 笔作为统一批次撮合，再生成新的交易意图。
	type round struct{ before, trades []MarketEvent }
	var rounds []round
	count := map[string]int{}
	for _, e := range events {
		n := count[e.Symbol]
		if n == len(rounds) {
			rounds = append(rounds, round{})
		}
		if e.Type == TriggerTrade {
			rounds[n].trades = append(rounds[n].trades, e)
			count[e.Symbol]++
		} else {
			rounds[n].before = append(rounds[n].before, e)
		}
	}
	for _, r := range rounds {
		for _, input := range r.before {
			apply(input)
		}
		b.matchTicks(i, r.trades)
		for _, tick := range r.trades {
			apply(tick)
		}
	}
	return nil
}

func (b *portfolioBook) eventEligibility(a *portfolioAsset, t int64) bool {
	if !a.poolEligible(b, t) {
		return false
	}
	_, restriction := b.entryWeight(a, t)
	return restriction == ""
}

func (b *portfolioBook) setEventWeight(a *portfolioAsset, at int64) {
	p := b.result.Portfolio
	if p.Allocation == "strategy" {
		return
	}
	if fixed := p.weightDivisor(0); fixed > 0 {
		a.share = 1 / fixed
		return
	}
	weight, _ := b.entryWeight(a, at)
	var weights symbolWeights
	row, _ := b.data.History.At(at)
	for _, peer := range b.assets {
		if !row.contains(peer.symbol) {
			continue
		}
		w, _ := b.entryWeight(peer, at)
		weights.include(peer.symbol, w)
	}
	if weights.total > 0 {
		a.share = weight / weights.total
	} else {
		a.share = 0
	}
}

func (b *portfolioBook) routeInput(a *portfolioAsset, idx int, e MarketEvent, eligible bool, simultaneous ...MarketEvent) {
	if e.Type == TriggerTrade {
		e.Value = &e.Volume
	}
	if e.Type == TriggerMark {
		e.Value = &e.Price
	}
	busy := len(a.pending) > 0
	events := a.eng.StepEvent(a.state, a.ev, idx, eligible && !busy, e, simultaneous...)
	if b.chart != nil && a.state.Armed != nil {
		b.chart.observe(a, e.Price, nil)
	}
	if len(events) == 0 {
		return
	}
	if busy {
		// A full exit supersedes a scale-out at the same close. Otherwise
		// the earlier request already owns the next execution opportunity.
		if (a.pending[0].Kind == "scaleOut" || a.pending[0].Kind == "add") && events[0].Kind == "exit" {
			a.pending = events
		}
		return
	}
	a.pending = events
	if e.TimeMS < (a.bar.TS+b.period)*1000 && events[len(events)-1].Kind == "entry" {
		a.eventShare = true
		b.setEventWeight(a, e.TimeMS/1000)
	}
}

// Between consecutive primary opens, merge file observations with independent
// shorter bar clocks. Ties dispatch the confirmed close before the next tick.
func (b *portfolioBook) intrabar(ctx context.Context, i int, t int64) error {
	c := b.replay
	end := (t + b.period) * 1000
	// Keep one cursor per timeframe instead of materializing every shorter
	// candle for every asset in a long primary interval.
	type cursor struct {
		at, width int64
	}
	var clocks []cursor
	for _, tr := range c.clocks {
		if tr.Type == TriggerBarClose {
			width := int64(IntervalMinutes(tr.Timeframe)) * 60
			at := MarketClosedAt(t, tr.Timeframe) + width
			if at*1000 < end {
				clocks = append(clocks, cursor{at, width})
			}
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := end
		for _, clock := range clocks {
			next = min(next, clock.at*1000)
		}
		if len(b.funding) > 0 && b.funding[0].TimeMS < end && b.funding[0].TimeMS <= next && (len(c.events) == 0 || b.funding[0].TimeMS <= c.events[0].TimeMS) {
			b.settleFunding(i, b.funding[0].TimeMS)
			continue
		}
		if len(c.events) > 0 && c.events[0].TimeMS < next {
			n := 1
			for n < len(c.events) && c.events[n].TimeMS == c.events[0].TimeMS {
				n++
			}
			if err := b.dispatchObservations(i, c.events[:n]); err != nil {
				return err
			}
			c.events = c.events[n:]
			continue
		}
		if next == end {
			return nil
		}
		for j, clock := range clocks {
			if clock.at*1000 == next {
				clocks[j].at += clock.width
			}
		}
		for _, a := range b.assets {
			if a.bar == nil {
				continue
			}
			if closes, complete := b.closeInputs(a, next/1000); len(closes) > 0 {
				b.routeInput(a, i-a.base-1, closes[0], b.eventEligibility(a, next/1000) && complete, closes[1:]...)
			}
		}
	}
}

func (b *portfolioBook) closeInputs(a *portfolioAsset, at int64) ([]MarketEvent, bool) {
	if b.replay == nil {
		return nil, true
	}
	complete := true
	var closes []MarketEvent
	for _, tr := range b.replay.clocks {
		if _, used := a.eng.cs.eventWindows[tr.key(a.eng.cs.Def.Timeframe)]; !used || tr.Type != TriggerBarClose || MarketClosedAt(at, tr.Timeframe) != at {
			continue
		}
		input, ok := CloseInput(a.symbol, tr.Timeframe, at, b.data.Series[SeriesKey{a.symbol, tr.Timeframe}])
		if !ok {
			b.warnings.warn(a.symbol + " 缺少 " + tr.Timeframe + " 已收盘行情")
			a.state.ResetCloseClock(tr.Timeframe)
			if def := a.eng.cs.Def; def.UsesMemory() && def.NeedsCloseInput(tr.Timeframe, at, a.state.Position) {
				complete = false
			}
			continue
		}
		closes = append(closes, input)
	}
	// 分钟近似只观测到一个收盘。各触发器保留独立采样和边沿，
	// 与主周期一起判断，避免从刚切换的状态再次触发入场。
	if b.replay.sampled && at == a.bar.TS+b.period {
		for _, kind := range []string{TriggerTrade, TriggerTimer} {
			if _, used := a.eng.cs.eventWindows[eventKey{kind: kind}]; !used {
				continue
			}
			sample := MarketEvent{Type: kind, TimeMS: at * 1000, Symbol: a.symbol, Price: a.bar.Close, closeSample: true}
			if kind == TriggerTrade {
				sample.Volume, sample.Value = a.bar.Vol, &a.bar.Vol
			}
			closes = append(closes, sample)
		}
	}
	return closes, complete
}

func singleEventReplay(ctx context.Context, cs *CompiledStrategy, symbol string, bars []model.Candle, opts BacktestOptions) (*BacktestResult, error) {
	symbol = marketSymbol(symbol)
	opts.Market = cs.backtestMarket(symbol, bars, opts.Market)
	chart := &replayChart{bars: bars, armed: map[string]*ArmedState{}, markers: []Marker{}, activations: []ActivationRecord{}}
	p, err := runPortfolio(ctx, cs, map[string][]model.Candle{symbol: bars}, opts, PortfolioOptions{Symbols: []string{symbol}, Allocation: "strategy"}, chart)
	if err != nil {
		return nil, err
	}
	r := &BacktestResult{ExecutionReport: p.ExecutionReport, StrategyID: p.StrategyID, Symbol: symbol, Interval: p.Interval, Bars: len(bars), StartTime: p.StartTime, EndTime: p.EndTime, InitialCapital: p.InitialCapital, FinalEquity: p.FinalEquity, OpenAtEnd: p.OpenAtEnd, Metrics: p.Metrics, Warnings: p.Warnings, UnknownBars: p.UnknownBars, Membership: p.Membership, MembershipMode: p.MembershipMode, UnclosedPositions: p.UnclosedPositions, Trades: []Trade{}, Markers: chart.markers, Activations: chart.activations}
	for _, tr := range p.Trades {
		item := tr.Trade
		item.EntryIndex, item.ExitIndex = chart.index(item.EntryTime), chart.index(item.ExitTime)
		r.Trades = append(r.Trades, item)
	}
	for _, point := range p.EquityCurve {
		r.EquityCurve = append(r.EquityCurve, EquityPoint{Time: point.Time, Equity: point.Equity})
	}
	if len(bars) > 0 && len(cs.inputs) > 0 {
		ev := NewEvaluator(bars, nil)
		ev.SetMarket(symbol, opts.Market)
		r.MarketSnapshot = cs.marketSnapshot(ev, len(bars)-1)
	}
	return r, nil
}
