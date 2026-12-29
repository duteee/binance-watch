package strategyx

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Workflow 只描述允许的路径，不复制入场条件。每个 ruleId 的成交去向唯一，
// 所以重启后能从账本的开仓规则恢复持仓状态，不依赖先前信号的发送顺序。
type Workflow struct {
	Initial string          `json:"initial"`
	States  []string        `json:"states"`
	Routes  []WorkflowRoute `json:"routes"`
	OnExit  string          `json:"onExit,omitempty"`
	Moves   []WorkflowMove  `json:"moves,omitempty"`
}

type WorkflowRoute struct {
	RuleID string   `json:"ruleId"`
	From   []string `json:"from"`
	To     string   `json:"to"`
}

type WorkflowAction string

const (
	WorkflowMoveState     WorkflowAction = "move"
	WorkflowClosePosition WorkflowAction = "close"
)

type WorkflowMove struct {
	From     string         `json:"from"`
	Action   WorkflowAction `json:"action"`
	To       string         `json:"to,omitempty"`
	When     *Condition     `json:"when,omitempty"`
	WhenExpr string         `json:"whenExpr,omitempty"`
}

func (w *Workflow) UnmarshalJSON(data []byte) error {
	type wire Workflow
	return decodeStrictField(data, (*wire)(w))
}

type compiledMove struct {
	move WorkflowMove
	cond *CompiledCondition
	expr *compiledExpr
}

// NoteWorkflowMarket 在草稿和回测中说明模拟撮合与真实执行通道的差别。
func (cs *CompiledStrategy) NoteWorkflowMarket(universe string) {
	if !cs.Def.UsesMemory() {
		return
	}
	a := cs.Def.Activation
	if slices.ContainsFunc(cs.Entry, func(r CompiledRule) bool { return r.Rule.Side == SideShort }) ||
		a != nil && (a.EntrySide == ActivationEntryShort || a.EntrySide == ActivationEntryAuto ||
			a.EntrySide == "" && (a.ShortWhen != nil || a.ShortWhenExpr != "")) {
		switch universe {
		case "spot":
			cs.Warnings = append(cs.Warnings, "回测可模拟开空，现货实盘不支持开空。反手时可能只平多，未成交的空单不会推进编排。")
		case "margin":
			cs.Warnings = append(cs.Warnings, "多市场交易台的杠杆策略在获准自动开仓和借币后，可能以全仓模式借币开空。请核对当前账户授权和负债。原单市场实盘通道不支持杠杆开空。")
		case "options":
			cs.Warnings = append(cs.Warnings, "期权实盘反手开空还需账户授权期权卖方开仓。未获授权时可能只平多。")
		}
	}
}

func (cs *CompiledStrategy) compileWorkflow(cc *conditionCompiler, immediate bool) error {
	first := ""
	if a := cs.Def.Activation; a != nil {
		first = a.FirstSide
		if first != "" && (immediate || first != SideLong && first != SideShort) {
			return fmt.Errorf("activation.firstSide 仅入池时才能指定首次方向 LONG 或 SHORT")
		}
	}
	w := cs.Def.Workflow
	if w != nil {
		if immediate {
			return fmt.Errorf("workflow 使用编排时请将入池动作设为仅入池")
		}
		if len(w.States) == 0 || len(w.States) > 32 || len(w.Moves) > 64 {
			return fmt.Errorf("workflow 需要 1 至 32 个状态，最多 64 个条件动作")
		}
		names := make(map[string]bool, len(w.States))
		for i, name := range w.States {
			if name == "" || strings.TrimSpace(name) != name || utf8.RuneCountInString(name) > 32 || strings.IndexFunc(name, unicode.IsControl) >= 0 || names[name] {
				return fmt.Errorf("workflow.states[%d] 状态名应唯一，限 1 至 32 个字符，不含首尾空白或控制字符", i)
			}
			names[name] = true
		}
		if !names[w.Initial] || w.OnExit != "" && !names[w.OnExit] {
			return fmt.Errorf("workflow 初始状态或全平后的状态不存在")
		}
		if len(w.Routes) != len(cs.Entry) {
			return fmt.Errorf("workflow.routes 每条入场规则必须有且仅有一条成交路径")
		}
		for i := range w.Routes {
			r := &w.Routes[i]
			index, ok := cs.EntryByIdx[r.RuleID]
			if !ok || cs.Entry[index].route != nil || !names[r.To] || len(r.From) == 0 {
				return fmt.Errorf("workflow.routes[%d] 请检查规则是否重复、来源和成交后状态是否存在", i)
			}
			sources := make(map[string]bool)
			for _, from := range r.From {
				if !names[from] || sources[from] {
					return fmt.Errorf("workflow.routes[%d] 来源状态 %q 不存在或重复", i, from)
				}
				sources[from] = true
			}
			cs.Entry[index].route = r
		}
		for i, m := range w.Moves {
			if !names[m.From] || m.When == nil && m.WhenExpr == "" {
				return fmt.Errorf("workflow.moves[%d] 来源状态或触发条件缺失", i)
			}
			switch m.Action {
			case WorkflowMoveState:
				if !names[m.To] || m.From == m.To {
					return fmt.Errorf("workflow.moves[%d] 请指定不同的目标状态", i)
				}
			case WorkflowClosePosition:
				if m.To != "" {
					return fmt.Errorf("workflow.moves[%d] 平仓不能另设目标，请使用全平后状态", i)
				}
			default:
				return fmt.Errorf("workflow.moves[%d] 动作必须是 move 或 close", i)
			}
		}
	}
	if !cs.firstReachable(first) {
		return fmt.Errorf("entryRules 从初始状态无法到达符合首次方向的入场规则")
	}
	return cs.compileMoves(cc, WorkflowMoveState)
}

