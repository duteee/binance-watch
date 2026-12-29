package strategyx

import (
	"fmt"
	"sort"

	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
)

const (
	TriggerTrade    = "trade"
	TriggerMark     = "mark"
	TriggerBarClose = "barClose"
	TriggerTimer    = "timer"
	TriggerFill     = "fill"
	TriggerPosition = "position"
	TriggerFunding  = "funding"
	TriggerExternal = "external"
)

// Trigger 省略时沿用主周期收盘。trade 和 mark 默认要求从明确的假变为真。
type Trigger struct {
	Type       string `json:"type"`
	Timeframe  string `json:"timeframe,omitempty"`
	EverySec   int    `json:"everySec,omitempty"`
	Edge       string `json:"edge,omitempty"`
	Model      string `json:"model,omitempty"`
	ProfitOnly bool   `json:"profitOnly,omitempty"`
}

func (t *Trigger) validate() error {
	if t == nil {
		return nil
	}
	switch t.Type {
	case TriggerTrade, TriggerMark, TriggerBarClose, TriggerTimer, TriggerFill, TriggerPosition, TriggerFunding, TriggerExternal:
	default:
		return fmt.Errorf("unsupported trigger.type %q", t.Type)
	}
	if t.Edge != "" && t.Edge != "level" && t.Edge != "rising" {
		return fmt.Errorf("trigger.edge must be level or rising")
	}
	if t.Timeframe != "" && (t.Type != TriggerBarClose || IntervalMinutes(t.Timeframe) == 0) {
		return fmt.Errorf("trigger.timeframe requires barClose and a valid timeframe")
	}
	if t.Type == TriggerTimer {
		if t.EverySec < 1 || t.EverySec > 86400 {
			return fmt.Errorf("trigger.everySec must be in 1..86400")
		}
	} else if t.EverySec != 0 {
		return fmt.Errorf("trigger.everySec requires timer")
	}
	if t.Type == TriggerExternal {
		if !modelsignal.ValidName(t.Model) {
			return fmt.Errorf("trigger.model is required and must be a valid model name")
		}
	} else if t.Model != "" {
		return fmt.Errorf("trigger.model requires external")
	}
	return nil
}

// MarketEvent 是一个会话的输入事实。TimeMS 是来源时钟，K 线取收盘边界。
// Candles 只在 barClose 时提供该周期已收盘的序列，不进入事件历史。
type MarketEvent struct {
	Type              string             `json:"type"`
	Symbol            string             `json:"symbol,omitempty"`
	Timeframe         string             `json:"timeframe,omitempty"`
	TimeMS            int64              `json:"timeMs"`
	Sequence          int64              `json:"sequence,omitempty"`
	ID                string             `json:"id,omitempty"`
	Price             float64            `json:"price,omitempty"`
	Volume            float64            `json:"volume,omitempty"`
	missingVolume     bool               // JSON 回放区分未提供与明确为零，仅在策略读取成交量时要求。
	orderedAfterEntry bool               // 仅文件回放能证明同毫秒内的输入排在模拟成交之后。
	closeSample       bool               // 分钟近似回放内部生成，随主周期收盘统一判断。
	Model             string             `json:"model,omitempty"`
	Value             *float64           `json:"value,omitempty"`
	Features          map[string]float64 `json:"features,omitempty"`
	Candles           []model.Candle     `json:"candles,omitempty"`
}

type eventKey struct {
	kind, timeframe, model string
}

func (t *Trigger) key(main string) eventKey {
	tf := t.Timeframe
	if t.Type == TriggerBarClose && tf == "" {
		tf = main
	}
	return eventKey{t.Type, tf, t.Model}
}

func (cs *CompiledStrategy) noteEventWindow(t *Trigger, plan windowPlan) {
	if t == nil {
		return
	}
	if cs.eventWindows == nil {
		cs.eventWindows = make(map[eventKey]windowPlan)
	}
	key := t.key(cs.Def.Timeframe)
	cs.eventWindows[key] = cs.eventWindows[key].merge(plan)
}

