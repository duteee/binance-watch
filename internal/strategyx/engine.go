package strategyx

import (
	"fmt"
	"math"
	"sort"
)

// State 单（策略×币种）评估状态。绑定于一条单调增长的 K 线序列（bar 下标稳定）；
// 实盘 Runner 自维护每键窗口，回测用整段历史，二者一致。
// 空仓和持仓反手共用入场观察状态。持仓时 Phase 始终为 IN_POSITION。
type State struct {
	streams  map[eventKey]*eventStream
	signalMS map[string]int64 // absolute cooldown clocks survive a workflow restart
	bound    *Strategy
	Memory   WorkflowMemory
	trace    *ExecutionReport // 仅绑定回测结果，不保留实盘行情
	Symbol   string
	// Position 已确认持仓（由执行方在成交后 ConfirmEntry 写入；Step 本身不写）。
	Position       *PosState
	Armed          *ArmedState // 按规则优先级排列的观察期，首项优先级最高
	ActivatedIdx   int
	ActiveUntilIdx int
	ActivatedAt    int64
	ActivatedPrice float64
	LastEvalIdx    int
	lastEvalTime   int64
	RuleLastIdx    map[string]int // ruleID → 最近产出入场事件的 bar 下标（冷却判定）
	LastEntryIdx   int
}

// Phase 返回当前有限状态机所处阶段：IN_POSITION / ARMED / ACTIVE / IDLE。
func (s *State) Phase() string {
	if s.Position != nil {
		return "IN_POSITION"
	}
	if s.Armed != nil {
		return "ARMED"
	}
	if s.ActiveUntilIdx >= 0 && s.LastEvalIdx <= s.ActiveUntilIdx {
		return "ACTIVE"
	}
	return "IDLE"
}

func NewState(symbol string) *State {
	return &State{
		Symbol: symbol, RuleLastIdx: map[string]int{}, LastEntryIdx: -1 << 30,
		ActivatedIdx: -1, ActiveUntilIdx: -1, LastEvalIdx: -1,
	}
}

// PosState 已确认持仓的策略侧账本。成交价和实际减仓由执行方确认。
type PosState struct {
	ScaleInCount   int     // 仅按已成交档位推进
	Reduced        bool    // 任何减仓成交后不再补回
	RiskLimitPct   float64 // 定仓时允许的最大不利价格变动，按当前均价计算
	Side           string
	RuleID         string
	EntryIdx       int
	EntryTime      int64 // 秒
	EntryTimeMS    int64 // 事件先后顺序以毫秒为准
	EntryPrice     float64
	Peak           float64      // 入场后最高 bar 高点
	Trough         float64      // 入场后最低 bar 低点
	ScaleOutDone   map[int]bool // 已发出减仓意图，失败可回滚，按 exits.scaleOut 下标
	ScaleOutFilled map[int]bool // 执行方已确认成交的档位，按 exits.scaleOut 下标
}

// ConfirmEntry 成交确认后登记持仓（回测在成交 bar 开盘、实盘在信号 bar 收盘后市价成交时调用）。
func (s *State) ConfirmEntry(side, ruleID string, idx int, ts int64, price float64) {
	s.ResetArmed()
	s.recordEntry(ruleID)
	for _, stream := range s.streams {
		delete(stream.rules, "")
	}
	s.Position = &PosState{
		Side: side, RuleID: ruleID, EntryIdx: idx, EntryTime: ts, EntryTimeMS: ts * 1000, EntryPrice: price,
		Peak: price, Trough: price, ScaleOutDone: map[int]bool{}, ScaleOutFilled: map[int]bool{},
	}
	s.LastEntryIdx = idx
}

// ConfirmExit 离场成交后清仓。
func (s *State) ConfirmExit() {
	s.ConfirmExitAt(0)
}

// ConfirmExitAt records the first moment a flat-state decision may be made.
// A delayed input from another stream must not trade on a future state.
func (s *State) ConfirmExitAt(ms int64) {
	if s.bound != nil {
		s.Memory.ChangedAtMS = max(s.Memory.ChangedAtMS, ms)
	}
	if s.bound != nil && s.bound.Workflow != nil && s.bound.Workflow.OnExit != "" {
		s.Memory.Current = s.bound.Workflow.OnExit
	}
	s.Position = nil
	s.ResetArmed()
}

