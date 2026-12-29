package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/labstack/echo/v4"

	"binance-trader/internal/strategyx"
)

const defaultReplayBars = 2000

// 不指定 membership 的旧单标的请求保留原有行为。新的回放路径不会引用今天的监控池。
type membershipRequest struct {
	Mode       string                   `json:"mode"`
	Snapshots  []strategyx.PoolSnapshot `json:"snapshots,omitempty"`
	Candidates []string                 `json:"candidates,omitempty"`
}

func (m *membershipRequest) UnmarshalJSON(b []byte) error {
	// at=0 是有效时间。省略 at 不能让快照意外覆盖整个回测区间。
	var in struct {
		Mode       string   `json:"mode"`
		Candidates []string `json:"candidates"`
		Snapshots  []struct {
			strategyx.PoolSnapshot
			At *int64 `json:"at"`
		} `json:"snapshots"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return err
	}
	*m = membershipRequest{Mode: in.Mode, Candidates: in.Candidates}
	for i, row := range in.Snapshots {
		if row.At == nil {
			return fmt.Errorf("membership.snapshots[%d].at 必须填写 Unix 秒时间戳", i)
		}
		if !row.Unknown && row.Symbols == nil {
			return fmt.Errorf("membership.snapshots[%d].symbols 不能为空值，已知空名单请填写 []", i)
		}
		row.PoolSnapshot.At = *row.At
		m.Snapshots = append(m.Snapshots, row.PoolSnapshot)
	}
	return nil
}

func invalidReplay(format string, args ...any) error {
	return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf(format, args...))
}

// 外部区间沿用主周期开盘时间。事件回放从第一根开盘起读取成分，普通回测从第一次收盘开始。
type replayWindow struct {
	first, last, period int64
	events              bool
}

func (w replayWindow) from() int64 {
	if w.events {
		return w.first
	}
	return w.first + w.period
}
func (w replayWindow) to() int64 { return w.last + w.period }

func replayBounds(req backtestRequest, tf string, now int64) (replayWindow, error) {
	w := replayWindow{period: int64(strategyx.IntervalMinutes(tf)) * 60}
	if req.StartTime < 0 || req.EndTime < 0 || req.StartTime > 253402300799 || req.EndTime > 253402300799 {
		return w, invalidReplay("startTime 和 endTime 必须是 Unix 秒时间戳")
	}
	w.last = strategyx.MarketClosedAt(now, tf) - w.period
	if req.EndTime > 0 {
		w.last = min(w.last, strategyx.MarketClosedAt(req.EndTime, tf))
	}
	w.first = w.last - int64(defaultReplayBars-1)*w.period
	if req.StartTime > 0 || w.first < 0 {
		w.first = strategyx.MarketClosedAt(req.StartTime, tf)
		if w.first < req.StartTime {
			w.first += w.period
		}
	}
	if w.first > w.last {
		return w, invalidReplay("所选区间没有已收盘的主周期 K 线")
	}
	if (w.last-w.first)/w.period+1 > backtestMaxBars {
		return w, invalidReplay("回测最多支持 %d 根主周期 K 线，请缩短回测区间", backtestMaxBars)
	}
	return w, nil
}

func (req backtestRequest) replaySettings() (membershipRequest, error) {
	m := membershipRequest{Mode: "fixed"}
	if req.Membership != nil {
		m = *req.Membership
	}
	if req.Portfolio != nil && req.IncludeCandles {
		return m, invalidReplay("组合回测不支持 includeCandles")
	}
	if req.Capital < 0 {
		return m, invalidReplay("capital 必须非负")
	}
	if req.FeeRate >= 1 || req.FeeRate < 0 && req.FeeRate != -1 {
		return m, invalidReplay("feeRate 必须在 [0,1) 内，或填 -1 关闭手续费")
	}
	if req.SlippageBps < 0 || req.SlippageBps >= 10000 {
		return m, invalidReplay("slippageBps 必须在 [0,10000) 内")
	}
	if m.Mode != "inline" && len(m.Snapshots) > 0 || m.Mode != "rebuild" && len(m.Candidates) > 0 {
		return m, invalidReplay("membership.snapshots 仅适用于 inline，membership.candidates 仅适用于 rebuild")
	}
	switch m.Mode {
	case "fixed", "recorded":
	case "inline":
		if len(m.Snapshots) == 0 || len(m.Snapshots) > backtestMaxBars {
			return m, invalidReplay("membership.snapshots 需要 1 到 %d 条历史记录", backtestMaxBars)
		}
	case "rebuild":
		if len(m.Candidates) == 0 || len(m.Candidates) > maxBacktestSeries {
			return m, invalidReplay("membership.candidates 需要 1 到 %d 个历史候选标的", maxBacktestSeries)
		}
		var err error
		m.Candidates, err = strategyx.NormalizeMarketSymbols(m.Candidates)
		if err != nil {
			return m, invalidReplay("membership.candidates 无效，%v", err)
		}
	default:
		return m, invalidReplay("membership.mode 请选择 fixed、recorded、inline 或 rebuild")
	}
	return m, nil
}

// 先解析完整时间线再裁剪，避免把原本已结束的成分延续到更晚。
func (h *backtestHistory) attachHistory(rows []strategyx.PoolSnapshot, w replayWindow) error {
	full, err := strategyx.NewPoolHistory(rows)
	if err != nil {
		return invalidReplay("监控池历史成分无效，%v", err)
	}
	if w.events {
		h.market.History = full.EventWindow(w.from(), w.to())
	} else {
		effective, _ := full.Timeline(w.from(), w.to(), w.period)
		h.market.History, err = strategyx.NewPoolHistory(effective)
		if err != nil {
			return err
		}
	}
	if !h.market.History.HasKnown(w.from(), w.to()) {
		return invalidReplay("回测期间没有可用的历史监控池成分，请调整时间段、提供 inline 快照或用 rebuild 指定候选标的并补齐 24 小时成交额历史")
	}
	return nil
}

func (s *Server) replayHistory(m membershipRequest, universe string, w replayWindow) (*backtestHistory, error) {
	h := &backtestHistory{market: &strategyx.MarketData{}}
	switch m.Mode {
	case "rebuild":
		if w.events && (w.to()-w.from())/w.period >= backtestMaxBars {
			return nil, invalidReplay("事件回放重建监控池需额外计算首根开盘时的成分，最多支持 %d 根主周期 K 线，请缩短回测区间", backtestMaxBars-1)
		}
	case "inline":
		return h, h.attachHistory(m.Snapshots, w)
	case "recorded":
		if s.poolHistory == nil {
			return nil, invalidReplay("未启用本地监控池历史记录，请提供 inline 快照或用 rebuild 指定候选标的")
		}
		rows, err := s.poolHistory.Range(universe, w.from(), w.to())
		if err != nil {
			slog.Warn("read monitoring pool history failed", "universe", universe, "err", err)
			return nil, echo.NewHTTPError(http.StatusInternalServerError, "读取历史监控池记录失败，请缩短区间或检查服务日志")
		}
		return h, h.attachHistory(rows, w)
	}
	return h, nil
}

// 有效期空洞在报告中显式标为未知。若展开后超过导入上限，可只导出带
// until 的有效段，重新导入时仍会还原相同的未知时段。
func (h *backtestHistory) exportMembership(rows []strategyx.PoolSnapshot) []strategyx.PoolSnapshot {
	if len(rows) <= backtestMaxBars {
		return rows
	}
	rows = slices.DeleteFunc(rows, func(row strategyx.PoolSnapshot) bool { return row.Unknown })
	if len(rows) > backtestMaxBars {
		h.warnings = append(h.warnings, "历史成分超过导入上限，请分段导出后回放")
	}
	return rows
}

func (req backtestRequest) replayTargets(m membershipRequest, cs *strategyx.CompiledStrategy, h *backtestHistory, w replayWindow) ([]string, error) {
	symbols := []string{req.Symbol}
	if p := req.Portfolio; p != nil {
		symbols = p.Symbols
		if len(symbols) == 0 {
			if p.Allocation == "weights" && m.Mode != "fixed" {
				return nil, invalidReplay("使用自定义权重和动态成分时请明确填写 portfolio.symbols")
			}
			switch m.Mode {
			case "fixed":
				for _, current := range append([]*strategyx.CompiledStrategy{cs}, req.AdditionalStrategies...) {
					if current.Def.Scope.Type == "symbol" {
						symbols = append(symbols, current.Def.Scope.Symbols...)
					}
				}
				if len(req.AdditionalStrategies) > 0 {
					// Explicit scopes may overlap. Only the execution plan is
					// deduplicated, each definition keeps its original scope.
					for i, sym := range symbols {
						symbols[i] = strings.ToUpper(strings.TrimSpace(sym))
					}
					slices.Sort(symbols)
					symbols = slices.Compact(symbols)
				}
			case "rebuild":
				symbols = m.Candidates
			default:
				symbols = h.market.History.Symbols(w.from(), w.to())
			}
		}
	}
	if len(symbols) == 0 {
		return nil, invalidReplay("回测期间没有可交易标的，请填写 portfolio.symbols 或调整成员范围")
	}
	if len(symbols) > maxBacktestSeries {
		return nil, invalidReplay("组合标的超过 %d 个，请缩小交易范围", maxBacktestSeries)
	}
	targets, err := strategyx.NormalizeMarketSymbols(symbols)
	if err != nil {
		return nil, invalidReplay("回测交易对无效，%v", err)
	}
	if p := req.Portfolio; p != nil {
		p.Symbols = targets
		if err := strategyx.ValidatePortfolio(*p); err != nil {
			return nil, invalidReplay("资金分配配置无效，%v", err)
		}
	}
	return targets, nil
}

func (s *Server) runPoolBacktest(ctx context.Context, kf KlinesFetcher, cs *strategyx.CompiledStrategy, req backtestRequest, now int64) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := replayBounds(req, cs.Def.Timeframe, now)
	w.events = cs.Def.UsesEvents() || slices.ContainsFunc(req.AdditionalStrategies, func(c *strategyx.CompiledStrategy) bool { return c.Def.UsesEvents() })
	if err != nil {
		return nil, err
	}
	m, err := req.replaySettings()
	if err != nil {
		return nil, err
	}
	cfg := s.cfg.Get()
	if req.Universe != cfg.Market.Universe {
		return nil, echo.NewHTTPError(http.StatusConflict, "行情市场已切换")
	}
	h, err := s.replayHistory(m, req.Universe, w)
	if err != nil {
		return nil, err
	}
	deriveTargets := req.Portfolio != nil && len(req.Portfolio.Symbols) == 0 && m.Mode == "rebuild"
	targets, err := req.replayTargets(m, cs, h, w)
	if err != nil {
		return nil, err
	}
	if m.Mode == "fixed" {
		if err := h.attachHistory([]strategyx.PoolSnapshot{{At: w.from(), Symbols: targets}}, w); err != nil {
			return nil, err
		}
	}
	candles, err := h.loadReplay(ctx, kf, cs, cfg, w, targets, m.Candidates, req.AdditionalStrategies...)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts := strategyx.BacktestOptions{EventReplay: req.EventReplay, Execution: req.Execution, AdditionalStrategies: req.AdditionalStrategies, Market: h.market, Capital: req.Capital, FeeRate: req.FeeRate, SlippageBps: req.SlippageBps, StartTime: w.first, EndTime: w.last}
	if p := req.Portfolio; p != nil {
		if deriveTargets {
			p.Symbols = h.market.History.Symbols(w.from(), w.to())
			if len(p.Symbols) == 0 {
				return nil, invalidReplay("重建的监控池无可交易成员，请检查候选标的和筛选条件")
			}
			for sym := range candles {
				if _, ok := slices.BinarySearch(p.Symbols, sym); !ok {
					delete(candles, sym)
				}
			}
		}
		result, err := strategyx.RunPortfolioBacktest(ctx, cs, candles, opts, *p)
		if err != nil {
			return nil, invalidReplay("组合回测失败，%v", err)
		}
		result.MembershipMode = m.Mode
		result.Membership = h.exportMembership(result.Membership)
		result.Warnings = append(h.warnings, result.Warnings...)
		return result, nil
	}
	main := candles[req.Symbol]
	if len(main) == 0 {
		return nil, invalidReplay("所选区间内没有 %s 的已收盘行情", req.Symbol)
	}
	// 单标的只回测实际行情。有记录的时刻若都落在上市前或行情缺口，不能返回一次看似有效的零交易回测。
	covered := false
	for _, c := range main {
		// 文件事件和独立小周期收盘都可能落在两次主周期收盘之间。
		from := c.TS + w.period
		if w.events {
			from = c.TS
		}
		if h.market.History.HasKnown(from, c.TS+w.period) {
			covered = true
			break
		}
	}
	if !covered {
		return nil, invalidReplay("%s 的实际行情与历史监控池成分没有重叠，请调整时间段、提供 inline 快照或用 rebuild 指定候选标的", req.Symbol)
	}
	result, err := strategyx.RunBacktestContext(ctx, cs, req.Symbol, main, opts)
	if err != nil {
		if cs.Def.UsesEvents() || req.Execution != nil {
			return nil, invalidReplay("事件回放失败，%v", err)
		}
		return nil, err
	}
	result.MembershipMode = m.Mode
	result.Membership = h.exportMembership(result.Membership)
	if req.IncludeCandles {
		result.Candles = main
	}
	result.Warnings = append(h.warnings, result.Warnings...)
	return result, nil
}
