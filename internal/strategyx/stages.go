package strategyx

import "fmt"

// ArmedState 当前等待的一次确认。ArmedIdx 是前一步命中的下标，
// 默认窗口是 (ArmedIdx, ExpireIdx]。event 允许同根内的后续观察，每步重算期限。
type ArmedState struct {
	RuleID     string
	Side       string
	ArmedIdx   int
	ExpireIdx  int
	StageIdx   int // 从 0 开始，若设置了原有 Confirm 则它占第 0 项
	StageCount int
	StageName  string
	armedClose int64 // 事件所在主周期的起点，不随行情缓冲裁剪而变化
	next       *ArmedState
}

// Next 按优先级访问同一会话中其他正在等待的规则。
func (a *ArmedState) Next() *ArmedState { return a.next }

// Description 实盘审计和回测标注共用的观察期说明。
func (a *ArmedState) Description() string {
	name := a.StageName
	if name != "" {
		name = "「" + name + "」"
	}
	return fmt.Sprintf("规则「%s」观察开%s，等待确认 %d/%d%s（%d 根 K 线内）",
		a.RuleID, SideZh(a.Side), a.StageIdx+1, a.StageCount, name, a.ExpireIdx-a.ArmedIdx)
}

// ResetArmed 在持仓、策略定义或入场资格发生变化时使全部观察期失效。
func (s *State) ResetArmed() { s.Armed = nil }

// ShiftArmed 同步滚动窗口裁剪。负 ArmedIdx 表示前一步在窗口开始之前完成。
func (s *State) ShiftArmed(dropped int) {
	for a := s.Armed; a != nil; a = a.next {
		a.ArmedIdx -= dropped
		a.ExpireIdx -= dropped
	}
}

// confirmation 将原有二次确认视为首项，不改写定义或复制整组阶段。
// 返回指定阶段和总数，下标等于总数表示全部完成。
func (r *CompiledRule) confirmation(i int) (CompiledStage, int) {
	n := len(r.Stages)
	if r.Confirm != nil || r.ConfirmExpr != nil {
		n++
		if i == 0 {
			return CompiledStage{
				Stage: EntryStage{Name: "二次确认", WithinBars: r.Rule.ConfirmWithinBars},
				When:  r.Confirm, Expr: r.ConfirmExpr,
			}, n
		}
		i--
	}
	if i < 0 || i >= len(r.Stages) {
		return CompiledStage{}, n
	}
	return r.Stages[i], n
}

// advanceRule 每次已去重、已通过定时间隔的观察至多命中一步。
// 观察中不反复检查初始条件以延长窗口。
func (e *Engine) advanceRule(st *State, ev *Evaluator, idx int, r *CompiledRule, a *ArmedState) (*ArmedState, bool) {
	next := 0
	byEvent := ev.event != nil && r.Rule.ConfirmClock == "event"
	var closeAt int64
	if byEvent {
		tf := e.cs.Def.Timeframe
		closeAt = MarketClosedAt(ev.event.input.TimeMS/1000, tf)
		// 缺少新主图数据时，下标可能停在旧值（甚至一直为 -1）。
		// 匹配的盘中事件仍要遵守主周期窗口的截止边界。
		if a != nil && (closeAt-a.armedClose)/(int64(IntervalMinutes(tf))*60) > int64(a.ExpireIdx-a.ArmedIdx) {
			a = nil
		}
	}
	if a != nil && idx <= a.ExpireIdx {
		stage, count := r.confirmation(a.StageIdx)
		if a.Side != r.Rule.Side || a.StageCount != count || a.StageIdx < 0 || a.StageIdx >= count {
			return nil, false
		}
		evalIdx := idx
		if ev.event != nil {
			evalIdx = ev.event.idx
		}
		if idx < a.ArmedIdx || idx == a.ArmedIdx && !byEvent || !evalCondPair(ev, stage.When, stage.Expr, evalIdx) {
			return a, false
		}
		next = a.StageIdx + 1
	} else if f := ev.event; f != nil {
		if !f.rule.hit || f.rule.lastSignal > 0 && (f.input.TimeMS-f.rule.lastSignal)/60000 < int64(r.Rule.CooldownMin) {
			return nil, false
		}
	} else {
		if last := st.signalMS[r.Rule.ID]; last > 0 {
			// Both endpoints are primary closes. The first eligible close
			// rounds the configured duration up to a full candle.
			if (st.primaryCloseMS(ev, idx)-last)/60000 < int64(r.Rule.CooldownMin) {
				return nil, false
			}
		} else if last, ok := st.RuleLastIdx[r.Rule.ID]; ok && idx-last < e.cooldownBars(r.Rule) {
			return nil, false
		}
		if !evalCondPair(ev, r.When, r.Expr, idx) {
			return nil, false
		}
	}
	stage, count := r.confirmation(next)
	if next == count {
		return nil, true
	}
	return &ArmedState{
		RuleID: r.Rule.ID, Side: r.Rule.Side, ArmedIdx: idx, ExpireIdx: idx + stage.Stage.WithinBars,
		StageIdx: next, StageCount: count, StageName: stage.Stage.Name, armedClose: closeAt,
	}, false
}

func (views eventViews) ruleView(primary *Evaluator, rule *EntryRule) *Evaluator {
	if rule.Trigger == nil {
		return primary
	}
	for _, view := range views {
		f := view.event
		if sample := f.stream.rules[rule.ID]; sample != nil && sample.lastEval == f.input.TimeMS {
			f.rule = sample
			return view
		}
	}
	return nil
}

