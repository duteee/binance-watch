package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/labstack/echo/v4"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

const (
	maxBacktestSeries     = 128
	maxBacktestExtraPages = 512
	backtestWorkers       = 4
)

type backtestHistory struct {
	candles  []model.Candle
	market   *strategyx.MarketData
	warnings []string
}

// 整次回测沿用同一个市场行情源、监控池快照和收盘截止时间。
// 主图仍按请求的开盘时间区间交易，预热根仅供来源、排名使用。
func (s *Server) backtestHistory(ctx context.Context, kf KlinesFetcher, cs *strategyx.CompiledStrategy, req backtestRequest, nowSec int64) (*backtestHistory, error) {
	h := &backtestHistory{}
	var keys []strategyx.SeriesKey
	events := cs.Def.UsesEvents()
	minVolume := cs.Def.Filters.MinQuoteVolume24h
	if len(cs.Def.Sources)+len(cs.Def.Rankings) > 0 || events {
		if err := s.snapshotBacktestMarket(h, cs, req.Universe); err != nil {
			return nil, err
		}
		keys = cs.MarketRequests(req.Symbol, h.market)
		if events && minVolume != nil && *minVolume > 0 && cs.Def.Timeframe == "1w" {
			day := strategyx.SeriesKey{Symbol: req.Symbol, Timeframe: "1d"}
			if !slices.Contains(keys, day) {
				keys = append(keys, day)
			}
		}
		if len(keys) > maxBacktestSeries {
			return nil, echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("回测需 %d 组辅助行情，最多支持 %d 组，请缩小排名标的范围或减少引用的周期", len(keys), maxBacktestSeries))
		}
	}

	main := strategyx.SeriesKey{Symbol: req.Symbol, Timeframe: cs.Def.Timeframe}
	minutes := strategyx.IntervalMinutes(main.Timeframe)
	interval := int64(minutes) * 60
	end := nowSec - interval
	if req.EndTime > 0 {
		end = min(end, req.EndTime)
	}
	mainHistory := 0
	if slices.Contains(keys, main) {
		mainHistory = cs.MarketHistory(main)
	}
	// 主图过滤和榜单过滤都只使用历史成交额，且可能使用不同的周期。
	if minVolume != nil && *minVolume > 0 &&
		(events || len(keys) > 0 || cs.UsesMarketUniverse()) && minutes > 0 && 1440%minutes == 0 {
		mainHistory = max(mainHistory, 1440/minutes)
	}
	warmup := max(0, mainHistory-1)
	if events {
		// 首根主柱内的事件只能使用开盘之前已收盘的行情，与其他排名成员使用相同截止时刻。
		warmup = mainHistory
	}
	if warmup > maxBacktestExtraPages*backtestPageLimit {
		return nil, historyLimitError()
	}
	from := max(0, max(0, req.StartTime)-int64(warmup)*interval)
	all, err := fetchBacktestCandles(ctx, kf, main, from, end, backtestMaxBars+warmup)
	if err != nil {
		return nil, err
	}
	h.candles = all[max(0, len(all)-backtestMaxBars):]
	for len(h.candles) > 0 && h.candles[0].TS < req.StartTime {
		h.candles = h.candles[1:]
	}
	if len(h.candles) == 0 || h.market == nil {
		return h, nil
	}

	// 用实际主图首、尾根的收盘时刻规划每个周期。小周期可能需要超过 15000 根，
	// 按总页数限制整个请求，不能截掉前段数据或删减排名成员。
	firstClose := h.candles[0].TS + interval
	lastClose := h.candles[len(h.candles)-1].TS + interval
	if events {
		firstClose -= interval
	}
	if mainHistory > 0 {
		h.addSeries(main, all, max(0, firstClose-int64(mainHistory)*interval), lastClose-interval, nil)
	}
	pages := historyPages(warmup)
	jobs := make([]historyJob, 0, len(keys))
	for _, key := range keys {
		if key == main {
			continue
		}
		job, err := newHistoryJob(key, cs.MarketHistory(key), firstClose, lastClose, &pages)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := fetchHistoryJobs(ctx, kf, jobs); err != nil {
		return nil, err
	}
	for _, job := range jobs {
		h.addSeries(job.key, job.result, job.start, job.end, job.err)
	}
	return h, nil
}