// 事件历史和边沿只属于本策略会话，编译产物可由不同账户共享。
type eventStream struct {
	plan             windowPlan
	value            float64
	haveValue        bool
	lastMS, sequence int64
	seen             map[string]bool
	ids              []string
	nextID           int
	rules            map[string]*eventRule
	window           eventWindow
}

type eventRule struct {
	lastEval, lastSignal, priorSignal int64
	warmFrom                          int64
	wasFalse, hit                     bool
	observations                      map[int]*observation
}

type eventFrame struct {
	owner        *Evaluator
	input        MarketEvent
	stream       *eventStream
	rule         *eventRule
	idx, mainIdx int
	exit         bool
}

// ResetEventState 在策略定义变化时丢弃上一版的规则状态和输入历史。
func (s *State) ResetEventState() {
	s.streams = nil
	s.ResetArmed()
}

// RestartEntryObservation 在重新入池后的第一条输入前调用。保留信号冷却和
// 去重水位。退出规则可能使用同一份历史，不能清空整个来源或重置持仓观察。
func (s *State) RestartEntryObservation() {
	s.ResetArmed()
	if s.bound == nil {
		s.clearActivationWindow()
	}
	for _, stream := range s.streams {
		for id, rule := range stream.rules {
			if id != "" {
				*rule = eventRule{lastSignal: rule.lastSignal, priorSignal: rule.priorSignal, warmFrom: -1}
			}
		}
	}
}

// ResetEventStream 用于断线、数据缺口。保留已发信号冷却和去重水位，
// 清空本来源的连续性证据，防止越过缺失区间计算涨幅或确认。
func (s *State) ResetEventStream(kind string) {
	s.ResetInput(MarketEvent{Type: kind})
}

// A stale model observation must not invalidate other independent models.
func (s *State) ResetInput(in MarketEvent) {
	for key, stream := range s.streams {
		if key.kind == in.Type && (in.Model == "" || key.model == in.Model) {
			s.resetStream(stream)
		}
	}
}

// ResetCloseClock 只让缺失的收盘周期重新预热。
func (s *State) ResetCloseClock(tf string) {
	if stream := s.streams[eventKey{kind: TriggerBarClose, timeframe: tf}]; stream != nil {
		s.resetStream(stream)
	}
}

func (s *State) resetStream(stream *eventStream) {
	stream.window = eventWindow{}
	stream.haveValue = false
	for id, rule := range stream.rules {
		*rule = eventRule{lastSignal: rule.lastSignal, priorSignal: rule.priorSignal}
		for a := &s.Armed; *a != nil; a = &(*a).next {
			if (*a).RuleID == id {
				*a = (*a).next
				break
			}
		}
	}
}

// RollbackEventCooldown 反手平仓未完成时，仅还原对应入场意图的毫秒冷却。
// 不复用已消费的边沿、确认或事件。
func (s *State) RollbackEventCooldown(entry Event) {
	if entry.Kind != "entry" || entry.TimeMS <= 0 {
		return
	}
	for _, stream := range s.streams {
		if r := stream.rules[entry.RuleID]; r != nil && r.lastSignal == entry.TimeMS {
			r.lastSignal = r.priorSignal
			return
		}
	}
}

// 每个来源独立去重。未提供序号的同毫秒事件必须带不同的稳定编号。
func (s *eventStream) accept(in MarketEvent) bool {
	if in.TimeMS < s.lastMS || in.Sequence < 0 || len(in.ID) > 256 || s.seen[in.ID] {
		return false
	}
	if in.TimeMS == s.lastMS && (in.Type == TriggerBarClose || in.Type == TriggerTimer || in.Sequence <= s.sequence && (in.Sequence != 0 || in.ID == "")) {
		return false
	}
	if in.ID != "" {
		const maxIDs = 4096
		if s.seen == nil {
			s.seen = make(map[string]bool)
		}
		if len(s.ids) == maxIDs {
			delete(s.seen, s.ids[s.nextID])
			s.ids[s.nextID] = in.ID
			s.nextID = (s.nextID + 1) % maxIDs
		} else {
			s.ids = append(s.ids, in.ID)
		}
		s.seen[in.ID] = true
	}
	s.lastMS, s.sequence = in.TimeMS, in.Sequence
	return true
}

