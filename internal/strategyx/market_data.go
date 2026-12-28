package strategyx

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"

	"binance-trader/internal/model"
)

// MarketData 对应一个市场的一批只读数据。调用方先填完所有序列，再交给各标的
// 的 Evaluator 共享。下一轮、补数或切换市场都新建一批，避免沿用旧计算。
type MarketData struct {
	History        *PoolHistory
	Series         map[SeriesKey][]model.Candle
	Universe       []string
	Excluded       []string
	QuoteVolume24h map[string]float64

	mu        sync.Mutex
	timelines map[SeriesKey][]*marketRun
	latest    map[*marketInput]*rankResult
}

type marketBinding struct {
	symbol string
	data   *MarketData
}

func (ev *Evaluator) SetMarket(symbol string, data *MarketData) {
	ev.market = &marketBinding{symbol: marketSymbol(symbol), data: data}
}

// 不能将本轮成交额快照回填到每根历史 K 线。优先保留单独获取的、含预热段的序列。
func (cs *CompiledStrategy) backtestMarket(symbol string, candles []model.Candle, provided *MarketData) *MarketData {
	m := historicalMarket(provided)
	main := SeriesKey{marketSymbol(symbol), cs.Def.Timeframe}
	if _, ok := m.Series[main]; !ok {
		m.Series[main] = candles
	}
	for _, key := range cs.MarketRequests(symbol, m) {
		if _, ok := m.Series[key]; ok || key.Timeframe == "1m" {
			continue
		}
		if minutes := m.Series[SeriesKey{key.Symbol, "1m"}]; len(minutes) > 0 {
			m.Series[key] = Resample(minutes, key.Timeframe)
		}
	}
	return m
}

// 指标只在同一段连续收盘数据中预热，避免把断档前的收盘价当作上一根。
type marketRun struct {
	bars   []model.Candle
	ev     *Evaluator
	quotes []float64
}

func marketRuns(bars []model.Candle, tf string) []*marketRun {
	byTime := func(a, b model.Candle) int { return cmp.Compare(a.TS, b.TS) }
	if !slices.IsSortedFunc(bars, byTime) {
		bars = slices.Clone(bars)
		slices.SortFunc(bars, byTime)
	}
	var runs []*marketRun
	width := int64(IntervalMinutes(tf)) * 60
	for i := 0; i < len(bars); {
		start := i
		for i < len(bars) && !bars[i].FromTicks && formulaFinite(bars[i].Close) && bars[i].Close > 0 &&
			bars[i].TS == MarketClosedAt(bars[i].TS, tf) &&
			(i == start || bars[i].TS == bars[i-1].TS+width) &&
			(i+1 == len(bars) || bars[i+1].TS != bars[i].TS) {
			i++
		}
		if i > start {
			runs = append(runs, &marketRun{bars: bars[start:i]})
			continue
		}
		// 同一时间戳的重复数据全部跳过，避免依赖到达顺序决定使用哪根。
		for i < len(bars) && bars[i].TS == bars[start].TS {
			i++
		}
	}
	return runs
}

// 必须命中预期收盘时间，最后一根已知旧数据不能替代刚缺失的收盘。
func (m *MarketData) point(key SeriesKey, closedAt int64) (*marketRun, int) {
	runs, ok := m.timelines[key]
	if !ok {
		if m.timelines == nil {
			m.timelines = make(map[SeriesKey][]*marketRun)
		}
		runs = marketRuns(m.Series[key], key.Timeframe)
		m.timelines[key] = runs
	}
	width := int64(IntervalMinutes(key.Timeframe)) * 60
	open := closedAt - width
	i := sort.Search(len(runs), func(i int) bool {
		b := runs[i].bars
		return b[len(b)-1].TS >= open
	})
	if i == len(runs) || open < runs[i].bars[0].TS {
		return nil, 0
	}
	r := runs[i]
	return r, int((open - r.bars[0].TS) / width)
}

func (r *marketRun) evaluate(in *marketInput, i int) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("缺少应收盘的 K 线")
	}
	if r.ev == nil {
		r.ev = NewEvaluator(r.bars, nil)
	}
	value, err := in.program.run(&formulaFrame{ev: r.ev, idx: i})
	if err != nil {
		return nil, err
	}
	if n, ok := value.(float64); ok {
		return formulaNumber(n)
	}
	return value, nil
}

func (m *MarketData) quote(key SeriesKey, r *marketRun, i int, asOf int64) (float64, bool) {
	if m.History != nil && key.Timeframe == "1w" {
		key.Timeframe = "1d"
		r, i = m.point(key, asOf)
	}
	if m.QuoteVolume24h != nil {
		v, ok := m.QuoteVolume24h[key.Symbol]
		// 池内有效快照优先。池外显式成员没有扫描器快照，按同一截止时间统计。
		if ok || hasSymbol(m.Universe, key.Symbol) {
			return v, ok && formulaFinite(v) && v >= 0
		}
	}
	if r == nil {
		return 0, false
	}
	if r.quotes == nil {
		var w quoteWindow
		r.quotes = make([]float64, len(r.bars))
		for j := range r.bars {
			r.quotes[j] = math.NaN()
			if v := w.push(r.bars, j, IntervalMinutes(key.Timeframe)); v != nil {
				r.quotes[j] = *v
			}
		}
	}
	v := r.quotes[i]
	return v, formulaFinite(v) && v >= 0
}
