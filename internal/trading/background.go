package trading

import (
	"sync"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// backgroundSession 随原持仓一起释放。互斥锁只保护该持仓的轮询，
// 计算指标和提交退出时不用一直持有整个交易台的锁。
type backgroundSession struct {
	mu         sync.Mutex
	entryID    string
	entryTS    time.Time
	lastTS     int64
	state      *strategyx.State
	retry      *strategyx.Event
	references map[strategyx.SeriesKey][]model.Candle
}

// 调用方持有 Desk.mu，身份字段在会话建立后保持不变。
func (h *holding) syncBackground(foreground string) {
	p := h.Position
	if p.Universe == foreground || p.StrategyID == "" {
		h.background = nil
		return
	}
	s := h.background
	if s == nil || s.entryID != p.EntryClientID || !s.entryTS.Equal(p.EntryTS) {
		h.background = &backgroundSession{entryID: p.EntryClientID, entryTS: p.EntryTS}
	}
}

// step 只把连续收盘的观察期带入下一根。成交和分批档位每次从账本恢复，
// 避免将上次提交失败的减仓意图当成成交。
func (s *backgroundSession) step(cs *strategyx.CompiledStrategy, p model.Position, ev *strategyx.Evaluator) []strategyx.Event {
	idx := len(ev.Candles) - 1
	ts := ev.Candles[idx].TS
	period := int64(strategyx.IntervalMinutes(cs.Def.Timeframe)) * 60
	if s.state != nil && ts < s.lastTS {
		return nil
	}
	held := int((ts + period - p.EntryTS.Unix() + period - 1) / period)
	st := strategyx.NewState(p.Symbol)
	st.RestorePosition(p, idx-held)
	sameBar := s.state != nil && ts == s.lastTS
	continuous := s.state != nil && ts == s.lastTS+period
	if sameBar || continuous {
		st.Position.Peak = max(st.Position.Peak, s.state.Position.Peak)
		st.Position.Trough = min(st.Position.Trough, s.state.Position.Trough)
	}
	if continuous {
		// 交易所只返回最近一段 K 线。同一收盘在不同轮询中的下标可能不同。
		dropped := s.state.LastEvalIdx + 1 - idx
		s.state.ShiftArmed(dropped)
		s.state.LastEvalIdx -= dropped
		s.state.Position, s.state.LastEntryIdx = st.Position, st.LastEntryIdx
		st = s.state
	}
	events := strategyx.NewEngine(cs).StepWithEligibility(st, ev, idx, false)
	if !sameBar {
		s.lastTS, s.state, s.retry = ts, st, nil
	}
	// 同一根的重复轮询重新检查硬退出和未成交减仓，但不推进已保存的观察期。
	// 确认完成后若撤单或平仓失败，在该根内仍可重试原平仓信号。
	if len(events) > 0 && events[0].Kind == "exit" {
		s.state.ResetArmed()
		s.retry = &events[0]
	} else if sameBar && s.retry != nil {
		return []strategyx.Event{*s.retry}
	}
	return events
}