// barClose 的指标只读取该周期、截止本时刻的一段连续收盘线。
func eventBars(in MarketEvent, bars []model.Candle) []model.Candle {
	width := int64(IntervalMinutes(in.Timeframe)) * 60
	end := in.TimeMS / 1000
	if in.TimeMS%1000 != 0 || MarketClosedAt(end, in.Timeframe) != end {
		return nil
	}
	stop := sort.Search(len(bars), func(i int) bool { return bars[i].TS >= end })
	start := stop
	for start > 0 {
		c := bars[start-1]
		if c.TS != end-width || c.FromTicks || !formulaFinite(c.Close) || c.Close <= 0 ||
			start > 1 && bars[start-2].TS >= c.TS {
			break
		}
		start--
		end -= width
	}
	return bars[start:stop]
}

// 回测的 CloseInput 是不可变行情的一段前缀。连续区间和因果指标各计算一次；
// 公式能看到的最后一个下标始终由本次收盘边界确定。行情缓存只归当前求值器所有。
func (ev *Evaluator) clockSeries(in MarketEvent, bars []model.Candle) (*Evaluator, int) {
	if ev.market != nil && ev.market.data != nil && len(bars) > 0 && in.TimeMS%1000 == 0 {
		data := ev.market.data
		key := SeriesKey{ev.market.symbol, in.Timeframe}
		full := data.Series[key]
		end := in.TimeMS / 1000
		if len(full) >= len(bars) && &full[0] == &bars[0] && MarketClosedAt(end, in.Timeframe) == end &&
			bars[len(bars)-1].TS+int64(IntervalMinutes(in.Timeframe))*60 == end {
			data.mu.Lock()
			run, i := data.point(key, end)
			data.mu.Unlock()
			if run == nil {
				return nil, -1
			}
			if ev.clockCache == nil {
				ev.clockCache = make(map[string]*Evaluator)
			}
			cached := ev.clockCache[in.Timeframe]
			if cached == nil || len(cached.Candles) != len(run.bars) || &cached.Candles[0] != &run.bars[0] {
				cached = NewEvaluator(run.bars, nil)
				ev.clockCache[in.Timeframe] = cached
			}
			return cached, i
		}
	}
	visible := eventBars(in, bars)
	if len(visible) == 0 {
		return nil, -1
	}
	return NewEvaluator(visible, nil), len(visible) - 1
}

// 同一边界先采样各周期，再按整份策略的优先级推进一次。独立视图保留各自的指标与规则状态。
type eventViews []*Evaluator

func (e *Engine) closeViews(st *State, ev *Evaluator, idx int, atMS int64, closes []MarketEvent) eventViews {
	var views eventViews
	for _, in := range closes {
		if (in.Type == TriggerBarClose || in.closeSample) && in.TimeMS == atMS {
			if view := e.sampleEvent(st, ev, idx, in); view != nil {
				views = append(views, view)
			}
		}
	}
	return views
}

func (views eventViews) signalExit(st *State, idx int) []Event {
	for _, view := range views {
		frame := view.event
		if !frame.exit {
			continue
		}
		pos, in := st.Position, frame.input
		st.ResetArmed()
		frame.rule.lastSignal = in.TimeMS
		return []Event{{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonSignalExit,
			Detail: "满足策略退出条件平" + SideZh(pos.Side), Index: idx, Time: in.TimeMS / 1000, TimeMS: in.TimeMS, Price: in.Price, TriggerTimeframe: in.Timeframe}}
	}
	return nil
}

// StepEvent 只派发显式 trigger。独立收盘可合并同一时刻的其他收盘，逐笔行情始终单独推进。
func (e *Engine) StepEvent(st *State, ev *Evaluator, idx int, allowEntry bool, in MarketEvent, simultaneous ...MarketEvent) []Event {
	st.BindWorkflow(e.cs.Def)
	if st.Position == nil && in.TimeMS < st.Memory.ChangedAtMS {
		return nil
	}
	var views eventViews
	if view := e.sampleEvent(st, ev, idx, in); view != nil {
		views = eventViews{view}
	}
	if in.Type == TriggerBarClose && len(simultaneous) > 0 {
		views = append(views, e.closeViews(st, ev, idx, in.TimeMS, simultaneous)...)
	}
	if len(views) == 0 {
		return nil
	}
	if st.Position != nil {
		if events := e.ProtectTrade(st, ev, views[0].event.idx, in); len(events) != 0 {
			return events
		}
		if events := views.signalExit(st, idx); len(events) > 0 {
			return events
		}
		if !e.cs.Def.Position.ReverseOnOpposite {
			return nil
		}
	}
	active := e.active(st, idx, MarketClosedAt(in.TimeMS/1000, e.cs.Def.Timeframe))
	if st.Position == nil && (!allowEntry || !active) {
		st.ResetArmed()
		return nil
	}
	return e.entryEvents(st, nil, idx, allowEntry && active, views)
}

