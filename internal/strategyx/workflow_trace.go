package strategyx

// 收盘动作使用收盘边界，交易动作只从已确认的模拟成交记录。
// 回测结束时为计算收益进行的估值不算策略主动平仓。
type WorkflowTraceItem struct {
	TimeMS     int64  `json:"timeMs"`
	Symbol     string `json:"symbol"`
	StrategyID string `json:"strategyId"`
	From       string `json:"from"`
	To         string `json:"to"`
	Action     string `json:"action"`
	RuleID     string `json:"ruleId,omitempty"`
	Side       string `json:"side,omitempty"`
}

func (s *State) traceStep(action, from, ruleID string, ms int64) {
	if s.trace == nil || s.bound == nil || s.bound.Workflow == nil {
		return
	}
	const limit = 2000
	if len(s.trace.WorkflowTrace) >= limit {
		s.trace.WorkflowTraceOmitted++
		return
	}
	item := WorkflowTraceItem{TimeMS: ms, Symbol: s.Symbol, StrategyID: s.bound.ID,
		Action: action, From: from, To: s.workflowState(), RuleID: ruleID}
	if s.Position != nil {
		item.Side = s.Position.Side
	}
	s.trace.WorkflowTrace = append(s.trace.WorkflowTrace, item)
}

func (s *State) confirmReplayEntry(e Event, idx int, ts, ms int64, price float64) {
	from := s.workflowState()
	s.ConfirmEntry(e.Side, e.RuleID, idx, ts, price)
	s.Position.EntryTimeMS = ms
	s.traceStep("entry", from, e.RuleID, ms)
}

func (s *State) confirmReplayExit(ms int64) {
	from, ruleID := s.workflowState(), s.Position.RuleID
	s.ConfirmExitAt(ms)
	s.traceStep("exit", from, ruleID, ms)
}
