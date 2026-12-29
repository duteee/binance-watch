package strategyx

import (
	"fmt"
	"math"
	"slices"
)

// WorkflowMemory 只包含能跨行情窗口保存的事实。下标、未完成确认、行情边沿及
// 未成交的委托意图不在这里。ActiveUntil 为最后一根允许入场的主周期收盘秒。
type WorkflowMemory struct {
	PermanentActive bool    `json:"permanentActive,omitempty"`
	FirstFilled     bool    `json:"firstFilled,omitempty"`
	Current         string  `json:"current,omitempty"`
	ActiveUntil     int64   `json:"activeUntil,omitempty"`
	ActivatedAt     int64   `json:"activatedAt,omitempty"`
	ActivatedPrice  float64 `json:"activatedPrice,omitempty"`
	// 激活、空仓切换或全平成交的生效时刻，禁止之前的延迟输入从新状态开仓。
	ChangedAtMS int64 `json:"changedAtMs,omitempty"`
}

func (d *Strategy) UsesMemory() bool {
	return d != nil && (d.Workflow != nil || d.Activation != nil && (d.Activation.Permanent || d.Activation.FirstSide != ""))
}

func (s *State) ResetMemory() {
	s.Memory = WorkflowMemory{}
	clear(s.RuleLastIdx)
	s.signalMS = nil
	s.LastEntryIdx = -1 << 30
	s.bound = nil
	s.clearActivationWindow()
	s.ResetArmed()
}

func (s *State) clearActivationWindow() {
	s.ActiveUntilIdx, s.ActivatedIdx = -1, -1
	s.ActivatedAt, s.ActivatedPrice = 0, 0
}

// StateName 让运行时判断和界面展示使用同一初始状态。
func (m WorkflowMemory) StateName(w *Workflow) string {
	if m.Current == "" && w != nil {
		return w.Initial
	}
	return m.Current
}

func (s *State) workflowState() string {
	if s.bound == nil {
		return s.Memory.Current
	}
	return s.Memory.StateName(s.bound.Workflow)
}

// BindWorkflow 也用于先从账本恢复持仓、后建立行情时钟的执行方。
func (s *State) BindWorkflow(def *Strategy) {
	if !def.UsesMemory() {
		return
	}
	firstBind := s.bound == nil
	s.bound = def
	if firstBind && s.Position != nil {
		s.recordEntry(s.Position.RuleID)
	}
}

func (s *State) recordEntry(ruleID string) {
	if s.bound == nil {
		return
	}
	s.Memory.FirstFilled = true
	// 持仓账本可能比最近一次状态快照更新。只有已经成交的持仓可证明曾经入池。
	if a := s.bound.Activation; a != nil && a.Permanent {
		s.Memory.PermanentActive = true
		s.ActiveUntilIdx = math.MaxInt
	}
	if w := s.bound.Workflow; w != nil {
		for _, r := range w.Routes {
			if r.RuleID == ruleID {
				s.Memory.Current = r.To
				return
			}
		}
	}
}

// RestoreMemory 在行情窗口建立之前调用。已持有的仓位仍以实际成交记录为准。
func (s *State) RestoreMemory(m WorkflowMemory, def *Strategy) error {
	if !def.UsesMemory() {
		return fmt.Errorf("当前定义没有启用状态记忆")
	}
	a := def.Activation
	if m.Current != "" && (def.Workflow == nil || !slices.Contains(def.Workflow.States, m.Current)) ||
		m.PermanentActive && (a == nil || !a.Permanent) ||
		m.ActiveUntil != 0 && (a == nil || a.Permanent || m.ActiveUntil <= m.ActivatedAt) ||
		m.ActivatedAt < 0 || m.ChangedAtMS < 0 || !formulaFinite(m.ActivatedPrice) || m.ActivatedPrice < 0 {
		return fmt.Errorf("策略状态与当前定义不匹配")
	}
	s.bound, s.Memory = def, m
	s.clearActivationWindow()
	s.ActivatedAt, s.ActivatedPrice = m.ActivatedAt, m.ActivatedPrice
	if m.PermanentActive {
		s.ActiveUntilIdx = math.MaxInt
	}
	if s.Position != nil {
		s.recordEntry(s.Position.RuleID)
	}
	return nil
}

// 断线、移出池、裁剪窗口会改变下标，不应延长或丢弃记忆中的激活期限。
func (s *State) alignActivation(idx int, closedAt int64) {
	if s.bound == nil || s.bound.Activation == nil {
		return
	}
	m := s.Memory
	s.ActivatedAt, s.ActivatedPrice = m.ActivatedAt, m.ActivatedPrice
	switch {
	case m.PermanentActive:
		s.ActiveUntilIdx = math.MaxInt
	case m.ActiveUntil > 0 && m.ActiveUntil >= closedAt:
		period := int64(IntervalMinutes(s.bound.Timeframe)) * 60
		s.ActiveUntilIdx = idx + int((m.ActiveUntil-closedAt)/period)
	default:
		s.ActiveUntilIdx = -1
	}
}

func (e *Engine) active(st *State, idx int, closedAt int64) bool {
	if e.cs.Def.Activation == nil {
		return true
	}
	if st.bound != nil {
		m := st.Memory
		return m.PermanentActive || m.ActiveUntil > 0 && closedAt <= m.ActiveUntil
	}
	return st.ActiveUntilIdx >= 0 && idx <= st.ActiveUntilIdx
}

// activate 在主周期上启动或续期。窗口内再次达标只续期，不能抹去已成交方向。
// 持仓在有限窗口外只管理退出，不因行情再次达标恢复新仓权限。
func (e *Engine) activate(st *State, ev *Evaluator, idx int, closedAt int64) (bool, string) {
	a := e.cs.Def.Activation
	if a == nil {
		return false, ""
	}
	st.alignActivation(idx, closedAt)
	if st.Memory.PermanentActive || st.Position != nil && st.ActiveUntilIdx < idx {
		return false, ""
	}
	hit, side := e.evalActivation(ev, idx)
	if !hit {
		return false, ""
	}
	fresh := st.Position == nil && st.ActiveUntilIdx < idx
	if fresh {
		bar := ev.Candles[idx]
		st.ActivatedIdx, st.ActivatedAt, st.ActivatedPrice = idx, bar.TS, bar.Close
		if st.bound != nil {
			st.Memory = WorkflowMemory{ActivatedAt: bar.TS, ActivatedPrice: bar.Close, PermanentActive: a.Permanent, ChangedAtMS: closedAt * 1000}
			st.traceStep("activate", "", "", closedAt*1000)
		}
	}
	if a.Permanent {
		st.ActiveUntilIdx = math.MaxInt
	} else {
		st.ActiveUntilIdx = idx + a.HoldBars
		if st.bound != nil {
			st.Memory.ActiveUntil = closedAt + int64(a.HoldBars)*int64(IntervalMinutes(e.cs.Def.Timeframe))*60
		}
	}
	return fresh, side
}

func (a *ActivationConfig) description() string {
	if a.Permanent {
		return "异动入池（永久激活）"
	}
	return fmt.Sprintf("异动入池（保持%d根）", a.HoldBars)
}
