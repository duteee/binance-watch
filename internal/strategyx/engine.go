package strategyx

import "sort"

// State 单（策略×币种）评估状态。绑定于一条单调增长的 K 线序列（bar 下标稳定）；
// 实盘 Runner 自维护每键窗口，回测用整段历史，二者一致。
type State struct {
	Symbol string
	// Position 已确认持仓（由执行方在成交后 ConfirmEntry 写入；Step 本身不写）。
	Position     *PosState
	RuleLastIdx  map[string]int // ruleID → 最近产出入场事件的 bar 下标（冷却判定）
	LastEntryIdx int
}

func NewState(symbol string) *State {
	return &State{Symbol: symbol, RuleLastIdx: map[string]int{}, LastEntryIdx: -1 << 30}
}

// PosState 已确认持仓的策略侧账本（成交价/峰谷由执行方确认，Step 只读判定）。
type PosState struct {
	Side         string
	RuleID       string
	EntryIdx     int
	EntryTime    int64 // 秒
	EntryPrice   float64
	Peak         float64      // 入场后最高 bar 高点
	Trough       float64      // 入场后最低 bar 低点
	ScaleOutDone map[int]bool // exits.scaleOut 下标
}

// ConfirmEntry 成交确认后登记持仓（回测在成交 bar 开盘、实盘在信号 bar 收盘后市价成交时调用）。
func (s *State) ConfirmEntry(side, ruleID string, idx int, ts int64, price float64) {
	s.Position = &PosState{
		Side: side, RuleID: ruleID, EntryIdx: idx, EntryTime: ts, EntryPrice: price,
		Peak: price, Trough: price, ScaleOutDone: map[int]bool{},
	}
	s.LastEntryIdx = idx
}

// ConfirmExit 离场成交后清仓。
func (s *State) ConfirmExit() { s.Position = nil }

// Event 状态机产出的交易意图（成交由执行方完成，价格口径见各执行方）。
type Event struct {
	Kind     string  `json:"kind"` // entry | exit | scaleOut
	Side     string  `json:"side"`
	RuleID   string  `json:"ruleId,omitempty"`
	Reason   string  `json:"reason"`
	Index    int     `json:"index"`
	Time     int64   `json:"time"`
	Price    float64 `json:"price"`           // 信号根收盘价（提示价）
	AtPct    float64 `json:"atPct,omitempty"` // scaleOut 档位
	Fraction float64 `json:"fraction,omitempty"`
}

// SortEntryByPriority 编译后将入场规则按 priority 降序稳定排序（同优先级保持定义序）。
func (cs *CompiledStrategy) SortEntryByPriority() {
	sort.SliceStable(cs.Entry, func(i, j int) bool {
		return cs.Entry[i].Rule.Priority > cs.Entry[j].Rule.Priority
	})
}

// Engine 评估状态机：纯决策逻辑（无 IO）。Step 消费当前已收盘 bar[idx] 与其上下文，
// 产出交易事件；持仓的建立/清除由执行方经 ConfirmEntry/ConfirmExit 完成，
// 执行失败（如实盘拒单）则状态保持原样，天然回滚。
type Engine struct {
	cs *CompiledStrategy
}

func NewEngine(cs *CompiledStrategy) *Engine { return &Engine{cs: cs} }

func (e *Engine) cooldownBars(rule EntryRule) int {
	if rule.CooldownMin <= 0 {
		return 0
	}
	mins := IntervalMinutes(e.cs.Def.Timeframe)
	if mins <= 0 {
		mins = 1
	}
	bars := rule.CooldownMin / mins
	if bars < 1 {
		bars = 1
	}
	return bars
}

// ruleHit 判定单条入场规则在 idx 是否命中（条件树或表达式），含冷却。
func (e *Engine) ruleHit(st *State, ev *Evaluator, rule CompiledRule, idx int) bool {
	if cd := e.cooldownBars(rule.Rule); cd > 0 {
		if last, ok := st.RuleLastIdx[rule.Rule.ID]; ok && idx-last < cd {
			return false
		}
	}
	if rule.When != nil {
		hit, _ := ev.Eval(rule.When, idx)
		return hit
	}
	if rule.Expr != nil {
		hit, err := rule.Expr.eval(ev, idx)
		return err == nil && hit
	}
	return false
}