// entryEvents 观察期和规则都按编译后的稳定优先级排列，一次遍历即可合并。
// 未完成的规则不阻塞其他规则。任一规则完成就消耗全部观察期，拒单也不重用。
func (e *Engine) entryEvents(st *State, primary *Evaluator, idx int, active bool, views eventViews) []Event {
	pending := st.Armed
	st.ResetArmed()
	tail := &st.Armed
	for i := range e.cs.Entry {
		r := &e.cs.Entry[i]
		var current *ArmedState
		if pending != nil && pending.RuleID == r.Rule.ID {
			current, pending = pending, pending.next
		}
		if st.Position != nil && r.Rule.Side == st.Position.Side || !e.allowedRoute(st, r) {
			continue
		}
		wait, ready := current, false
		ev := views.ruleView(primary, &r.Rule)
		if ev != nil {
			wait, ready = e.advanceRule(st, ev, idx, r, current)
		}
		if wait != nil && idx > wait.ExpireIdx {
			wait = nil
		}
		if ready {
			st.ResetArmed()
			return signalEvents(st, ev, idx, r, current != nil, active)
		}
		if wait != nil {
			wait.next = nil
			*tail = wait
			tail = &wait.next
		}
	}
	return nil
}

// 仅反手信号需要撤销冷却。用相对距离兼容期间发生的行情窗口裁剪。
type reverseCooldown struct {
	entryAgo, ruleAgo int
	hadRule           bool
	previousMS        int64
}

func (st *State) primaryCloseMS(ev *Evaluator, idx int) int64 {
	return (ev.Candles[idx].TS + int64(IntervalMinutes(st.bound.Timeframe))*60) * 1000
}

// RollbackReverse 仅在原持仓未完全平掉、反向开仓根本没有提交时调用。
// 实盘和受流动性限制的回测都不复用已经消耗的交叉或确认。
func (st *State) RollbackReverse(entry Event) {
	prior := entry.undo
	idx, ok := st.RuleLastIdx[entry.RuleID]
	if prior == nil || !ok || entry.Kind != "entry" {
		return
	}
	if prior.hadRule {
		st.RuleLastIdx[entry.RuleID] = idx - prior.ruleAgo
	} else {
		delete(st.RuleLastIdx, entry.RuleID)
	}
	st.LastEntryIdx = idx - prior.entryAgo
	if prior.previousMS > 0 {
		st.signalMS[entry.RuleID] = prior.previousMS
	} else {
		delete(st.signalMS, entry.RuleID)
	}
	st.RollbackEventCooldown(entry)
}

// signalEvents 仅完成全部确认后才可能反手。活跃期结束只平仓，不记入场冷却。
func signalEvents(st *State, ev *Evaluator, idx int, r *CompiledRule, confirmed, active bool) []Event {
	var ts, ms int64
	var price float64
	var clock string
	if f := ev.event; f != nil {
		ts, ms, price = f.input.TimeMS/1000, f.input.TimeMS, f.input.Price
		clock = f.input.Timeframe
	} else {
		ts, price = ev.Candles[idx].TS, ev.Candles[idx].Close
	}
	name, side := ruleDisplayName(*r), r.Rule.Side
	prefix := "触发规则"
	if confirmed {
		prefix = "观察期确认"
	}
	var events []Event
	var undo *reverseCooldown
	if pos := st.Position; pos != nil {
		exit := Event{
			Kind: "exit", Side: pos.Side, RuleID: pos.RuleID,
			Index: idx, Time: ts, TimeMS: ms, Price: price, TriggerTimeframe: clock,
		}
		if !active {
			exit.Reason = ReasonSignalExit
			exit.Detail = fmt.Sprintf("触发反向规则「%s」平%s（当前不可开仓，不反手）", name, SideZh(pos.Side))
			return []Event{exit}
		}
		exit.Reason = ReasonReverse
		exit.Detail = fmt.Sprintf("触发反向规则「%s」平%s并反手开%s", name, SideZh(pos.Side), SideZh(side))
		events = append(events, exit)
		last, ok := st.RuleLastIdx[r.Rule.ID]
		undo = &reverseCooldown{entryAgo: idx - st.LastEntryIdx, ruleAgo: idx - last, hadRule: ok, previousMS: st.signalMS[r.Rule.ID]}
		prefix = "反手信号"
	}
	st.RuleLastIdx[r.Rule.ID] = idx
	if st.bound != nil && (r.Rule.CooldownMin > 0 || ev.event != nil) {
		if st.signalMS == nil {
			st.signalMS = make(map[string]int64)
		}
		at := ms
		if ev.event == nil {
			at = st.primaryCloseMS(ev, idx)
		}
		st.signalMS[r.Rule.ID] = at
	}
	if ev.event != nil {
		ev.event.rule.priorSignal = ev.event.rule.lastSignal
		ev.event.rule.lastSignal = ms
	}
	st.LastEntryIdx = idx
	return append(events, Event{
		Kind: "entry", Side: side, RuleID: r.Rule.ID, RuleName: name, undo: undo,
		Reason: ReasonSignal, Detail: fmt.Sprintf("%s「%s」开%s", prefix, name, SideZh(side)),
		Index: idx, Time: ts, TimeMS: ms, Price: price, TriggerTimeframe: clock,
	})
}
