package strategyx

import (
	"context"
	"fmt"
	"math"

	"binance-trader/internal/model"
)

// BacktestOptions 回测参数。FeeRate==0 取默认 0.001（与影子账本一致），负数视为 0。
type BacktestOptions struct {
	EventReplay          *EventReplay
	Execution            *ReplayExecution
	AdditionalStrategies []*CompiledStrategy
	StartTime            int64
	EndTime              int64
	Market               *MarketData
	Capital              float64
	FeeRate              float64
	SlippageBps          float64
}

type Trade struct {
	StrategyID        string  `json:"strategyId,omitempty"`
	Funding           float64 `json:"fundingUsdt,omitempty"`
	EntrySignalTimeMS int64   `json:"entrySignalTimeMs,omitempty"`
	ExitSignalTimeMS  int64   `json:"exitSignalTimeMs,omitempty"`
	EntryTimeMS       int64   `json:"entryTimeMs,omitempty"`
	ExitTimeMS        int64   `json:"exitTimeMs,omitempty"`
	Side              string  `json:"side"`
	RuleID            string  `json:"ruleId,omitempty"`
	RuleName          string  `json:"ruleName,omitempty"`
	EntryTime         int64   `json:"entryTime"`
	EntryIndex        int     `json:"entryIndex"`
	EntryPrice        float64 `json:"entryPrice"`
	ExitTime          int64   `json:"exitTime"`
	ExitIndex         int     `json:"exitIndex"`
	ExitPrice         float64 `json:"exitPrice"`
	Qty               float64 `json:"qty"`
	EntryNotional     float64 `json:"entryNotionalUsdt"`
	EntryReason       string  `json:"entryReason"`
	EntryDetail       string  `json:"entryDetail,omitempty"`
	ExitReason        string  `json:"exitReason"`
	ExitDetail        string  `json:"exitDetail,omitempty"`
	PnL               float64 `json:"pnlUsdt"`
	PnLPct            float64 `json:"pnlPct"`
	Fees              float64 `json:"feesUsdt"`
	BarsHeld          int     `json:"barsHeld"`
}

// Marker 图表交易标记（前端据此构建 lightweight-charts markers）。
// reverseLong/reverseShort 由同根反手（exit+entry）合并产生，避免同一 K 线上叠出双 B / 双 S。
type Marker struct {
	Stage      int     `json:"stage,omitempty"`
	StageCount int     `json:"stageCount,omitempty"`
	Time       int64   `json:"time"`
	Index      int     `json:"index"`
	Kind       string  `json:"kind"` // entryLong|entryShort|exitLong|exitShort|reverseLong|reverseShort|scaleOut|activated|armed
	Side       string  `json:"side,omitempty"`
	Price      float64 `json:"price"`
	Reason     string  `json:"reason"`
	PnLPct     float64 `json:"pnlPct,omitempty"`
}

// ActivationRecord 回测期间标的触发「动态异动入池」的区间摘要。
type ActivationRecord struct {
	Time         int64   `json:"time"`
	Index        int     `json:"index"`
	Price        float64 `json:"price"`
	EndTime      int64   `json:"endTime,omitempty"`
	EndIndex     int     `json:"endIndex,omitempty"`
	HoldBars     int     `json:"holdBars"`
	Permanent    bool    `json:"permanent,omitempty"`
	TradesDuring int     `json:"tradesDuring"`
	Reason       string  `json:"reason"`
}

type EquityPoint struct {
	Time   int64   `json:"time"`
	Equity float64 `json:"equity"`
}

