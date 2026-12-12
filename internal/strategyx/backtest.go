package strategyx

import (
	"fmt"
	"math"

	"binance-trader/internal/model"
)

// BacktestOptions 回测参数。FeeRate==0 取默认 0.001（与影子账本一致），负数视为 0。
type BacktestOptions struct {
	Capital     float64
	FeeRate     float64
	SlippageBps float64
}

type Trade struct {
	Side          string  `json:"side"`
	RuleID        string  `json:"ruleId,omitempty"`
	RuleName      string  `json:"ruleName,omitempty"`
	EntryTime     int64   `json:"entryTime"`
	EntryIndex    int     `json:"entryIndex"`
	EntryPrice    float64 `json:"entryPrice"`
	ExitTime      int64   `json:"exitTime"`
	ExitIndex     int     `json:"exitIndex"`
	ExitPrice     float64 `json:"exitPrice"`
	Qty           float64 `json:"qty"`
	EntryNotional float64 `json:"entryNotionalUsdt"`
	EntryReason   string  `json:"entryReason"`
	EntryDetail   string  `json:"entryDetail,omitempty"`
	ExitReason    string  `json:"exitReason"`
	ExitDetail    string  `json:"exitDetail,omitempty"`
	PnL           float64 `json:"pnlUsdt"`
	PnLPct        float64 `json:"pnlPct"`
	Fees          float64 `json:"feesUsdt"`
	BarsHeld      int     `json:"barsHeld"`
}

// Marker 图表交易标记（前端据此构建 lightweight-charts markers）。
// reverseLong/reverseShort 由同根反手（exit+entry）合并产生，避免同一 K 线上叠出双 B / 双 S。
type Marker struct {
	Time   int64   `json:"time"`
	Index  int     `json:"index"`
	Kind   string  `json:"kind"` // entryLong|entryShort|exitLong|exitShort|reverseLong|reverseShort|scaleOut|activated|armed
	Side   string  `json:"side,omitempty"`
	Price  float64 `json:"price"`
	Reason string  `json:"reason"`
	PnLPct float64 `json:"pnlPct,omitempty"`
}

// ActivationRecord 回测期间标的触发「动态异动入池」的区间摘要。
type ActivationRecord struct {
	Time         int64   `json:"time"`
	Index        int     `json:"index"`
	Price        float64 `json:"price"`
	EndTime      int64   `json:"endTime,omitempty"`
	EndIndex     int     `json:"endIndex,omitempty"`
	HoldBars     int     `json:"holdBars"`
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
	StrategyID     string        `json:"strategyId"`
	Symbol         string        `json:"symbol"`
	Interval       string        `json:"interval"`
	Bars           int           `json:"bars"`
	StartTime      int64         `json:"startTime"`
	EndTime        int64         `json:"endTime"`
	InitialCapital float64       `json:"initialCapital"`
	FinalEquity    float64       `json:"finalEquity"`
	OpenAtEnd      bool          `json:"openAtEnd"`
	Trades         []Trade            `json:"trades"`
	Markers        []Marker           `json:"markers"`
	Activations    []ActivationRecord `json:"activations"`
	Candles        []model.Candle     `json:"candles,omitempty"`
	EquityCurve    []EquityPoint      `json:"equityCurve"`
	Metrics        Metrics       `json:"metrics"`
}

