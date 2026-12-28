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
	case "rsi":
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

func (h *exprHolder) noteWindow(bars int) { h.history = max(h.history, bars) }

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
	if n := max(entry, exit); n > model.MinuteHistoryLimit {
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("策略配置的指标窗口达到 %d 根，超过实时缓存上限 %d 根。部分指标可能无法完成预热", n, model.MinuteHistoryLimit))
	}
	if cs.Def.Position.ReverseOnOpposite {
		exit = max(exit, entry)
	}
	if exit >= BackgroundHistoryLimit {
		cs.Warnings = append(cs.Warnings, fmt.Sprintf("离场或反手涉及 %d 根的指标窗口。切换市场后，后台每次最多请求 %d 根并丢弃未收盘尾根，相关条件可能缺少历史数据", exit, BackgroundHistoryLimit))
	}
}