type Metrics struct {
	TotalPnL       float64 `json:"totalPnlUsdt"`
	TotalReturnPct float64 `json:"totalReturnPct"`
	TradeCount     int     `json:"tradeCount"`
	WinRatePct     float64 `json:"winRatePct"`
	ProfitFactor   float64 `json:"profitFactor"` // 无亏损时为 0（前端显示 ∞ 语义需另判：见 GrossLoss）
	GrossProfit    float64 `json:"grossProfitUsdt"`
	GrossLoss      float64 `json:"grossLossUsdt"` // 正数（亏损绝对值）
	AvgWinUsdt     float64 `json:"avgWinUsdt"`
	AvgLossUsdt    float64 `json:"avgLossUsdt"`
	ExpectancyUsdt float64 `json:"expectancyUsdt"`
	MaxDrawdownPct float64 `json:"maxDrawdownPct"`
	Sharpe         float64 `json:"sharpe"` // bar 收益年化（365 天口径），样本不足时仅供参考
	ExposurePct    float64 `json:"exposurePct"`
	AvgHoldBars    float64 `json:"avgHoldBars"`
}

type BacktestResult struct {
	ExecutionReport
	MembershipMode    string             `json:"membershipMode,omitempty"`
	Membership        []PoolSnapshot     `json:"membership,omitempty"`
	UnknownBars       int                `json:"unknownBars,omitempty"`
	UnclosedPositions int                `json:"unclosedPositions,omitempty"`
	MarketSnapshot    *MarketSnapshot    `json:"marketSnapshot,omitempty"`
	Warnings          []string           `json:"warnings,omitempty"`
	StrategyID        string             `json:"strategyId"`
	Symbol            string             `json:"symbol"`
	Interval          string             `json:"interval"`
	Bars              int                `json:"bars"`
	StartTime         int64              `json:"startTime"`
	EndTime           int64              `json:"endTime"`
	InitialCapital    float64            `json:"initialCapital"`
	FinalEquity       float64            `json:"finalEquity"`
	OpenAtEnd         bool               `json:"openAtEnd"`
	Trades            []Trade            `json:"trades"`
	Markers           []Marker           `json:"markers"`
	Activations       []ActivationRecord `json:"activations"`
	Candles           []model.Candle     `json:"candles,omitempty"`
	EquityCurve       []EquityPoint      `json:"equityCurve"`
	Metrics           Metrics            `json:"metrics"`
}

// RunBacktest 对整段 K 线回测：与实盘共用 Engine.Step 决策，信号在 bar i 收盘判定、
// 成交于 bar i+1 开盘（防未来函数），成交价含滑点。执行顺序逐 bar：先以开盘价落实
// 上根信号的挂起事件，再对已收盘 bar 作新判定。
func RunBacktest(cs *CompiledStrategy, symbol string, candles []model.Candle, opts BacktestOptions) *BacktestResult {
	res, _ := RunBacktestContext(context.Background(), cs, symbol, candles, opts)
	return res
}

