package trading

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// 后台不使用前台扫描器的缓存、监控池或行情源。每根辅助行情最多在原交易环境
// 取一次，迟到的数据留到下次轮询重试。返回空值时独立止损和时间退出仍能执行。
func (s *backgroundSession) exitMarket(ctx context.Context, x *exchange, r route, p model.Position, plan *strategyx.CompiledStrategy, policy *strategyx.FrozenPolicy, main []model.Candle, end int64) *strategyx.MarketData {
	data := &strategyx.MarketData{Universe: policy.MonitorSymbols, Excluded: policy.MonitorExcluded, Series: make(map[strategyx.SeriesKey][]model.Candle)}
	keys := plan.MarketRequests(p.Symbol, data)
	// A frozen model may continue to read only its own public source minutes
	// after a switch. This pull belongs to the desk, never to a model request.
	minutes := strategyx.SeriesKey{Symbol: p.Symbol, Timeframe: "1m"}
	needMinutes := plan.Def.Timeframe != "1m" && slices.ContainsFunc(s.triggers, func(t strategyx.Trigger) bool { return t.Type == strategyx.TriggerExternal })
	if needMinutes && !slices.Contains(keys, minutes) {
		keys = append(keys, minutes)
	}
	history := func(key strategyx.SeriesKey) int {
		n := plan.MarketHistory(key)
		if key.Symbol == p.Symbol && s.lastClose[key.Timeframe] != 0 {
			n = min(n, model.MinuteHistoryLimit) + strategyx.CloseBacklog(key.Timeframe, s.lastClose[key.Timeframe], strategyx.MarketClosedAt(end, key.Timeframe))
		}
		if needMinutes && key == minutes {
			n = max(300, n)
		}
		return n
	}
	if len(keys) == 0 && !plan.UsesMarketUniverse() {
		return nil
	}
	pending := make([]strategyx.SeriesKey, 0, len(keys))
	for _, key := range keys {
		if key.Symbol == p.Symbol && key.Timeframe == plan.Def.Timeframe && len(main) >= history(key) {
			data.Series[key] = main
			continue
		}
		cached := s.references[key]
		width := int64(strategyx.IntervalMinutes(key.Timeframe)) * 60
		if len(cached) > 0 && cached[len(cached)-1].TS+width == strategyx.MarketClosedAt(end, key.Timeframe) {
			data.Series[key] = cached
			continue
		}
		pending = append(pending, key)
	}
	if len(pending) == 0 {
		return data
	}

	// 对辅助请求施加整批超时，不使用这个短超时提交退出委托。
	fetch, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	results := make([][]model.Candle, len(pending))
	workers := min(4, len(pending))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(pending) && fetch.Err() == nil; i += workers {
				key := pending[i]
				results[i] = x.exitHistory(fetch, r, p.Universe, key, end, history(key))
			}
		}()
	}
	wg.Wait()
	for i, key := range pending {
		data.Series[key] = results[i]
	}
	s.references = data.Series
	return data
}

// 独立于后台主图的 500 根窗口。分钟排名计算过去 24h 的成交额需要 1440 根。
func (x *exchange) exitHistory(ctx context.Context, r route, universe string, key strategyx.SeriesKey, asOf int64, n int) []model.Candle {
	var bars []model.Candle
	closed := strategyx.MarketClosedAt(asOf, key.Timeframe)
	q := params(key.Symbol)
	q.Set("interval", key.Timeframe)
	n = min(model.MinuteHistoryLimit, n)
	for len(bars) < n && ctx.Err() == nil {
		limit := min(1000, n-len(bars))
		q.Set("limit", strconv.Itoa(limit))
		q.Set("endTime", strconv.FormatInt(closed*1000-1, 10))
		var rows [][]any
		if err := x.call(ctx, universe, "GET", r.prefix+"/klines", q, false, &rows); err != nil {
			return nil
		}
		var page []model.Candle
		if universe == "coinm" {
			contract, _ := x.instrument(ctx, universe, key.Symbol)
			page = market.ParseInverseKlineRows(rows, contract.Unit)
		} else {
			page = market.ParseKlineRows(rows)
		}
		if len(page) == 0 || page[0].TS >= closed {
			break
		}
		bars = append(page, bars...)
		closed = page[0].TS
		if len(page) < limit {
			break
		}
	}
	return bars
}