// RunBacktest 对整段 K 线回测：与实盘共用 Engine.Step 决策，信号在 bar i 收盘判定、
// 成交于 bar i+1 开盘（防未来函数），成交价含滑点。执行顺序逐 bar：先以开盘价落实
// 上根信号的挂起事件，再对已收盘 bar 作新判定。
func RunBacktest(cs *CompiledStrategy, symbol string, candles []model.Candle, opts BacktestOptions) *BacktestResult {
	capital := opts.Capital
	if capital <= 0 {
		capital = 100000
	}
	feeRate := opts.FeeRate
	if feeRate == 0 {
		feeRate = 0.001
	}
	if feeRate < 0 {
		feeRate = 0
	}
	slip := opts.SlippageBps / 10000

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
	st := NewState(symbol)
	cash := capital
	var posQty, entryFeeTotal, entryQtyTotal float64
	var curRuleName, curEntryDetail string
	var pending []Event
	inPosBars := 0
	activeRecIdx := -1

	equityAt := func(i int) float64 {
		if st.Position == nil || posQty <= 0 {
			return cash
		}
		closePx := candles[i].Close
		if st.Position.Side == SideShort {
			remOpenFee := 0.0
			if entryQtyTotal > 0 {
				remOpenFee = entryFeeTotal * (posQty / entryQtyTotal)
			}
			return cash + posQty*st.Position.EntryPrice + posQty*(st.Position.EntryPrice-closePx) - remOpenFee
		}
		return cash + posQty*closePx
	}
	fillPrice := func(px float64, adverseUp bool) float64 {
		if adverseUp {
			return px * (1 + slip)
		}
		return px * (1 - slip)
	}

	closeLeg := func(fillFx float64, exitIdx int, reason, exitDetail string, frac float64) {
		pos := st.Position
		legQty := posQty * frac
		if legQty <= 0 || entryQtyTotal <= 0 {
			return
		}
		entryPx := pos.EntryPrice
		var gross float64
		if pos.Side == SideShort {
			gross = legQty * (entryPx - fillFx)
		} else {
			gross = legQty * (fillFx - entryPx)
		}
		openFeeLeg := entryFeeTotal * (legQty / entryQtyTotal)
		closeFee := legQty * fillFx * feeRate
		pnl := gross - openFeeLeg - closeFee
		// 现金回流与执行账本一致：多头入场已扣名义+开仓费；空头入场只占保证金，平仓补扣双边费。
		if pos.Side == SideShort {
			cash += legQty*entryPx + gross - closeFee - openFeeLeg
		} else {
			cash += legQty*fillFx - closeFee
		}
		entryReason := ReasonSignal
		if pos.RuleID == ActivationRuleID {
			entryReason = ReasonActivation
		}
		entryDetail := curEntryDetail
		if entryDetail == "" {
			entryDetail = ExitReasonLabel(entryReason, pos.Side)
		}
		if exitDetail == "" {
			exitDetail = ExitReasonLabel(reason, pos.Side)
		}
		notional := legQty * entryPx
		res.Trades = append(res.Trades, Trade{
			Side: pos.Side, RuleID: pos.RuleID, RuleName: curRuleName,
			EntryTime: pos.EntryTime, EntryIndex: pos.EntryIdx, EntryPrice: entryPx,
			ExitTime: candles[exitIdx].TS, ExitIndex: exitIdx, ExitPrice: fillFx,
			Qty: legQty, EntryNotional: notional,
			EntryReason: entryReason, EntryDetail: entryDetail,
			ExitReason: reason, ExitDetail: exitDetail,
			PnL: pnl, PnLPct: pctOf(pnl, notional), Fees: openFeeLeg + closeFee,
			BarsHeld: exitIdx - pos.EntryIdx,
		})
		mkKind := "exitLong"
		if pos.Side == SideShort {
			mkKind = "exitShort"
		}
		if reason == ReasonScaleOut {
			mkKind = "scaleOut"
		}
		res.Markers = append(res.Markers, Marker{
			Time: candles[exitIdx].TS, Index: exitIdx, Kind: mkKind,
			Price: fillFx, Reason: reason, PnLPct: pctOf(pnl, notional),
		})
		posQty -= legQty
	}

	for i := range candles {
		// 1) 落实上根信号：以本根开盘价成交（含滑点）。
		revExitMarkerIdx := -1
		for _, e := range pending {
			openPx := candles[i].Open
			switch e.Kind {
			case "entry":
				if st.Position != nil {
					continue
				}
				eq := cash
				notional := SizingNotional(cs.Def, ev, e.Index, eq, openPx)
				if notional > eq {
					notional = eq
				}
				if e.Side == SideLong && feeRate > 0 && notional*(1+feeRate) > cash {
					notional = cash / (1 + feeRate)
				}
				if notional <= 0 || openPx <= 0 {
					continue
				}
				adverseUp := e.Side == SideLong
				fx := fillPrice(openPx, adverseUp)
				qty := notional / fx
				fee := notional * feeRate
				if e.Side == SideShort {
					cash -= notional
				} else {
					cash -= notional + fee
				}
				posQty, entryFeeTotal, entryQtyTotal = qty, fee, qty
				curRuleName = e.RuleName
				if curRuleName == "" {
					curRuleName = e.RuleID
				}
				curEntryDetail = e.Detail
				st.ConfirmEntry(e.Side, e.RuleID, i, candles[i].TS, fx)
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
				fx := fillPrice(openPx, adverseUp)
				beforeLen := len(res.Markers)
				closeLeg(fx, i, e.Reason, e.Detail, 1)
				if e.Reason == ReasonReverse && len(res.Markers) > beforeLen {
					revExitMarkerIdx = len(res.Markers) - 1
				}
				st.ConfirmExit()
				posQty, entryFeeTotal, entryQtyTotal = 0, 0, 0
				curRuleName, curEntryDetail = "", ""
			case "scaleOut":
				if st.Position == nil || e.Fraction <= 0 {
					continue
				}
				adverseUp := st.Position.Side == SideShort
				fx := fillPrice(openPx, adverseUp)
				closeLeg(fx, i, ReasonScaleOut, e.Detail, e.Fraction)
				if posQty <= 1e-12 {
					st.ConfirmExit()
					posQty, entryFeeTotal, entryQtyTotal = 0, 0, 0
					curRuleName, curEntryDetail = "", ""
				}
			}
		}
		pending = nil

		// 2) 已收盘 bar 判定（最后一根不判定：无次根可成交）。
		if i < len(candles)-1 {
			prevActIdx := st.ActivatedIdx
			prevArmed := st.Armed
			pending = eng.Step(st, ev, i)
			if cs.Def.Activation != nil {
				if st.ActivatedIdx == i && st.ActivatedIdx != prevActIdx {
					actReason := fmt.Sprintf("异动入池（保持%d根）", cs.Def.Activation.HoldBars)
					res.Markers = append(res.Markers, Marker{
						Time: candles[i].TS, Index: i, Kind: "activated",
						Price: candles[i].Close, Reason: actReason,
					})
					res.Activations = append(res.Activations, ActivationRecord{
						Time: candles[i].TS, Index: i, Price: candles[i].Close,
						EndTime: candles[i].TS, EndIndex: i,
						HoldBars: cs.Def.Activation.HoldBars, Reason: actReason,
					})
					activeRecIdx = len(res.Activations) - 1
				}
				if activeRecIdx >= 0 && st.ActiveUntilIdx >= i {
					res.Activations[activeRecIdx].EndIndex = i
					res.Activations[activeRecIdx].EndTime = candles[i].TS
				}
				if activeRecIdx >= 0 && i > st.ActiveUntilIdx {
					activeRecIdx = -1
				}
			}
			if st.Armed != nil && st.Armed.ArmedIdx == i && (prevArmed == nil || prevArmed.ArmedIdx != i) {
				res.Markers = append(res.Markers, Marker{
					Time: candles[i].TS, Index: i, Kind: "armed", Side: st.Armed.Side,
					Price: candles[i].Close, Reason: fmt.Sprintf("前置触发(%s) · 观察期", st.Armed.Side),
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
		closeLeg(candles[last].Close, last, ReasonEndOfData, fmt.Sprintf("回测区间结束按末根收盘价强制平%s", SideZh(st.Position.Side)), 1)
		st.ConfirmExit()
	}
	res.FinalEquity = cash
	if len(candles) > 0 {
		res.EquityCurve[len(res.EquityCurve)-1].Equity = cash
	}
	res.Metrics = computeMetrics(res.Trades, res.EquityCurve, inPosBars, len(candles), cs.Def.Timeframe)
	return res
}

// SizingNotional 统一仓位定容计算（回测与实盘共用）：
//   - fixedUsdt: 固定名义金额
//   - pctEquity: 按账户权益百分比
//   - riskPct:   以损定仓（单笔最大亏损 = 权益 × riskPct%，按固定%或 ATR(14) 止损距离反推名义金额）
func SizingNotional(def *Strategy, ev *Evaluator, idx int, equity, price float64) float64 {
	if def == nil || equity <= 0 {
		return 0
	}
	s := def.Position.Sizing
	switch s.Mode {
	case "pctEquity":
		return equity * s.Value / 100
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
		return equity * (s.Value / 100) / (stopPct / 100)
	default: // fixedUsdt（缺省）
		v := s.Value
		if v <= 0 {
			v = equity
		}
		return v
	}
}

func pctOf(pnl, base float64) float64 {
	if base <= 0 {
		return 0
	}
	return pnl / base * 100
}

func computeMetrics(trades []Trade, equity []EquityPoint, inPosBars, totalBars int, tf string) Metrics {
	m := Metrics{TradeCount: len(trades)}
	wins, losses := 0, 0
	holdSum := 0.0
	for _, t := range trades {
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
	peak, maxDD := 0.0, 0.0
	for _, p := range equity {
		if p.Equity > peak {
			peak = p.Equity
		}
		if peak > 0 {
			dd := (peak - p.Equity) / peak * 100
			if dd > maxDD {
				maxDD = dd
			}
		}
	}
	m.MaxDrawdownPct = maxDD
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
		mean /= float64(len(rets))
		for _, r := range rets {
			sd += (r - mean) * (r - mean)
		}
		sd = math.Sqrt(sd / float64(len(rets)))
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