// Event 状态机产出的交易意图（成交由执行方完成，价格口径见各执行方）。
type Event struct {
	undo             *reverseCooldown
	Kind             string  `json:"kind"` // entry | exit | scaleOut | add
	Side             string  `json:"side"`
	RuleID           string  `json:"ruleId,omitempty"`
	RuleName         string  `json:"ruleName,omitempty"`
	Reason           string  `json:"reason"`
	Detail           string  `json:"detail,omitempty"`
	Index            int     `json:"index"`
	Time             int64   `json:"time"`
	TimeMS           int64   `json:"timeMs,omitempty"`
	TriggerTimeframe string  `json:"-"`               // 显式收盘触发周期，用于记录对应周期的指标快照。
	Price            float64 `json:"price"`           // 信号根收盘价（提示价）
	AtPct            float64 `json:"atPct,omitempty"` // scaleOut 档位
	Fraction         float64 `json:"fraction,omitempty"`
	ScaleOutIdx      int     `json:"-"` // exits.scaleOut 下标（实盘失败回滚用）
	ScaleInIdx       int     `json:"-"` // position.scaleIn 下标
}

// SideZh 返回方向的中文简称（多 / 空）。
func SideZh(side string) string {
	if side == SideShort {
		return "空"
	}
	return "多"
}

// ExitReasonLabel 将原因码转为带方向的中文可读说明（回测、实盘与复盘台账共用）。
func ExitReasonLabel(reason, side string) string {
	s := SideZh(side)
	switch reason {
	case ReasonStopLoss:
		return "触发止损平" + s
	case ReasonTakeProfit:
		return "触发止盈平" + s
	case ReasonTrailing:
		return "移动止盈平" + s
	case ReasonTimeStop:
		return "时间止损平" + s
	case ReasonSignalExit:
		return "满足策略退出条件平" + s
	case ReasonReverse:
		return "触发反向信号平" + s + "并反手"
	case ReasonScaleOut:
		return "分批止盈平" + s
	case ReasonScaleIn:
		return "分批加仓" + s
	case ReasonEndOfData:
		return "区间结束强平" + s
	case ReasonSignal:
		return "策略信号开" + s
	case ReasonActivation:
		return "入池当场开" + s
	default:
		return reason
	}
}

func ruleDisplayName(rule CompiledRule) string {
	if rule.Rule.Name != "" {
		return rule.Rule.Name
	}
	return rule.Rule.ID
}

// SortEntryByPriority 编译后将入场规则按 priority 降序稳定排序（同优先级保持定义序）。
func (cs *CompiledStrategy) SortEntryByPriority() {
	sort.SliceStable(cs.Entry, func(i, j int) bool {
		return cs.Entry[i].Rule.Priority > cs.Entry[j].Rule.Priority
	})
}

// Engine 评估状态机：纯决策逻辑（无 IO）。Step 消费当前已收盘 bar[idx] 与其上下文，
// 产出交易事件。持仓的建立/清除由执行方经 ConfirmEntry/ConfirmExit 完成。
// 发出事件即消耗本轮确认，执行失败后也不能复用旧观察期直接开仓。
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
	// 例如 5 分钟周期上的 6 分钟冷却，要等两根收盘才能再次触发。
	return 1 + (rule.CooldownMin-1)/mins
}

func evalCondPair(ev *Evaluator, cc *CompiledCondition, ce *compiledExpr, idx int) bool {
	if cc != nil {
		hit, _ := ev.Eval(cc, idx)
		return hit
	}
	hit, valid := ev.evalExpr(ce, idx)
	return valid && hit
}

func barDirectionSide(ev *Evaluator, idx int) string {
	bar := ev.Candles[idx]
	if bar.Close > bar.Open {
		return SideLong
	}
	if bar.Close < bar.Open {
		return SideShort
	}
	if idx > 0 && bar.Close < ev.Candles[idx-1].Close {
		return SideShort
	}
	return SideLong
}