// ProtectTrade can run without advancing event windows after a continuity loss.
// Only an existing position can be affected. Never derive an entry from a gap.
func (e *Engine) ProtectTrade(st *State, ev *Evaluator, idx int, in MarketEvent) []Event {
	pos := st.Position
	if pos == nil || !e.cs.Def.Exits.Intrabar || in.Type != TriggerTrade || in.Price <= 0 || !formulaFinite(in.Price) ||
		in.Symbol != "" && marketSymbol(in.Symbol) != marketSymbol(st.Symbol) {
		return nil
	}
	opened := max(pos.EntryTime*1000, pos.EntryTimeMS)
	if in.TimeMS < opened || in.TimeMS == opened && !in.orderedAfterEntry {
		return nil
	}
	tf := e.cs.Def.Timeframe
	if idx >= len(ev.Candles) || idx >= 0 && ev.Candles[idx].TS+int64(IntervalMinutes(tf))*60 != MarketClosedAt(in.TimeMS/1000, tf) {
		idx = -1
	}
	pos.observePrice(in.Price, in.Price)
	if reason, detail := e.priceExit(ev, idx, pos, in.Price); reason != "" {
		st.ResetArmed()
		return []Event{{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: reason,
			Detail: detail, Index: idx, Time: in.TimeMS / 1000, TimeMS: in.TimeMS, Price: in.Price}}
	}
	return nil
}

