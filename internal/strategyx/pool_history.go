package strategyx

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"

	"binance-trader/internal/model"
)

// PoolSnapshot 是一次完整的成分替换，按 UTC 秒在 [At,Until) 生效。
// Until 为零时持续到下一次变更。空名单是已知无人可开仓，Unknown 表示无法还原。
type PoolSnapshot struct {
	At       int64    `json:"at"`
	Until    int64    `json:"until,omitempty"`
	Symbols  []string `json:"symbols"`
	Excluded []string `json:"excluded,omitempty"`
	Unknown  bool     `json:"unknown,omitempty"`
}

// PoolHistory 在回放前一次性校验、排序。之后各个标的复用相同的只读时间线。
type PoolHistory struct {
	rows []PoolSnapshot
	all  []string
}

func ValidMarketSymbol(raw string) bool { return validMarketSymbol(marketSymbol(raw)) }

func NormalizeMarketSymbols(raw []string) ([]string, error) {
	names := make([]string, len(raw))
	for i, s := range raw {
		names[i] = marketSymbol(s)
		if !validMarketSymbol(names[i]) {
			return nil, fmt.Errorf("交易对 %q 无效", s)
		}
	}
	slices.Sort(names)
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return nil, fmt.Errorf("交易对 %s 重复", names[i])
		}
	}
	return names, nil
}

func NewPoolHistory(snapshots []PoolSnapshot) (*PoolHistory, error) {
	rows := slices.Clone(snapshots)
	slices.SortFunc(rows, func(a, b PoolSnapshot) int { return cmp.Compare(a.At, b.At) })
	all := make(map[string]bool)
	for i := range rows {
		row := &rows[i]
		if row.At < 0 || row.At > 253402300799 || row.Until > 253402300800 || row.Until != 0 && row.Until <= row.At {
			return nil, fmt.Errorf("成分记录时间无效，请使用 Unix 秒且 until 晚于 at")
		}
		if i+1 < len(rows) {
			next := rows[i+1].At
			if next == row.At {
				return nil, fmt.Errorf("成分记录时间重复 %d", row.At)
			}
			if row.Until == 0 || row.Until > next {
				row.Until = next
			}
		}
		if row.Unknown && (len(row.Symbols) > 0 || len(row.Excluded) > 0) {
			return nil, fmt.Errorf("未知时段不能指定监控池成员")
		}
		var err error
		row.Symbols, err = NormalizeMarketSymbols(row.Symbols)
		if err != nil {
			return nil, fmt.Errorf("成分 %d symbols: %w", row.At, err)
		}
		row.Excluded, err = NormalizeMarketSymbols(row.Excluded)
		if err != nil {
			return nil, fmt.Errorf("成分 %d excluded: %w", row.At, err)
		}
		for _, s := range row.Symbols {
			if _, overlap := slices.BinarySearch(row.Excluded, s); overlap {
				return nil, fmt.Errorf("成分 %d 中 %s 同时为可开仓和仅跟踪标的", row.At, s)
			}
			all[s] = true
		}
	}
	return &PoolHistory{rows: rows, all: slices.Sorted(maps.Keys(all))}, nil
}

// index 返回在决策时刻已经生效的快照，第一条之前和有效期之间的空洞始终未知。
func (h *PoolHistory) index(asOf int64) int {
	if h == nil {
		return -1
	}
	i := sort.Search(len(h.rows), func(i int) bool { return h.rows[i].At > asOf }) - 1
	if i < 0 || h.rows[i].Unknown || h.rows[i].Until != 0 && asOf >= h.rows[i].Until {
		return -1
	}
	return i
}

func (h *PoolHistory) At(asOf int64) (PoolSnapshot, bool) {
	if i := h.index(asOf); i >= 0 {
		return h.rows[i], true
	}
	return PoolSnapshot{At: asOf, Symbols: []string{}, Unknown: true}, false
}