// Step 对已收盘 bar[idx] 作出至多一组事件。判定顺序：
// 持仓中 → 硬退出（止损→止盈→移动→时间→信号退出）→ 分批止盈 → 反手；
// 空仓 → 按优先级入场规则首命中。
func (e *Engine) Step(st *State, ev *Evaluator, idx int) []Event {
	if idx < 0 || idx >= len(ev.Candles) {
		return nil
	}
	bar := ev.Candles[idx]
	pos := st.Position

	if pos == nil {
		for _, rule := range e.cs.Entry {
			if !e.ruleHit(st, ev, rule, idx) {
				continue
			}
			st.RuleLastIdx[rule.Rule.ID] = idx
			st.LastEntryIdx = idx
			return []Event{{
				Kind: "entry", Side: rule.Rule.Side, RuleID: rule.Rule.ID,
				Reason: ReasonSignal, Index: idx, Time: bar.TS, Price: bar.Close,
			}}
		}
		return nil
	}

	// 持仓中：先以当前根高低点刷新峰谷（trailing 判定用）。
	if bar.High > pos.Peak {
		pos.Peak = bar.High
	}
	if pos.Trough == 0 || bar.Low < pos.Trough {
		pos.Trough = bar.Low
	}
	pnlPct := pnlPctOf(pos.Side, pos.EntryPrice, bar.Close)
	exits := e.cs.Def.Exits

	// 硬退出（止损优先于止盈/反手，避免新信号掩盖风险敞口）。
	if reason := e.hardExit(ev, idx, pos); reason != "" {
		return []Event{{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: reason, Index: idx, Time: bar.TS, Price: bar.Close}}
	}

	// 反向入场规则命中时的处理（反手产出 exit+entry 两事件）。
	for _, rule := range e.cs.Entry {
		if rule.Rule.Side == pos.Side {
			continue
		}
		if e.ruleHit(st, ev, rule, idx) {
			if e.cs.Def.Position.ReverseOnOpposite {
				st.RuleLastIdx[rule.Rule.ID] = idx
				st.LastEntryIdx = idx
				return []Event{
					{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonReverse, Index: idx, Time: bar.TS, Price: bar.Close},
					{Kind: "entry", Side: rule.Rule.Side, RuleID: rule.Rule.ID, Reason: ReasonSignal, Index: idx, Time: bar.TS, Price: bar.Close},
				}
			}
			break // 反向信号命中但策略配置为不反手：本根不再评估其他退出新信号（硬退出已判）
		}
	}

	// 分批止盈（多档可同bar触发多档）。
	var scaleEvents []Event
	for i, so := range exits.ScaleOut {
		if !pos.ScaleOutDone[i] && pnlPct >= so.AtPct {
			pos.ScaleOutDone[i] = true
			scaleEvents = append(scaleEvents, Event{
				Kind: "scaleOut", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonScaleOut,
				Index: idx, Time: bar.TS, Price: bar.Close, AtPct: so.AtPct, Fraction: so.Fraction,
			})
		}
	}
	if len(scaleEvents) > 0 {
		return scaleEvents
	}
	return nil
}

// hardExit 依次判定止损/止盈/移动止损/时间止损/信号退出，返回第一命中原因（无则空）。
func (e *Engine) hardExit(ev *Evaluator, idx int, pos *PosState) string {
	exits := e.cs.Def.Exits
	bar := ev.Candles[idx]

	if exits.StopLoss != nil && e.priceRuleHit(ev, idx, pos, exits.StopLoss, true) {
		return ReasonStopLoss
	}
	if exits.TakeProfit != nil && e.priceRuleHit(ev, idx, pos, exits.TakeProfit, false) {
		return ReasonTakeProfit
	}
	if exits.Trailing != nil && trailingHit(pos, bar.Close, exits.Trailing) {
		return ReasonTrailing
	}
	if exits.TimeStop != nil && exits.TimeStop.Bars > 0 && idx-pos.EntryIdx >= exits.TimeStop.Bars {
		return ReasonTimeStop
	}
	if e.cs.ExitCond != nil {
		if hit, _ := ev.Eval(e.cs.ExitCond, idx); hit {
			return ReasonSignalExit
		}
	} else if e.cs.ExitExpr != nil {
		if hit, err := e.cs.ExitExpr.eval(ev, idx); err == nil && hit {
			return ReasonSignalExit
		}
	}
	return ""
}

// priceRuleHit 价位规则判定：percent 按浮盈% ；atr 按方向化距离 ≥ 倍数×ATR(14)
// （止损看不利方向距离、止盈看有利方向距离，取反即得，绝不可用绝对值混淆方向）。
func (e *Engine) priceRuleHit(ev *Evaluator, idx int, pos *PosState, rule *PriceRule, isStop bool) bool {
	price := ev.Candles[idx].Close
	if rule.Mode == "atr" {
		atr, ok := ev.valueAt("atr", map[string]float64{"period": 14}, 0, idx)
		if !ok || atr <= 0 {
			return false
		}
		adverse := adverseMove(pos.Side, pos.EntryPrice, price)
		if isStop {
			return adverse >= rule.Value*atr
		}
		return -adverse >= rule.Value*atr
	}
	pnl := pnlPctOf(pos.Side, pos.EntryPrice, price)
	if isStop {
		return pnl <= -rule.Value
	}
	return pnl >= rule.Value
}

// adverseMove 不利方向距离（多头跌为正、空头涨为正）。
func adverseMove(side string, entry, price float64) float64 {
	if side == SideShort {
		return price - entry
	}
	return entry - price
}

func pnlPctOf(side string, entry, price float64) float64 {
	if entry <= 0 {
		return 0
	}
	if side == SideShort {
		return (entry - price) / entry * 100
	}
	return (price - entry) / entry * 100
}

// trailingHit 移动止损：峰值浮盈先达激活阈值，回撤再达阈值离场（与现行 Manager 语义对齐）。
func trailingHit(pos *PosState, price float64, t *Trailing) bool {
	if pos.EntryPrice <= 0 {
		return false
	}
	if pos.Side == SideShort {
		if pos.Trough <= 0 {
			return false
		}
		gainFromLow := (pos.EntryPrice - pos.Trough) / pos.EntryPrice * 100
		rebound := (price - pos.Trough) / pos.Trough * 100
		return gainFromLow >= t.ActivationPct && rebound >= t.RetracePct
	}
	if pos.Peak <= 0 {
		return false
	}
	gainPeak := (pos.Peak - pos.EntryPrice) / pos.EntryPrice * 100
	pullback := (pos.Peak - price) / pos.Peak * 100
	return gainPeak >= t.ActivationPct && pullback >= t.RetracePct
}