// evalActivation 判定当前 bar 是否触发入池：统一模式返回 (hit, "")；分多空条件模式返回 (hit, 匹配方向)。
func (e *Engine) evalActivation(ev *Evaluator, idx int) (bool, string) {
	if e.cs.ActivationCond != nil || e.cs.ActivationExpr != nil {
		return evalCondPair(ev, e.cs.ActivationCond, e.cs.ActivationExpr, idx), ""
	}
	hitL := evalCondPair(ev, e.cs.ActivationLongCond, e.cs.ActivationLongExpr, idx)
	hitS := evalCondPair(ev, e.cs.ActivationShortCond, e.cs.ActivationShortExpr, idx)
	switch {
	case hitL && !hitS:
		return true, SideLong
	case hitS && !hitL:
		return true, SideShort
	case hitL && hitS:
		return true, barDirectionSide(ev, idx)
	default:
		return false, ""
	}
}

func (e *Engine) activationEntrySide(ev *Evaluator, idx int, splitMatchSide string) string {
	if e.cs.Def.Activation == nil {
		return ""
	}
	if splitMatchSide != "" {
		if e.cs.Def.Activation.EntrySide == ActivationEntryNone {
			return ""
		}
		return splitMatchSide
	}
	switch e.cs.Def.Activation.EntrySide {
	case SideLong:
		return SideLong
	case SideShort:
		return SideShort
	case ActivationEntryAuto:
		return barDirectionSide(ev, idx)
	default:
		return ""
	}
}

// Step 对已收盘 bar[idx] 作出至多一组事件，调用方未施加额外入场限制。
func (e *Engine) Step(st *State, ev *Evaluator, idx int) []Event {
	return e.StepWithEligibility(st, ev, idx, true)
}