// Symbols 只用于规划需要拉取的行情，绝不能把并集直接当作某一时点的可交易名单。
func (h *PoolHistory) Symbols(from, to int64) []string {
	set := map[string]bool{}
	for _, row := range h.rows {
		if row.At > to {
			break
		}
		if row.Unknown || row.Until > 0 && row.Until <= from {
			continue
		}
		for _, s := range row.Symbols {
			set[s] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func (h *PoolHistory) Snapshots() []PoolSnapshot { return slices.Clone(h.rows) }

// EventWindow 按实际生效时间裁剪 [from,to]，保留主周期间的换池和有效期空洞。
// 成分在构造时已经校验并排序，裁剪后重算并集，避免为区间外的成员请求排名行情。
func (h *PoolHistory) EventWindow(from, to int64) *PoolHistory {
	window := &PoolHistory{}
	if to < from {
		return window
	}
	next := from
	for _, row := range h.rows {
		if row.At > to {
			break
		}
		if row.Unknown || row.Until != 0 && row.Until <= from {
			continue
		}
		row.At = max(from, row.At)
		if row.Until == 0 || row.Until > to+1 {
			row.Until = to + 1
		}
		if next < row.At {
			window.rows = append(window.rows, PoolSnapshot{At: next, Until: row.At, Unknown: true, Symbols: []string{}})
		}
		window.rows = append(window.rows, row)
		next = row.Until
	}
	if next <= to {
		window.rows = append(window.rows, PoolSnapshot{At: next, Until: to + 1, Unknown: true, Symbols: []string{}})
	}
	window.all = window.Symbols(from, to)
	return window
}

// HasKnown 包含已知空池。仅有未知记录或有效期空洞时返回 false。
func (h *PoolHistory) HasKnown(from, to int64) bool {
	if h == nil || to < from {
		return false
	}
	i := sort.Search(len(h.rows), func(i int) bool { return h.rows[i].At > from })
	for _, row := range h.rows[max(0, i-1):] {
		if row.At > to {
			break
		}
		if !row.Unknown && (row.Until == 0 || row.Until > from) {
			return true
		}
	}
	return false
}

func (row PoolSnapshot) contains(symbol string) bool {
	_, ok := slices.BinarySearch(row.Symbols, symbol)
	return !row.Unknown && ok
}

// 挂单从信号到成交必须一直在池内，中途移出或记录失效后重新加入不能恢复旧单。
func (h *PoolHistory) containsThrough(symbol string, from, to int64) bool {
	i := h.index(from)
	if i < 0 || to < from {
		return false
	}
	for ; i < len(h.rows); i++ {
		row := h.rows[i]
		if row.At > from || !row.contains(symbol) {
			return false
		}
		if row.Until == 0 || row.Until > to {
			return true
		}
		from = row.Until
	}
	return false
}

// QuoteWindow 复用策略的已收盘成交额口径，按连续下标依次调用 Push。
type QuoteWindow struct {
	minutes int
	window  quoteWindow
}

func NewQuoteWindow(tf string) *QuoteWindow { return &QuoteWindow{minutes: IntervalMinutes(tf)} }
func (w *QuoteWindow) Push(candles []model.Candle, i int) *float64 {
	return w.window.push(candles, i, w.minutes)
}

// Timeline 返回各次主周期收盘实际可见的成分变化，连续同一名单只保留一次。
func (h *PoolHistory) Timeline(from, to, period int64) ([]PoolSnapshot, int) {
	var rows []PoolSnapshot
	unknown := 0
	if period <= 0 || to < from {
		return rows, unknown
	}
	for t := from; t <= to; t += period {
		row, ok := h.At(t)
		if !ok {
			unknown++
		}
		if n := len(rows); n > 0 {
			prev := &rows[n-1]
			if prev.Unknown == row.Unknown && slices.Equal(prev.Symbols, row.Symbols) && slices.Equal(prev.Excluded, row.Excluded) {
				continue
			}
			prev.Until = t
		}
		row.At = t
		row.Until = to + 1
		rows = append(rows, row)
	}
	return rows, unknown
}
