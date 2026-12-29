package strategyx

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

// MarketSnapshot 是回测最后一次收盘的诊断信息，不参与成交或信号选择。
type MarketSnapshot struct {
	AsOf     int64             `json:"asOf"`
	Sources  []SourceSnapshot  `json:"sources"`
	Rankings []RankingSnapshot `json:"rankings"`
}

type SourceSnapshot struct {
	Name      string `json:"name"`
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
	ClosedAt  int64  `json:"closedAt"`
	Value     any    `json:"value,omitempty"`
	Error     string `json:"error,omitempty"`
}

type RankingRow struct {
	Symbol string  `json:"symbol"`
	Rank   int     `json:"rank"`
	Score  float64 `json:"score"`
}

type RankingSnapshot struct {
	Name      string       `json:"name"`
	Timeframe string       `json:"timeframe"`
	ClosedAt  int64        `json:"closedAt"`
	Order     string       `json:"order"`
	Rows      []RankingRow `json:"rows"`
	Missing   []string     `json:"missing,omitempty"`
	Excluded  []string     `json:"excluded,omitempty"`
	Error     string       `json:"error,omitempty"`
}

type rankResult struct {
	RankingSnapshot
	membership int
	bySymbol   map[string]int
}

func (m *MarketData) rank(in *marketInput, closedAt, asOf int64) *rankResult {
	// 例如 1 小时分数尚未变化，但 5 分钟主图的成员可能已经更换。
	membership := m.History.index(asOf)
	if result := m.latest[in]; result != nil && result.ClosedAt == closedAt && result.membership == membership {
		return result
	}
	if m.latest == nil {
		m.latest = make(map[*marketInput]*rankResult)
	}
	// 同一批标的共享同一张榜。仅缓存每个排名最近一次结果，不随回测长度增长。
	r := &rankResult{RankingSnapshot: RankingSnapshot{Name: in.name, Timeframe: in.timeframe, ClosedAt: closedAt, Order: in.ranking.Order, Rows: []RankingRow{}}}
	m.latest[in] = r
	r.membership = membership
	var row *PoolSnapshot
	if m.History != nil {
		if membership < 0 {
			r.Error = fmt.Sprintf("排名 %s 缺少该时点的监控池成分", in.name)
			return r
		}
		row = &m.History.rows[membership]
	}
	members, excluded := in.members(m, row)
	r.Excluded = excluded
	for _, symbol := range members {
		key := in.key(symbol)
		run, i := m.point(key, closedAt)
		if min := in.def.Filters.MinQuoteVolume24h; min != nil && *min > 0 {
			v, ok := m.quote(key, run, i, closedAt)
			if !ok {
				r.Missing = append(r.Missing, symbol)
				continue
			}
			if v < *min {
				r.Excluded = append(r.Excluded, symbol)
				continue
			}
		}
		value, err := run.evaluate(in, i)
		score, ok := value.(float64)
		if err != nil || !ok {
			r.Missing = append(r.Missing, symbol)
			continue
		}
		r.Rows = append(r.Rows, RankingRow{Symbol: symbol, Score: score})
	}
	slices.Sort(r.Excluded)
	switch {
	case in.ranking.MinMembers == 0 && len(r.Missing) > 0:
		r.Error = fmt.Sprintf("排名 %s 缺少完整的已收盘行情、成交额或指标预热，暂不排名", in.name)
	case len(r.Rows) < in.ranking.MinMembers:
		r.Error = fmt.Sprintf("排名 %s 有效成员不足 %d 个", in.name, in.ranking.MinMembers)
	case len(r.Rows) == 0:
		r.Error = fmt.Sprintf("排名 %s 没有符合条件的比较标的", in.name)
	}
	if r.Error != "" {
		r.Rows = []RankingRow{}
		return r
	}
	slices.SortFunc(r.Rows, func(a, b RankingRow) int {
		if d := cmp.Compare(a.Score, b.Score); d != 0 {
			if r.Order == "asc" {
				return d
			}
			return -d
		}
		return cmp.Compare(a.Symbol, b.Symbol)
	})
	r.bySymbol = make(map[string]int, len(r.Rows))
	for i := range r.Rows {
		r.Rows[i].Rank = i + 1
		r.bySymbol[r.Rows[i].Symbol] = i + 1
	}
	return r
}

func (in *marketInput) value(ev *Evaluator, idx int) (any, error) {
	if ev.event != nil {
		return in.read(ev, ev.event.input.TimeMS/1000, nil)
	}
	return in.read(ev, ev.Candles[idx].TS+in.mainPeriod, nil)
}

// 诊断快照和公式使用同一条读取路径。未入选或缺数返回未知，取反也不会产生信号。
func (in *marketInput) read(ev *Evaluator, asOf int64, out *MarketSnapshot) (any, error) {
	b := ev.market
	if b == nil || b.data == nil {
		return nil, fmt.Errorf("联动公式 %s 未提供行情", in.name)
	}
	m := b.data
	closedAt := MarketClosedAt(asOf, in.timeframe)
	m.mu.Lock()
	defer m.mu.Unlock()
	if in.ranking == nil {
		key := in.key(b.symbol)
		run, i := m.point(key, closedAt)
		v, err := run.evaluate(in, i)
		s := SourceSnapshot{Name: in.name, Symbol: key.Symbol, Timeframe: key.Timeframe, ClosedAt: closedAt, Value: v}
		if err != nil {
			err = fmt.Errorf("联动公式 %s (%s %s) %v", in.name, key.Symbol, key.Timeframe, err)
			s.Error = err.Error()
		}
		if out != nil {
			out.Sources = append(out.Sources, s)
		}
		return v, err
	}
	r := m.rank(in, closedAt, asOf)

	if out != nil {
		out.Rankings = append(out.Rankings, r.RankingSnapshot)
	}
	if r.Error != "" {
		return nil, fmt.Errorf("%s", r.Error)
	}
	if len(r.Missing) > 0 {
		ev.warn(fmt.Sprintf("排名 %s 部分成员缺少可用数据，已按 minMembers 使用有效成员", in.name))
	}
	// 比较组可能有完整榜单，但回测标的本身没有名次。
	rank, ok := r.bySymbol[b.symbol]
	if !ok {
		return nil, fmt.Errorf("%s 不在排名 %s 的有效成员中", b.symbol, in.name)
	}
	return float64(rank), nil
}

func (cs *CompiledStrategy) marketSnapshot(ev *Evaluator, idx int) *MarketSnapshot {
	out := &MarketSnapshot{
		AsOf:    ev.Candles[idx].TS + int64(IntervalMinutes(cs.Def.Timeframe))*60,
		Sources: []SourceSnapshot{}, Rankings: []RankingSnapshot{},
	}
	for _, name := range slices.Sorted(maps.Keys(cs.inputs)) {
		if _, err := cs.inputs[name].read(ev, out.AsOf, out); err != nil {
			ev.warnExpr(err)
		}
	}
	return out
}