// RunBacktestContext 在每根 K 线之前检查服务停机、显式取消和超时。
func RunBacktestContext(ctx context.Context, cs *CompiledStrategy, symbol string, candles []model.Candle, opts BacktestOptions) (*BacktestResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(opts.AdditionalStrategies) != 0 {
		return nil, fmt.Errorf("多策略共享资金请使用组合回测")
	}
	// 只在选定区间内建立状态和图表下标。辅助行情的预热段仍由 Market 提供。
	candles = replayBars(candles, opts.StartTime, opts.EndTime)
	if cs.Def.UsesEvents() || opts.EventReplay != nil || opts.Execution != nil {
		return singleEventReplay(ctx, cs, symbol, candles, opts)
	}
	capital, feeRate, slip := backtestSettings(opts)

	res := &BacktestResult{
		StrategyID: cs.Def.ID, Symbol: symbol, Interval: cs.Def.Timeframe,
		Bars: len(candles), InitialCapital: capital,
		Trades: []Trade{}, Markers: []Marker{}, Activations: []ActivationRecord{}, EquityCurve: []EquityPoint{},
	}
	if len(candles) > 0 {
		res.StartTime = candles[0].TS
		res.EndTime = candles[len(candles)-1].TS
	}

	eng := NewEngine(cs)
	ev := NewEvaluator(candles, nil)
	var history *PoolHistory
	if opts.Market != nil {
		history = opts.Market.History
	}
	period := int64(IntervalMinutes(cs.Def.Timeframe)) * 60
	if period <= 0 {
		return nil, fmt.Errorf("无效的回测周期 %q", cs.Def.Timeframe)
	}
	if history != nil && len(candles) > 0 {
		from, to := res.StartTime, res.EndTime
		if opts.StartTime > 0 {
			from = opts.StartTime
		}
		if opts.EndTime > 0 {
			to = opts.EndTime
		}
		res.Membership, res.UnknownBars = history.Timeline(from+period, to+period, period)
		if res.UnknownBars > 0 {
			ev.warn("缺少历史监控池成分，缺失期间禁止开仓")
		}
	}
	if len(cs.inputs) > 0 || history != nil {
		ev.SetMarket(symbol, cs.backtestMarket(symbol, candles, opts.Market))
	}
	for _, warning := range cs.Warnings {
		ev.warn(warning)
	}
	st := NewState(marketSymbol(symbol))
	st.trace = &res.ExecutionReport
	var gate poolGate
	minutes := IntervalMinutes(cs.Def.Timeframe)
	var volume quoteWindow
	cash := capital
	var fill backtestFill
	var risk riskBudgetReport
	var pending []Event
	inPosBars := 0
	activeRecIdx := -1

	equityAt := func(i int) float64 {
		if st.Position == nil || fill.qty <= 0 {
			return cash
		}
		closePx := candles[i].Close
		if st.Position.Side == SideShort {
			remOpenFee := 0.0
			if fill.openedQty > 0 {
				remOpenFee = fill.openingFee * (fill.qty / fill.openedQty)
			}
			return cash + fill.qty*st.Position.EntryPrice + fill.qty*(st.Position.EntryPrice-closePx) - remOpenFee
		}
		return cash + fill.qty*closePx
	}

	closeLeg := func(fillFx float64, exitIdx int, reason, exitDetail string, frac float64) {
		pos := st.Position
		trade, released := fill.close(pos, exitIdx, candles[exitIdx].TS, fillFx, frac, feeRate, reason, exitDetail)
		if trade.Qty <= 0 {
			return
		}
		risk.observe(fill)
		if period > 0 {
			// 图表下标不含缺失的 K 线，持仓时长与时间止损仍按真实经过的周期计算。
			trade.BarsHeld = int((trade.ExitTime - trade.EntryTime) / period)
			if reason == ReasonEndOfData {
				trade.BarsHeld++
			}
		}
		// 原单标的空头在平仓时才扣开仓费。
		if pos.Side == SideShort {
			released = trade.EntryNotional + trade.PnL
		}
		cash += released
		res.Trades = append(res.Trades, trade)
		mkKind := "exitLong"
		if pos.Side == SideShort {
			mkKind = "exitShort"
		}
		if reason == ReasonScaleOut {
			mkKind = "scaleOut"
		}
		res.Markers = append(res.Markers, Marker{
			Time: candles[exitIdx].TS, Index: exitIdx, Kind: mkKind,
			Price: fillFx, Reason: reason, PnLPct: trade.PnLPct,
		})
	}

	// 历史回放中，指标和确认只能读取连续行情。成交记录和图表仍按原始下标返回。
	base := 0
	for i := range candles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if cs.Def.UsesMemory() && candles[i].FromTicks {
			return nil, fmt.Errorf("%s 存在未确认的主周期行情", symbol)
		}
		if i == 0 || candles[i].TS != candles[i-1].TS+period {
			if i > 0 {
				st.RestartWindow(int((candles[i].TS - candles[base].TS) / period))
				if !cs.Def.UsesMemory() {
					activeRecIdx = -1
				}
				ev.warn("主行情断档，指标及入场确认重新预热")
			}
			base = i
			end := i + 1
			for end < len(candles) && candles[end].TS == candles[end-1].TS+period {
				end++
			}
			next := NewEvaluator(candles[base:end], nil)
			next.market, next.warnings = ev.market, ev.warnings
			ev = next
		}
		idx := i - base
		// 1) 落实上根信号：以本根开盘价成交（含滑点）。
		revExitMarkerIdx := -1
		for _, e := range pending {
			openPx := candles[i].Open
			switch e.Kind {
			case "entry":
				if candles[i].TS-e.Time != int64(minutes*60) {
					ev.warn("K 线不连续，已跳过无法在下一根开盘成交的开仓信号")
					continue
				}
				if st.Position != nil {
					continue
				}
				eq := cash
				requested := SizingNotional(cs.Def, ev, e.Index, eq, openPx)
				notional := min(requested, eq)
				if e.Side == SideLong && feeRate > 0 && notional*(1+feeRate) > cash {
					notional = cash / (1 + feeRate)
				}
				if notional <= 0 || openPx <= 0 {
					continue
				}
				adverseUp := e.Side == SideLong
				fx := backtestPrice(openPx, slip, adverseUp)
				fill = newBacktestFill(e, i, notional, fx, feeRate)
				fill.setRiskBudget(cs.Def.Position.Sizing, eq)
				cash -= notional
				if e.Side == SideLong {
					cash -= fill.openingFee
				}
				st.confirmReplayEntry(e, idx-1, candles[i].TS, candles[i].TS*1000, fx)
				st.Position.SetRiskLimit(cs.Def, eq, requested)
				if activeRecIdx >= 0 && activeRecIdx < len(res.Activations) {
					res.Activations[activeRecIdx].TradesDuring++
				}
				if revExitMarkerIdx >= 0 && revExitMarkerIdx < len(res.Markers) {
					revKind := "reverseLong"
					if e.Side == SideShort {
						revKind = "reverseShort"
					}
					res.Markers[revExitMarkerIdx].Kind = revKind
					res.Markers[revExitMarkerIdx].Side = e.Side
					res.Markers[revExitMarkerIdx].Price = fx
					res.Markers[revExitMarkerIdx].Reason = ReasonReverse
				} else {
					mkKind := "entryLong"
					if e.Side == SideShort {
						mkKind = "entryShort"
					}
					res.Markers = append(res.Markers, Marker{Time: candles[i].TS, Index: i, Kind: mkKind, Side: e.Side, Price: fx, Reason: e.Reason})
				}
			case "exit":
				if st.Position == nil {
					continue
				}
				adverseUp := st.Position.Side == SideShort
				fx := backtestPrice(openPx, slip, adverseUp)
				beforeLen := len(res.Markers)
				closeLeg(fx, i, e.Reason, e.Detail, 1)
				if e.Reason == ReasonReverse && len(res.Markers) > beforeLen {
					revExitMarkerIdx = len(res.Markers) - 1
				}
				st.confirmReplayExit(candles[i].TS * 1000)
				fill = backtestFill{}
			case "scaleOut":
				if st.Position == nil || e.Fraction <= 0 {
					continue
				}
				adverseUp := st.Position.Side == SideShort
				fx := backtestPrice(openPx, slip, adverseUp)
				before := fill.qty
				closeLeg(fx, i, ReasonScaleOut, e.Detail, e.Fraction)
				if fill.qty < before {
					st.Position.ConfirmScaleOut(e.ScaleOutIdx)
				}
				if fill.qty <= 1e-12 {
					st.confirmReplayExit(candles[i].TS * 1000)
					fill = backtestFill{}
				}
			}
		}
		if revExitMarkerIdx >= 0 && st.Position == nil {
			res.Trades[len(res.Trades)-1].unfilledReverse()
			res.Markers[revExitMarkerIdx].Reason = ReasonSignalExit
		}
		pending = nil

		// 2) 末根空仓时仍能激活或切换状态。无下一根开盘，不会产生新成交。
		if i < len(candles)-1 || st.Position == nil && cs.Def.UsesMemory() {
			prevActIdx := st.ActivatedIdx
			var quote *float64
			if min := cs.Def.Filters.MinQuoteVolume24h; min != nil && *min > 0 {
				if ev.market != nil {
					m := ev.market.data
					key := SeriesKey{ev.market.symbol, cs.Def.Timeframe}
					quote = m.historicalQuote(key, candles[i].TS+int64(minutes)*60)
				} else {
					quote = volume.push(candles, i, minutes)
				}
			}
			restriction := cs.Def.EntryRestriction(symbol, quote)
			if history != nil {
				row, _ := history.At(candles[i].TS + int64(minutes)*60)
				if cause := gate.restriction(st, row); cause != "" {
					restriction = cause
				}
			}
			ev.warn(restriction)
			pending = eng.StepWithEligibility(st, ev, idx, restriction == "")
			if cs.Def.Activation != nil {
				if st.ActivatedIdx == idx && st.ActivatedIdx != prevActIdx {
					actReason := cs.Def.Activation.description()
					res.Markers = append(res.Markers, Marker{
						Time: candles[i].TS, Index: i, Kind: "activated",
						Price: candles[i].Close, Reason: actReason,
					})
					res.Activations = append(res.Activations, ActivationRecord{
						Time: candles[i].TS, Index: i, Price: candles[i].Close,
						EndTime: candles[i].TS, EndIndex: i,
						HoldBars: cs.Def.Activation.HoldBars, Permanent: cs.Def.Activation.Permanent, Reason: actReason,
					})
					activeRecIdx = len(res.Activations) - 1
				}
				if activeRecIdx >= 0 && st.ActiveUntilIdx >= idx {
					res.Activations[activeRecIdx].EndIndex = i
					res.Activations[activeRecIdx].EndTime = candles[i].TS
				}
				if activeRecIdx >= 0 && idx > st.ActiveUntilIdx {
					activeRecIdx = -1
				}
			}
			for a := st.Armed; a != nil; a = a.Next() {
				if a.ArmedIdx != idx {
					continue
				}
				res.Markers = append(res.Markers, Marker{
					Time: candles[i].TS, Index: i, Kind: "armed", Side: a.Side,
					Price: candles[i].Close, Reason: a.Description(), Stage: a.StageIdx + 1, StageCount: a.StageCount,
				})
			}
		}
		if st.Position != nil {
			inPosBars++
		}
		res.EquityCurve = append(res.EquityCurve, EquityPoint{Time: candles[i].TS, Equity: equityAt(i)})
	}

	// 数据末尾强制平仓（标记 openAtEnd，收益计入但口径已注明）。
	if st.Position != nil && len(candles) > 0 {
		last := len(candles) - 1
		res.OpenAtEnd = true
		if history != nil && opts.EndTime > res.EndTime {
			ev.warn("区间末尾缺少主行情，未平仓部分按最近已知收盘价估值")
			res.UnclosedPositions = 1
			cash = equityAt(last)
		} else {
			closeLeg(candles[last].Close, last, ReasonEndOfData, endOfDataDetail(st.Position), 1)
			st.ConfirmExit()
		}
	}
	if len(cs.inputs) > 0 && len(candles) > 0 {
		res.MarketSnapshot = cs.marketSnapshot(ev, len(ev.Candles)-1)
	}
	res.Warnings = risk.warnings(ev.Warnings())
	res.FinalEquity = cash
	if len(candles) > 0 {
		res.EquityCurve[len(res.EquityCurve)-1].Equity = cash
	}
	res.Metrics = computeMetrics(res.Trades, res.EquityCurve, inPosBars, len(candles), cs.Def.Timeframe)
	if res.UnclosedPositions > 0 {
		res.Metrics.TotalPnL = res.FinalEquity - res.InitialCapital
	}
	return res, nil
}

