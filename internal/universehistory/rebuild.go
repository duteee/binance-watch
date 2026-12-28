package universehistory

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"binance-trader/internal/config"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// Rebuild 根据调用方提供的完整候选和固定筛选配置，在每个决策收盘估算监控池。
// 每个成员均须具备连续 24 小时成交额；哪怕只缺一只也不能把其余标的推入前 N。
// 此方法不读取实时市场状态，无法推断过去的交易权限、上下架信息或当时的配置。
func Rebuild(ctx context.Context, cfg config.Config, timeframe string, from, to int64, bars map[string][]model.Candle) ([]strategyx.PoolSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	period := int64(strategyx.IntervalMinutes(timeframe)) * 60
	if !config.ValidUniverse(cfg.Market.Universe) || period == 0 || from < 0 || to < from || to > 253402300799 {
		return nil, fmt.Errorf("重建监控池的市场、周期或时间范围无效")
	}
	first := strategyx.MarketClosedAt(from, timeframe)
	if first < from {
		first += period
	}
	if first > to {
		return nil, nil
	}
	if len(bars) == 0 || len(bars) > 128 || (to-first)/period >= 15000 {
		return nil, fmt.Errorf("重建监控池需要 1 至 128 个候选和最多 15000 个主周期收盘")
	}
	// 周线自身不能还原 24 小时。API 为周线传入候选的原生日线。
	source := timeframe
	if source == "1w" {
		source = "1d"
	}
	step := int64(strategyx.IntervalMinutes(source)) * 60
	candidates := make([]candidate, 0, len(bars))
	seen := make(map[string]bool, len(bars))
	byTime := func(a, b model.Candle) int { return cmp.Compare(a.TS, b.TS) }
	for raw, series := range bars {
		symbol := strings.ToUpper(strings.TrimSpace(raw))
		if seen[symbol] || !strategyx.ValidMarketSymbol(symbol) {
			return nil, fmt.Errorf("重建监控池的候选交易对 %q 无效或重复", raw)
		}
		seen[symbol] = true
		if !slices.IsSortedFunc(series, byTime) {
			series = slices.Clone(series)
			slices.SortFunc(series, byTime)
		}
		start, _ := slices.BinarySearchFunc(series, model.Candle{TS: first - 86400}, byTime)
		candidates = append(candidates, candidate{
			meta: historicalMeta(symbol, cfg.Market.Universe),
			bars: series[start:], window: strategyx.NewQuoteWindow(source),
		})
	}
	var rows []strategyx.PoolSnapshot
	metas := make([]model.SymbolMeta, 0, len(candidates))
	for at := first; at <= to; at += period {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		metas = metas[:0]
		complete := true
		for i := range candidates {
			c := &candidates[i]
			if !c.advance(at-step, source) {
				complete = false
			} else if c.meta.QuoteAsset != "" {
				// FilterSmallCaps 对未指定计价币的元数据不作校验，不能让其他计价币混入。
				metas = append(metas, c.meta)
			}
		}
		row := strategyx.PoolSnapshot{At: at, Until: to + 1, Symbols: []string{}, Unknown: !complete}
		if !row.Unknown {
			// 先按成交额、交易对名称排好，截断边界同分时也不会取决于 map 的迭代次序。
			slices.SortFunc(metas, func(a, b model.SymbolMeta) int {
				if d := cmp.Compare(b.QuoteVolume24h, a.QuoteVolume24h); d != 0 {
					return d
				}
				return strings.Compare(a.Symbol, b.Symbol)
			})
			for _, m := range market.FilterSmallCaps(metas, cfg) {
				row.Symbols = append(row.Symbols, m.Symbol)
			}
			slices.Sort(row.Symbols)
		}
		if i := len(rows) - 1; i >= 0 {
			if samePool(rows[i], row) {
				continue
			}
			rows[i].Until = at
		}
		rows = append(rows, row)
	}
	return rows, nil
}

type candidate struct {
	meta   model.SymbolMeta
	bars   []model.Candle
	next   int
	window *strategyx.QuoteWindow
}

// 每根 K 线至多加入一次。禁止用更早的最后一根替代缺失的目标收盘。
func (c *candidate) advance(open int64, tf string) bool {
	var valid bool
	for c.next < len(c.bars) && c.bars[c.next].TS <= open {
		i := c.next
		c.next++
		b := c.bars[i]
		duplicate := i > 0 && c.bars[i-1].TS == b.TS || c.next < len(c.bars) && c.bars[c.next].TS == b.TS
		if duplicate || b.FromTicks || b.TS != strategyx.MarketClosedAt(b.TS, tf) {
			c.window = strategyx.NewQuoteWindow(tf)
			valid = false
			continue
		}
		v := c.window.Push(c.bars, i)
		valid = b.TS == open && v != nil && *v >= 0 && !math.IsInf(*v, 0)
		if valid {
			c.meta.QuoteVolume24h = *v
		}
	}
	return valid
}

// 仅从代码拆出可确定的基础币和计价币，不向当前的交易规则接口查询历史标的。
func historicalMeta(symbol, universe string) model.SymbolMeta {
	pair, _, _ := strings.Cut(symbol, "_")
	m := model.SymbolMeta{Symbol: symbol, BaseAsset: pair, HasQuoteVolume24h: true}
	if universe == "options" {
		m.BaseAsset, _, _ = strings.Cut(symbol, "-")
		m.QuoteAsset = "USDT"
		return m
	}
	quote := "USDT"
	if universe == "coinm" {
		quote = "USD"
	}
	if base, ok := strings.CutSuffix(pair, quote); ok && base != "" {
		m.BaseAsset, m.QuoteAsset = base, quote
	}
	return m
}