func historyPages(bars int) int {
	return (bars + backtestPageLimit - 1) / backtestPageLimit
}

func historyLimitError() error {
	return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("辅助历史行情超过 %d 页，请缩短回测区间、减少排名标的或改用更大的辅助周期", maxBacktestExtraPages))
}

func (s *Server) snapshotBacktestMarket(h *backtestHistory, cs *strategyx.CompiledStrategy, universe string) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if universe != s.cfg.Get().Market.Universe {
		return echo.NewHTTPError(http.StatusConflict, "行情市场已切换")
	}
	h.market = &strategyx.MarketData{Series: make(map[strategyx.SeriesKey][]model.Candle)}
	if len(cs.Def.Rankings) == 0 {
		return nil
	}
	for _, meta := range s.engine.Metas() {
		if meta.ExitOnly {
			h.market.Excluded = append(h.market.Excluded, meta.Symbol)
		} else {
			h.market.Universe = append(h.market.Universe, meta.Symbol)
		}
	}
	if cs.UsesMarketUniverse() {
		msg := fmt.Sprintf("排名采用回测启动时的监控池快照（%d 个候选标的），无法还原历史成员变动，可能存在幸存者偏差", len(h.market.Universe))
		if len(h.market.Universe) == 0 {
			msg = "当前监控池为空，默认排名不可用，请指定排名标的或等待监控池就绪"
		}
		h.warnings = append(h.warnings, msg)
	}
	return nil
}

type historyJob struct {
	key        strategyx.SeriesKey
	start, end int64
	bars       int
	result     []model.Candle
	err        error
}

// 首尾决策时刻都可能落在辅助周期内部。先对齐到已收盘边界，再将预热和交易区间统一计入页数预算。
func newHistoryJob(key strategyx.SeriesKey, n int, firstClose, lastClose int64, pages *int) (historyJob, error) {
	if n > maxBacktestExtraPages*backtestPageLimit {
		return historyJob{}, historyLimitError()
	}
	period := int64(strategyx.IntervalMinutes(key.Timeframe)) * 60
	start := max(0, strategyx.MarketClosedAt(firstClose, key.Timeframe)-int64(n)*period)
	stop := strategyx.MarketClosedAt(lastClose, key.Timeframe) - period
	count := max(0, int((stop-start)/period+1))
	*pages += historyPages(count)
	if *pages > maxBacktestExtraPages {
		return historyJob{}, historyLimitError()
	}
	return historyJob{key: key, start: start, end: stop, bars: count}, nil
}

// 各任务只写自己的结果，汇总和告警按依赖顺序进行，与网络返回顺序无关。
func fetchHistoryJobs(ctx context.Context, kf KlinesFetcher, jobs []historyJob) error {
	var wg sync.WaitGroup
	workers := min(len(jobs), backtestWorkers)
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(jobs) && ctx.Err() == nil; i += workers {
				j := &jobs[i]
				j.result, j.err = fetchBacktestCandles(ctx, kf, j.key, j.start, j.end, j.bars)
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

func (h *backtestHistory) addSeries(key strategyx.SeriesKey, bars []model.Candle, start, end int64, err error) {
	h.market.Series[key] = bars
	period := int64(strategyx.IntervalMinutes(key.Timeframe)) * 60
	var issues []string
	switch {
	case err != nil:
		issues = append(issues, "历史行情拉取失败")
	case len(bars) == 0:
		issues = append(issues, "缺少历史行情")
	default:
		if bars[0].TS > start {
			issues = append(issues, "起始段或历史预热数据不足")
		}
		for i := 1; i < len(bars); i++ {
			if bars[i].TS-bars[i-1].TS != period {
				issues = append(issues, "历史行情存在缺口")
				break
			}
		}
		if bars[len(bars)-1].TS < end {
			issues = append(issues, "尾段历史行情不完整")
		}
	}
	if len(issues) > 0 {
		h.warnings = append(h.warnings, fmt.Sprintf("%s %s %s，缺失时段的相关值按未知处理", key.Symbol, key.Timeframe, strings.Join(issues, "、")))
	}
}