// SizingNotional 统一仓位定容计算（回测与实盘共用）：
//   - fixedUsdt: 固定名义金额
//   - pctEquity: 按账户权益百分比
//   - riskPct:   以损定仓（目标风险预算 = 权益 × riskPct%，实际亏损可能超过预算）
func SizingNotional(def *Strategy, ev *Evaluator, idx int, equity, price float64) float64 {
	if def == nil || equity <= 0 || !formulaFinite(equity) {
		return 0
	}
	s := def.Position.Sizing
	switch s.Mode {
	case "pctEquity":
		return def.Position.FirstNotional(equity * s.Value / 100)
	case "riskPct":
		if def.Exits.StopLoss == nil || def.Exits.StopLoss.Value <= 0 || s.Value <= 0 {
			return 0
		}
		var stopPct float64
		if def.Exits.StopLoss.Mode == "atr" {
			if ev == nil || price <= 0 {
				return 0
			}
			atr, ok := ev.valueAt("atr", map[string]float64{"period": 14}, 0, idx)
			if !ok || atr <= 0 {
				return 0
			}
			stopPct = (def.Exits.StopLoss.Value * atr / price) * 100
		} else {
			stopPct = def.Exits.StopLoss.Value
		}
		if stopPct <= 0 {
			return 0
		}
		return def.Position.FirstNotional(equity * (s.Value / (stopPct + s.RiskBufferPct)))
	default: // fixedUsdt（缺省）
		v := s.Value
		if v <= 0 {
			v = equity
		}
		return def.Position.FirstNotional(v)
	}
}