func (e *Engine) sampleEvent(st *State, ev *Evaluator, idx int, in MarketEvent) *Evaluator {
	main := e.cs.Def.Timeframe
	if in.Type == TriggerBarClose && in.Timeframe == "" {
		in.Timeframe = main
	}
	key := eventKey{in.Type, in.Timeframe, in.Model}
	plan, used := e.cs.eventWindows[key]
	if !used || in.TimeMS <= 0 || idx < -1 || idx >= len(ev.Candles) ||
		in.Symbol != "" && marketSymbol(in.Symbol) != marketSymbol(st.Symbol) ||
		!formulaFinite(in.Volume) || in.Volume < 0 || in.Value != nil && !formulaFinite(*in.Value) {
		return nil
	}
	if requiresEventValue(in.Type) && !validEventValue(in) {
		ev.warn("成交、资金费率或持仓变化事件缺少有效数值")
		return nil
	}
	if pos := st.Position; pos != nil {
		opened := max(pos.EntryTime*1000, pos.EntryTimeMS)
		if in.TimeMS < opened || in.TimeMS == opened && !in.orderedAfterEntry && in.Type != TriggerFill && in.Type != TriggerPosition {
			return nil
		}
	}
	frame := eventFrame{owner: ev, input: in, idx: idx, mainIdx: idx}
	// 每次求值使用独立视图。输入的指标缓存可复用，不能让事件时钟泄露到下一次收盘。
	view := *ev
	view.position, view.event = st.Position, &frame
	if in.Type == TriggerBarClose {
		bars := in.Candles
		if len(bars) == 0 && in.Timeframe == main {
			bars = ev.Candles[:idx+1]
		}
		series, i := ev.clockSeries(in, bars)
		if series == nil {
			view.warn("事件缺少本周期连续、完整的收盘 K 线")
			return nil
		}
		frame.idx = i
		frame.input.Price = series.Candles[i].Close
		view.Candles, view.cache, view.derived = series.Candles, series.cache, series.derived
	} else {
		if in.Price <= 0 || !formulaFinite(in.Price) {
			return nil
		}
		if idx >= 0 && ev.Candles[idx].TS+int64(IntervalMinutes(main))*60 != MarketClosedAt(in.TimeMS/1000, main) {
			// 只使依赖主周期的读取未知。盘口价格和有效的其他行情引用仍可求值。
			frame.idx = -1
		}
	}
	if st.streams == nil {
		st.streams = make(map[eventKey]*eventStream)
	}
	if st.streams[key] == nil || st.streams[key].plan != plan {
		st.streams[key] = &eventStream{plan: plan, rules: make(map[string]*eventRule)}
	}
	frame.stream = st.streams[key]
	if in.Type == TriggerBarClose && frame.stream.lastMS > 0 && in.TimeMS-frame.stream.lastMS > int64(IntervalMinutes(in.Timeframe))*60000 {
		st.resetStream(frame.stream)
	}
	if !frame.stream.accept(in) {
		return nil
	}
	// 前台、后台和回放使用相同的变化语义。按来源去重后再更新基线，
	// 旧快照不能改变下一笔的比较值。首笔费率只为边沿和连续观察提供基线。
	baseline := false
	if in.Type == TriggerFunding || in.Type == TriggerPosition {
		if frame.stream.haveValue && frame.stream.value == *in.Value {
			return nil
		}
		baseline = in.Type == TriggerFunding && !frame.stream.haveValue
		frame.stream.value, frame.stream.haveValue = *in.Value, true
	}
	if plan.ms > 0 {
		frame.stream.window.push(in, plan)
	}
	if st.Position != nil && in.Type == TriggerTrade {
		st.Position.observePrice(in.Price, in.Price)
	}
	// 先采样所有匹配规则，包括持仓期和冷却期。低优先级规则不可积存旧边沿。
	for i := range e.cs.Entry {
		r := &e.cs.Entry[i]
		if t := r.Rule.Trigger; t != nil && t.key(main) == key {
			// Restore the last signal before evaluating cooldown() itself.
			// Edge and observation history still warm up from new inputs.
			if last := st.signalMS[r.Rule.ID]; last > 0 && frame.stream.rules[r.Rule.ID] == nil {
				frame.stream.rules[r.Rule.ID] = &eventRule{lastSignal: last}
			}
			frame.sample(&view, r.Rule.ID, t, r.When, r.Expr)
			// 时间窗口按每次匹配事件采样。主周期只限制阶段推进，
			// 不能漏掉等待期间的反例，也不提前执行其他确认条件。
			if frame.rule.lastEval == in.TimeMS {
				for _, ce := range r.stageObservers {
					ce.evaluate(&formulaFrame{ev: &view, idx: frame.idx}, true)
				}
			}
		}
	}
	if pos := st.Position; pos != nil {
		t := e.cs.Def.Exits.Trigger
		frame.exit = t != nil && t.key(main) == key && frame.sample(&view, "", t, e.cs.ExitCond, e.cs.ExitExpr)
	}
	if baseline {
		return nil
	}
	return &view
}

func (f *eventFrame) sample(ev *Evaluator, id string, t *Trigger, cc *CompiledCondition, ce *compiledExpr) bool {
	r := f.stream.rules[id]
	if r == nil {
		r = &eventRule{}
		f.stream.rules[id] = r
	}
	f.rule = r
	if r.warmFrom < 0 {
		r.warmFrom = f.input.TimeMS
	}
	if t.Type == TriggerTimer && r.lastEval > 0 && f.input.TimeMS-r.lastEval < int64(t.EverySec)*1000 {
		r.hit = false
		return false
	}
	r.lastEval = f.input.TimeMS
	var hit, valid bool
	if cc != nil {
		hit, valid, _ = ev.evalTree(cc, f.idx)
	} else {
		hit, valid = ev.evalExpr(ce, f.idx)
	}
	if t.ProfitOnly {
		p := ev.position
		hit = hit && pnlPctOf(p.Side, p.EntryPrice, f.input.Price) > 0
	}
	rising := t.Edge == "rising" || t.Edge == "" && (t.Type == TriggerTrade || t.Type == TriggerMark)
	r.hit = valid && hit && (!rising || r.wasFalse)
	r.wasFalse = valid && !hit
	return r.hit
}
