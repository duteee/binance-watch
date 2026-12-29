package strategyx

import (
	"fmt"
	"math"

	"binance-trader/internal/model"
)

// BackgroundHistoryLimit 包含请求时可能仍在形成的一根 K 线。
const BackgroundHistoryLimit = 500

// fullWindow 是完整配置窗口的静态估计。指标可能支持渐进预热，公式也可能短路，
// 因此窗口超过缓存只提示，不阻止保存或回测。动态序列下标仍由运行时检查。
func fullWindow(name string, params map[string]float64, output int) int {
	switch name {
	case "changePct":
		return int(params["window"]) + 1
	case "rsi", "roc", "mfi":
		return int(params["period"]) + 1
	case "macd":
		p := int(max(params["fast"], params["slow"]))
		if output > 0 {
			p += int(params["signal"]) - 1
		}
		return p
	case "atrEma":
		return int(params["atrPeriod"]+params["emaPeriod"]) - 1
	}
	return max(1, int(params["period"]), int(params["window"]))
}

func (s *formulaSeries) window() int {
	if s.variable != nil {
		return max(1, s.variable.holder.history)
	}
	if s.source != nil {
		return s.source.window() + s.period - 1
	}
	return fullWindow(s.name, s.params, s.output)
}

// 固定窗口是判断预热是否足够的下限。递推指标还需种子数据，使用
// idx、first、len 或累计指标时则保留整个可见窗口。
type historyPlan struct {
	history, seedBars int
	windowRelative    bool
}

func (h *historyPlan) noteWindow(bars int) { h.history = max(h.history, bars) }

func (h *historyPlan) inheritHistory(source historyPlan) {
	h.noteWindow(source.history)
	h.seedBars = max(h.seedBars, source.seedBars)
	h.windowRelative = h.windowRelative || source.windowRelative
}

func (h *historyPlan) noteIndicator(name string, params map[string]float64, output int) {
	switch name {
	case "obv":
		h.windowRelative = true
	case "ema", "macd", "rsi", "kdj", "atr", "atrEma":
		h.seedBars = max(h.seedBars, 10*fullWindow(name, params, output))
	}
}

func (h historyPlan) bars() int {
	n := max(1, h.history)
	if n >= model.MinuteHistoryLimit {
		return n // 超过实时上限的静态窗口仍允许历史回测。
	}
	if h.windowRelative {
		return model.MinuteHistoryLimit
	}
	return min(model.MinuteHistoryLimit, n+h.seedBars)
}

func (cc *conditionCompiler) noteHistory(h historyPlan) {
	if cc.trigger != nil && cc.trigger.Type == TriggerBarClose {
		cc.window.bars = max(cc.window.bars, h.bars())
		return
	}
	cc.history = max(cc.history, h.history)
	cc.primaryBars = max(cc.primaryBars, h.bars())
}

// PrimaryHistory includes smoothing seeds and the prior sample needed for
// a crossover. Fixed stop/target ATR uses a 14-period Wilder series.
func (e *Engine) PrimaryHistory() int {
	n := max(2, e.cs.primaryBars)
	exits := e.cs.Def.Exits
	if exits.StopLoss != nil && exits.StopLoss.Mode == "atr" || exits.TakeProfit != nil && exits.TakeProfit.Mode == "atr" {
		n = max(n, 154)
	}
	return min(model.MinuteHistoryLimit, n)
}

func (a *CompiledAtom) window() int {
	n := min(a.BarsAgo+a.LeftBarsAgo, math.MaxInt-maxIndicatorPeriod*2-1) + fullWindow(a.Indicator, a.Params, a.OutputIdx)
	if a.RightInd != "" {
		n = max(n, min(a.BarsAgo+a.RightBarsAgo, math.MaxInt-maxIndicatorPeriod*2-1)+fullWindow(a.RightInd, a.RightParams, a.RightOutputIdx))
	}
	if a.Op == "crossUp" || a.Op == "crossDown" {
		n++
	}
	return n
}

func (cs *CompiledStrategy) noteHistory(entry, exit int) {
	if t := cs.Def.Exits.Trigger; t != nil && t.ProfitOnly && cs.Def.Exits.StopLoss == nil {
		cs.Warnings = append(cs.Warnings, "信号离场仅在浮盈时生效，且未配置独立止损。亏损时该信号无法平仓，浮盈判断也未扣除费用")
	}
	// 独立收盘周期使用辅助行情缓存，后台主图的 500 根上限只适用于主图条件。
	n := max(entry, exit)
	var longest int64
	for _, plan := range cs.eventWindows {
		n = max(n, plan.bars)
		longest = max(longest, plan.ms)
	}
	if step := archiveStep(longest); step > 1 {
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("事件窗口最长 %.1f 小时。各来源最近 %d 个毫秒样本保持精确，更早的密集行情按最多 %d 毫秒归档。旧边界只向过去对齐，最多偏移 %d 毫秒，量比和极值按对齐区间计算", float64(longest)/3600000, maxEventPoints, step, step-1))
	}
	if n > model.MinuteHistoryLimit {
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("策略配置的指标窗口达到 %d 根，超过实时缓存上限 %d 根。部分指标可能无法完成预热", n, model.MinuteHistoryLimit))
	}
	if cs.Def.Position.ReverseOnOpposite {
		exit = max(exit, entry)
	}
	if exit >= BackgroundHistoryLimit {
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("离场或反手涉及 %d 根的指标窗口。切换市场后，后台每次最多请求 %d 根并丢弃未收盘尾根，相关条件可能缺少历史数据", exit, BackgroundHistoryLimit))
	}
}