func pctOf(pnl, base float64) float64 {
	if base <= 0 {
		return 0
	}
	return pnl / base * 100
}

func computeMetrics(trades []Trade, equity []EquityPoint, inPosBars, totalBars int, tf string) Metrics {
	return summarizeMetrics(len(trades), func(i int) Trade { return trades[i] }, equity, inPosBars, totalBars, tf)
}

type drawdown struct{ peak, maxPct float64 }

func (d *drawdown) observe(equity float64) {
	d.peak = max(d.peak, equity)
	if d.peak > 0 {
		d.maxPct = max(d.maxPct, (d.peak-equity)/d.peak*100)
	}
}

func summarizeMetrics(count int, trade func(int) Trade, equity []EquityPoint, inPosBars, totalBars int, tf string) Metrics {
	m := Metrics{TradeCount: count}
	wins, losses := 0, 0
	holdSum := 0.0
	for i := range count {
		t := trade(i)
		m.TotalPnL += t.PnL
		holdSum += float64(t.BarsHeld)
		if t.PnL > 0 {
			wins++
			m.GrossProfit += t.PnL
			m.AvgWinUsdt += t.PnL
		} else if t.PnL < 0 {
			losses++
			m.GrossLoss += -t.PnL
			m.AvgLossUsdt += -t.PnL
		}
	}
	if m.TradeCount > 0 {
		m.WinRatePct = float64(wins) / float64(m.TradeCount) * 100
		m.AvgHoldBars = holdSum / float64(m.TradeCount)
		m.ExpectancyUsdt = m.TotalPnL / float64(m.TradeCount)
	}
	if wins > 0 {
		m.AvgWinUsdt /= float64(wins)
	}
	if losses > 0 {
		m.AvgLossUsdt /= float64(losses)
	}
	if m.GrossLoss > 0 {
		m.ProfitFactor = m.GrossProfit / m.GrossLoss
	}
	// 最大回撤（权益曲线峰谷）。
	var dd drawdown
	for _, p := range equity {
		dd.observe(p.Equity)
	}
	m.MaxDrawdownPct = dd.maxPct
	if totalBars > 0 {
		m.ExposurePct = float64(inPosBars) / float64(totalBars) * 100
	}
	// 夏普：逐 bar 收益年化（365 日口径）。
	if len(equity) > 2 {
		var rets []float64
		for i := 1; i < len(equity); i++ {
			if equity[i-1].Equity > 0 {
				rets = append(rets, equity[i].Equity/equity[i-1].Equity-1)
			}
		}
		mean, sd := 0.0, 0.0
		for _, r := range rets {
			mean += r
		}
		if len(rets) > 0 {
			mean /= float64(len(rets))
		}
		for _, r := range rets {
			sd += (r - mean) * (r - mean)
		}
		if len(rets) > 0 {
			sd = math.Sqrt(sd / float64(len(rets)))
		}
		if sd > 0 {
			mins := IntervalMinutes(tf)
			if mins <= 0 {
				mins = 1
			}
			barsPerYear := 365 * 24 * 60 / float64(mins)
			m.Sharpe = mean / sd * math.Sqrt(barsPerYear)
		}
	}
	if len(equity) > 0 && equity[0].Equity > 0 {
		m.TotalReturnPct = (equity[len(equity)-1].Equity - equity[0].Equity) / equity[0].Equity * 100
	}
	return m
}
