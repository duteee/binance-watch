package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/universehistory"
)

// 同一交易对和周期只取一次，主图、排名、参考行情、成分重建共享最长预热。
// 重建时还没有历史名单，先以全部历史候选规划数据，不能根据今日可交易标的缩小集合。
func replayJobs(cs *strategyx.CompiledStrategy, m *strategyx.MarketData, w replayWindow, targets, candidates []string, additional ...*strategyx.CompiledStrategy) ([]historyJob, error) {
	if len(candidates) > 0 {
		potential, err := strategyx.NewPoolHistory([]strategyx.PoolSnapshot{{At: w.from(), Symbols: candidates}})
		if err != nil {
			return nil, err
		}
		m = &strategyx.MarketData{History: potential}
	}
	windows := map[strategyx.SeriesKey]int{}
	strategies := append([]*strategyx.CompiledStrategy{cs}, additional...)
	needsVolume := false
	for _, c := range strategies {
		for _, key := range c.MarketRequestsFor(targets, m) {
			windows[key] = max(windows[key], c.MarketHistory(key))
		}
		if threshold := c.Def.Filters.MinQuoteVolume24h; threshold != nil && *threshold > 0 {
			needsVolume = true
		}
	}
	tf := volumeTimeframe(cs.Def.Timeframe)
	day := 1440 / strategyx.IntervalMinutes(tf)
	for _, s := range targets {
		k := strategyx.SeriesKey{Symbol: s, Timeframe: cs.Def.Timeframe}
		windows[k] = max(windows[k], 1)
		if needsVolume {
			k.Timeframe = tf
			windows[k] = max(windows[k], day)
		}
	}
	for _, s := range candidates {
		k := strategyx.SeriesKey{Symbol: s, Timeframe: tf}
		windows[k] = max(windows[k], day)
	}
	if len(windows) > maxBacktestSeries {
		return nil, invalidReplay("回测需 %d 组历史行情，最多支持 %d 组，请缩小组合、候选标的或排名范围", len(windows), maxBacktestSeries)
	}
	keys := slices.SortedFunc(maps.Keys(windows), func(a, b strategyx.SeriesKey) int {
		if a.Symbol != b.Symbol {
			return strings.Compare(a.Symbol, b.Symbol)
		}
		return strings.Compare(a.Timeframe, b.Timeframe)
	})
	jobs := make([]historyJob, 0, len(windows))
	pages := 0
	for _, key := range keys {
		job, err := newHistoryJob(key, windows[key], w.from(), w.to(), &pages)
		if err != nil {
			return nil, invalidReplay("组合和联动行情合计超过 %d 页，请缩短回测区间、减少标的或增大周期", maxBacktestExtraPages)
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// 周线的成交额包含完整 7 天。重建监控池和主图筛选都用周线收盘时可见的最近一根日线。
func volumeTimeframe(tf string) string {
	if tf == "1w" {
		return "1d"
	}
	return tf
}

func (h *backtestHistory) loadReplay(ctx context.Context, kf KlinesFetcher, cs *strategyx.CompiledStrategy, cfg config.Config, w replayWindow, targets, candidates []string, additional ...*strategyx.CompiledStrategy) (map[string][]model.Candle, error) {
	jobs, err := replayJobs(cs, h.market, w, targets, candidates, additional...)
	if err != nil {
		return nil, err
	}
	if err := fetchHistoryJobs(ctx, kf, jobs); err != nil {
		return nil, err
	}
	h.market.Series = make(map[strategyx.SeriesKey][]model.Candle, len(jobs))
	tf := cs.Def.Timeframe
	rebuildTF := volumeTimeframe(tf)
	main := make(map[string][]model.Candle, len(targets))
	rebuild := make(map[string][]model.Candle, len(candidates))
	for _, j := range jobs {
		k := j.key
		_, primary := slices.BinarySearch(targets, k.Symbol)
		_, candidate := slices.BinarySearch(candidates, k.Symbol)
		primary = primary && k.Timeframe == tf
		candidate = candidate && k.Timeframe == rebuildTF
		// 主行情和重建候选拉取失败时不能当作该标的当年尚未上市。
		if (primary || candidate) && j.err != nil {
			return nil, fmt.Errorf("%s %s 历史行情拉取失败，%w", k.Symbol, k.Timeframe, j.err)
		}
		h.addSeries(k, j.result, j.start, j.end, j.err)
		if candidate {
			rebuild[k.Symbol] = j.result
		}
		if primary {
			first := sort.Search(len(j.result), func(i int) bool { return j.result[i].TS >= w.first })
			main[k.Symbol] = j.result[first:]
		}
	}
	if len(candidates) > 0 {
		rows, err := universehistory.Rebuild(ctx, cfg, tf, w.from(), w.to(), rebuild)
		if err != nil {
			return nil, invalidReplay("重建监控池失败，%v", err)
		}
		h.warnings = append(h.warnings, "按指定历史候选、当前筛选规则及各时点已收盘的 24 小时成交额估算监控池。结果受候选范围影响，无法还原当时的交易权限和规则变动。")
		if err := h.attachHistory(rows, w); err != nil {
			return nil, err
		}
	}
	return main, nil
}
