package trading

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// backgroundSession 随原持仓一起释放。互斥锁只保护该持仓的轮询，
// 计算指标和提交退出时不用一直持有整个交易台的锁。
type backgroundSession struct {
	pollMu      sync.Mutex
	mu          sync.Mutex
	entryID     string
	entryTS     time.Time
	lastTS      int64
	state       *strategyx.State
	retry       *strategyx.Event
	unsent      *strategyx.Event // 仅记录在撤销剩余开仓单时被挡住的全平信号。
	references  map[strategyx.SeriesKey][]model.Candle
	init        sync.Once
	def         strategyx.FrozenPolicy
	compiled    *strategyx.CompiledStrategy
	compileErr  error
	triggers    []strategyx.Trigger
	events      *strategyx.State
	lastTradeMS int64
	eval        *strategyx.Evaluator
	linked      *strategyx.MarketData
	sampleMS    int64
	primary     []model.Candle
	lastClose   map[string]int64
}

// Each position has a single immutable policy. Never borrow a definition
// from the current library when a strategy changes or becomes disabled.
func (s *backgroundSession) prepare(p model.Position) error {
	s.init.Do(func() {
		if json.Unmarshal(p.ExitPolicy, &s.def) != nil || !p.MatchesFrozenStrategy(s.def.ID, s.def.Version) {
			s.compileErr = errors.New("无法还原持仓退出策略")
			return
		}
		s.compiled, s.compileErr = strategyx.CompileFrozen(&s.def.Strategy)
		if s.compileErr != nil {
			return
		}
		s.triggers = s.compiled.Def.ExitTriggers()
		s.lastClose = map[string]int64{}
	})
	return s.compileErr
}

func (s *backgroundSession) clocks() bool {
	// 盘中 ATR 依赖最近一根完整主图。每轮检查是否需要换柱，
	// 避免切到后台后一直等到账户核对才开始准备保护所需的行情。
	if s.def.Exits.Intrabar {
		return true
	}
	for _, t := range s.triggers {
		if t.Type == strategyx.TriggerBarClose || t.Type == strategyx.TriggerTimer {
			return true
		}
	}
	return false
}

// 两套时钟共用原仓的峰谷，但各自保留触发边沿、确认进度与重试状态。
// 调用方先核对时间，不能把收盘后的逐笔极值带回先前的收盘判断。
func mergeObservedPrices(dst *strategyx.PosState, other *strategyx.State) {
	if other == nil || other.Position == nil {
		return
	}
	dst.Peak = max(dst.Peak, other.Position.Peak)
	if low := other.Position.Trough; low > 0 && (dst.Trough == 0 || low < dst.Trough) {
		dst.Trough = low
	}
}

func (s *backgroundSession) needsPoll() bool {
	if s.clocks() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsent != nil
}

func (s *backgroundSession) breakTimer() {
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.events != nil {
			s.events.ResetEventStream(strategyx.TriggerTimer)
		}
	}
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
	st.BindWorkflow(cs.Def)
	st.RestorePosition(p, idx-held)
	sameBar := s.state != nil && ts == s.lastTS
	continuous := s.state != nil && ts == s.lastTS+period
	if sameBar || continuous || cs.Def.Exits.Intrabar {
		mergeObservedPrices(st.Position, s.state)
	}
	if cs.Def.Exits.Intrabar && s.lastTradeMS > 0 && s.lastTradeMS < (ts+period)*1000 {
		mergeObservedPrices(st.Position, s.events)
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