// 初次开仓前只有空仓条件动作能够推进，不把平仓或反手当作可达路径。
func (cs *CompiledStrategy) firstReachable(first string) bool {
	w := cs.Def.Workflow
	if w == nil && first == "" {
		return true
	}
	reachable := map[string]bool{}
	if w != nil {
		reachable[w.Initial] = true
		for n := 0; n < len(reachable); {
			n = len(reachable)
			for _, m := range w.Moves {
				if m.Action == WorkflowMoveState && reachable[m.From] {
					reachable[m.To] = true
				}
			}
		}
	}
	for _, r := range cs.Entry {
		if first != "" && first != r.Rule.Side {
			continue
		}
		if r.route == nil || slices.ContainsFunc(r.route.From, func(s string) bool { return reachable[s] }) {
			return true
		}
	}
	return false
}

// 关闭动作可以使用持仓字段，空仓切换则走入场编译器。二者都使用主周期收盘，
// 计入各自的历史、行情依赖和整份策略共享的条件数量上限。
func (cs *CompiledStrategy) compileMoves(cc *conditionCompiler, action WorkflowAction) error {
	w := cs.Def.Workflow
	if w == nil {
		return nil
	}
	cc.trigger, cc.window = nil, windowPlan{}
	for i, m := range w.Moves {
		if m.Action != action {
			continue
		}
		cond, expr, err := cc.pair(m.When, m.WhenExpr, fmt.Sprintf("workflow.moves[%d].when", i))
		if err != nil {
			return err
		}
		cs.moves = append(cs.moves, compiledMove{m, cond, expr})
	}
	return nil
}

func (e *Engine) allowedRoute(st *State, rule *CompiledRule) bool {
	if a := e.cs.Def.Activation; a != nil && a.FirstSide != "" && !st.Memory.FirstFilled && st.Position == nil && a.FirstSide != rule.Rule.Side {
		return false
	}
	return rule.route == nil || slices.Contains(rule.route.From, st.workflowState())
}

// 每次主周期收盘只执行一条路径。动作发出后不递归判断目标状态，
// 也不提前写入全平后的状态。交易被拒时下次仍按原状态判断。
func (e *Engine) workflowAction(st *State, ev *Evaluator, idx int) ([]Event, bool) {
	for _, m := range e.cs.moves {
		if (m.move.Action == WorkflowClosePosition) != (st.Position != nil) || m.move.From != st.workflowState() {
			continue
		}
		if !evalCondPair(ev, m.cond, m.expr, idx) {
			continue
		}
		st.ResetArmed()
		if pos := st.Position; pos != nil {
			bar := ev.Candles[idx]
			return []Event{{Kind: "exit", Side: pos.Side, RuleID: pos.RuleID, Reason: ReasonSignalExit,
				Detail: "编排状态「" + m.move.From + "」触发平仓", Index: idx, Time: bar.TS, Price: bar.Close}}, true
		}
		st.Memory.Current = m.move.To
		st.Memory.ChangedAtMS = (ev.Candles[idx].TS + int64(IntervalMinutes(e.cs.Def.Timeframe))*60) * 1000
		st.traceStep("move", m.move.From, "", st.Memory.ChangedAtMS)
		return nil, true
	}
	return nil, false
}