// StepWithEligibility 在仅跟踪等情形下继续处理已有持仓，禁止开仓和反手开新仓。判定顺序：
// 1) 若配了动态异动激活（Activation），先判定是否进入/续期活跃目标池；
// 2) 持仓中 → 硬退出（止损→止盈→移动→时间→信号退出）→ 反手（若已过活跃期且需反手则只平不开）→ 分批止盈；
// 3) 若刚从休眠首次入池且配置了「入池当场开仓（统一方向或分多空匹配方向）」，立即产生开仓事件；
// 4) 空仓且允许入场时，与反手一样逐条推进观察期，按优先级取第一条已完成全部确认的规则。
// closes 只接收与主周期同一边界的显式收盘，同一时刻仅产生一组意图。
func (e *Engine) StepWithEligibility(st *State, ev *Evaluator, idx int, allowEntry bool, closes ...MarketEvent) []Event {
	if idx < 0 || idx >= len(ev.Candles) || idx <= st.LastEvalIdx {
		return nil
	}
	bar := ev.Candles[idx]
	if st.Armed != nil && st.LastEvalIdx >= 0 && (bar.TS != 0 || st.lastEvalTime != 0) {
		period := int64(IntervalMinutes(e.cs.Def.Timeframe)) * 60
		if bar.TS-st.lastEvalTime != int64(idx-st.LastEvalIdx)*period {
			st.ResetArmed()
			ev.warn("K 线时间不连续，已取消未完成的入场确认")
		}
	}
	st.LastEvalIdx, st.lastEvalTime = idx, bar.TS

	st.BindWorkflow(e.cs.Def)
	pos := st.Position
	ev.position = pos
	if pos != nil {
		// 盘中开仓时整根高低点可能发生在成交前。仅完整持有的周期可以使用高低点。
		if bar.TS*1000 < max(pos.EntryTimeMS, pos.EntryTime*1000) {
			pos.observePrice(bar.Close, bar.Close)
		} else {
			pos.observePrice(bar.High, bar.Low)
		}
	}
	endMS := (bar.TS + int64(IntervalMinutes(e.cs.Def.Timeframe))*60) * 1000
	if pos == nil && endMS < st.Memory.ChangedAtMS {
		return nil
	}
	views := e.closeViews(st, ev, idx, endMS, closes)
	if !allowEntry && pos == nil {
		st.ResetArmed()
		return nil
	}
	newlyActivated, actMatchSide := e.activate(st, ev, idx, endMS/1000)
	isActive := e.active(st, idx, endMS/1000)

	if pos == nil {
		if !isActive || newlyActivated {
			st.ResetArmed() // 观察期不能跨越两次独立的入池
		}
		if !isActive {
			return nil
		}
		if newlyActivated {
			if actSide := e.activationEntrySide(ev, idx, actMatchSide); actSide != "" {
				st.LastEntryIdx = idx
				rName := "入池当场开" + SideZh(actSide)
				return []Event{{
					Kind: "entry", Side: actSide, RuleID: ActivationRuleID, RuleName: rName,
					Reason: ReasonActivation, Detail: "入池异动触发当场开" + SideZh(actSide),
					Index: idx, Time: bar.TS, Price: bar.Close,
				}}
			}
		}
		if events, taken := e.workflowAction(st, ev, idx); taken {
			return events
		}
		return e.entryEvents(st, ev, idx, isActive, views)
	}

	exits := e.cs.Def.Exits

	// 硬退出（止损优先于止盈/反手，避免新信号掩盖风险敞口）。
	if reason, detail := e.hardExit(ev, idx, pos); reason != "" {
		st.ResetArmed()
		return []Event{{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: reason, Detail: detail, Index: idx, Time: bar.TS, Price: bar.Close}}
	}
	if events := views.signalExit(st, idx); len(events) > 0 {
		return events
	}
	if events, taken := e.workflowAction(st, ev, idx); taken {
		return events
	}

	if e.cs.Def.Position.ReverseOnOpposite {
		if events := e.entryEvents(st, ev, idx, isActive && allowEntry, views); len(events) > 0 {
			return events
		}
	} else {
		st.ResetArmed()
	}

	// 分批止盈（多档可同bar触发多档）。
	var scaleEvents []Event
	for i, so := range exits.ScaleOut {
		if !pos.ScaleOutDone[i] && !pos.ScaleOutFilled[i] && GainReached(pos.Side, pos.EntryPrice, bar.Close, so.AtPct) {
			pos.ScaleOutDone[i] = true
			scaleEvents = append(scaleEvents, Event{
				Kind: "scaleOut", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonScaleOut,
				Detail: fmt.Sprintf("第%d档分批止盈平%s（浮盈≥%.2f%%，减仓%.0f%%）", i+1, SideZh(pos.Side), so.AtPct, so.Fraction*100),
				Index:  idx, Time: bar.TS, Price: bar.Close, AtPct: so.AtPct, Fraction: so.Fraction, ScaleOutIdx: i,
			})
		}
	}
	if len(scaleEvents) > 0 {
		return scaleEvents
	}
	if allowEntry && isActive && st.Armed == nil {
		return e.cs.Def.Position.nextAddition(pos, idx, bar.TS, bar.Close)
	}
	return nil
}

func (p *PosState) observePrice(high, low float64) {
	p.Peak = max(p.Peak, high)
	if p.Trough == 0 || low < p.Trough {
		p.Trough = low
	}
}

// hardExit 依次判定止损/止盈/移动止损/时间止损/信号退出，返回第一命中原因码与中文明细（无则空）。
func (e *Engine) hardExit(ev *Evaluator, idx int, pos *PosState) (string, string) {
	if reason, detail := e.priceExit(ev, idx, pos, ev.Candles[idx].Close); reason != "" {
		return reason, detail
	}
	return e.closeExit(ev, idx, pos)
}

