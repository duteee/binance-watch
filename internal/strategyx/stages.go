package strategyx

import "fmt"

// ArmedState 当前等待的一次确认。ArmedIdx 是前一步命中的下标，
// 窗口是 (ArmedIdx, ExpireIdx]，每次推进都从新命中的 bar 重新计时。
type ArmedState struct {
	RuleID     string
	Side       string
	ArmedIdx   int
	ExpireIdx  int
	StageIdx   int // 从 0 开始，若设置了原有 Confirm 则它占第 0 项
	StageCount int
	StageName  string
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

// advanceRule 每条规则每根只允许命中一步。观察中不反复检查初始条件以延长窗口。
func (e *Engine) advanceRule(st *State, ev *Evaluator, idx int, r *CompiledRule, a *ArmedState) (*ArmedState, bool) {
	next := 0
	if a != nil && idx <= a.ExpireIdx {
		stage, count := r.confirmation(a.StageIdx)
		if a.Side != r.Rule.Side || a.StageCount != count || a.StageIdx < 0 || a.StageIdx >= count {
			return nil, false
		}
		if idx <= a.ArmedIdx || !evalCondPair(ev, stage.When, stage.Expr, idx) {
			return a, false
		}
		next = a.StageIdx + 1
	} else {
		if last, ok := st.RuleLastIdx[r.Rule.ID]; ok && idx-last < e.cooldownBars(r.Rule) {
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
		StageIdx: next, StageCount: count, StageName: stage.Stage.Name,
	}, false
}

// entryEvents 观察期和规则都按编译后的稳定优先级排列，一次遍历即可合并。
// 未完成的规则不阻塞其他规则。任一规则完成就消耗全部观察期，拒单也不重用。
func (e *Engine) entryEvents(st *State, ev *Evaluator, idx int, active bool) []Event {
	pending := st.Armed
	st.ResetArmed()
	tail := &st.Armed
	for i := range e.cs.Entry {
		r := &e.cs.Entry[i]
		var current *ArmedState
		if pending != nil && pending.RuleID == r.Rule.ID {
			current, pending = pending, pending.next
		}
		if st.Position != nil && r.Rule.Side == st.Position.Side {
			continue
		}
		wait, ready := e.advanceRule(st, ev, idx, r, current)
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

// signalEvents 仅完成全部确认后才可能反手。活跃期结束只平仓，不记入场冷却。
func signalEvents(st *State, ev *Evaluator, idx int, r *CompiledRule, confirmed, active bool) []Event {
	bar := ev.Candles[idx]
	name, side := ruleDisplayName(*r), r.Rule.Side
	prefix := "触发规则"
	if confirmed {
		prefix = "观察期确认"
	}
	var events []Event
	if pos := st.Position; pos != nil {
		exit := Event{
			Kind: "exit", Side: pos.Side, RuleID: pos.RuleID,
			Index: idx, Time: bar.TS, Price: bar.Close,
		}
		if !active {
			exit.Reason = ReasonSignalExit
			exit.Detail = fmt.Sprintf("触发反向规则「%s」平%s（当前不可开仓，不反手）", name, SideZh(pos.Side))
			return []Event{exit}
		}
		exit.Reason = ReasonReverse
		exit.Detail = fmt.Sprintf("触发反向规则「%s」平%s并反手开%s", name, SideZh(pos.Side), SideZh(side))
		events = append(events, exit)
		prefix = "反手信号"
	}
	st.RuleLastIdx[r.Rule.ID] = idx
	st.LastEntryIdx = idx
	return append(events, Event{
		Kind: "entry", Side: side, RuleID: r.Rule.ID, RuleName: name,
		Reason: ReasonSignal, Detail: fmt.Sprintf("%s「%s」开%s", prefix, name, SideZh(side)),
		Index: idx, Time: bar.TS, Price: bar.Close,
	})
}