func (e *Engine) priceExit(ev *Evaluator, idx int, pos *PosState, price float64) (string, string) {
	exits := e.cs.Def.Exits
	sZh := SideZh(pos.Side)

	if pos.RiskLimitPct > 0 && moveReached(pos.Side == SideLong, pos.EntryPrice, price, pos.RiskLimitPct) {
		return ReasonStopLoss, fmt.Sprintf("触发入场风险预算止损平%s（逆向变动达 %g%%）", sZh, pos.RiskLimitPct)
	}
	if exits.StopLoss != nil && priceRuleHit(ev, idx, pos, price, exits.StopLoss, true) {
		if exits.StopLoss.Mode == "atr" {
			return ReasonStopLoss, fmt.Sprintf("触发ATR止损平%s（不利波动≥%.2f×ATR）", sZh, exits.StopLoss.Value)
		}
		return ReasonStopLoss, fmt.Sprintf("触发止损平%s（亏损达%.2f%%）", sZh, exits.StopLoss.Value)
	}
	if exits.TakeProfit != nil && priceRuleHit(ev, idx, pos, price, exits.TakeProfit, false) {
		if exits.TakeProfit.Mode == "atr" {
			return ReasonTakeProfit, fmt.Sprintf("触发ATR止盈平%s（有利波动≥%.2f×ATR）", sZh, exits.TakeProfit.Value)
		}
		return ReasonTakeProfit, fmt.Sprintf("触发止盈平%s（盈利达%.2f%%）", sZh, exits.TakeProfit.Value)
	}
	if exits.Trailing != nil && trailingHit(pos, price, exits.Trailing) {
		if exits.Trailing.ActivationPct > 0 {
			return ReasonTrailing, fmt.Sprintf("触发移动止盈平%s（盈利达%.2f%%后回撤≥%.2f%%）", sZh, exits.Trailing.ActivationPct, exits.Trailing.RetracePct)
		}
		return ReasonTrailing, fmt.Sprintf("触发移动止盈平%s（自极值回撤≥%.2f%%）", sZh, exits.Trailing.RetracePct)
	}
	return "", ""
}

func (e *Engine) closeExit(ev *Evaluator, idx int, pos *PosState) (string, string) {
	exits := e.cs.Def.Exits
	sZh := SideZh(pos.Side)
	if exits.TimeStop != nil && exits.TimeStop.Bars > 0 && idx-pos.EntryIdx >= exits.TimeStop.Bars {
		return ReasonTimeStop, fmt.Sprintf("时间止损平%s（持仓满%d根K线）", sZh, exits.TimeStop.Bars)
	}
	if exits.Trigger != nil {
		return "", ""
	}
	if e.cs.ExitCond != nil {
		if hit, _ := ev.Eval(e.cs.ExitCond, idx); hit {
			return ReasonSignalExit, "满足策略退出条件平" + sZh
		}
	} else if e.cs.ExitExpr != nil {
		if hit, valid := ev.evalExpr(e.cs.ExitExpr, idx); valid && hit {
			return ReasonSignalExit, "满足策略退出表达式平" + sZh
		}
	}
	return "", ""
}

// priceRuleHit 价位规则判定：percent 按浮盈% ；atr 按方向化距离 ≥ 倍数×ATR(14)
// （止损看不利方向距离、止盈看有利方向距离，取反即得，绝不可用绝对值混淆方向）。
func priceRuleHit(ev *Evaluator, idx int, pos *PosState, price float64, rule *PriceRule, isStop bool) bool {
	if rule.Mode == "atr" {
		if idx < 0 {
			return false
		}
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
	return moveReached((pos.Side == SideShort) != isStop, pos.EntryPrice, price, rule.Value)
}

// GainReached uses the same decimal boundary for signals and order validation.
func GainReached(side string, entry, price, threshold float64) bool {
	return moveReached(side == SideShort, entry, price, threshold)
}

func moveReached(down bool, base, price, threshold float64) bool {
	if base <= 0 || price <= 0 || !formulaFinite(price) || !formulaFinite(base) {
		return false
	}
	move := (price - base) / base * 100
	if math.Abs(math.Abs(move)-threshold) <= math.Ldexp(max(100, threshold), -49) {
		move = eventChangePct(price, base)
	}
	if down {
		return -move >= threshold
	}
	return move >= threshold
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
		return moveReached(true, pos.EntryPrice, pos.Trough, t.ActivationPct) && moveReached(false, pos.Trough, price, t.RetracePct)
	}
	if pos.Peak <= 0 {
		return false
	}
	return moveReached(false, pos.EntryPrice, pos.Peak, t.ActivationPct) && moveReached(true, pos.Peak, price, t.RetracePct)
}
