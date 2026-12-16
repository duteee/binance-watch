package market

import (
	"binance-trader/internal/model"
	"context"
	"errors"
	"math"
	"sort"
)

type Capacity struct {
	Spot float64 `json:"spot"`
	Perp float64 `json:"perp"`
	End  int64   `json:"end"`
}

func q20(rows []model.Candle, end int64) (float64, error) {
	if len(rows) != 15 {
		return 0, errors.New("分钟成交额预热不足")
	}
	var q [15]float64
	for i, bar := range rows {
		if bar.TS != end-int64(15-i)*60 || !(bar.QuoteVolume >= 0) || math.IsInf(bar.QuoteVolume, 0) {
			return 0, errors.New("分钟成交额存在缺口或无效值")
		}
		q[i] = bar.QuoteVolume
	}
	sort.Float64s(q[:])
	return q[2] + .8*(q[3]-q[2]), nil
}

// CapacityAt uses the last 15 completed minutes, excluding the execution
// minute. A zero-volume minute participates in the distribution.
func (h *PairHistory) CapacityAt(ctx context.Context, sym string, end int64) (Capacity, error) {
	if !usdtSymbol.MatchString(sym) || end%300 != 0 {
		return Capacity{}, errors.New("无效标的或分钟边界")
	}
	read := func(f *BinanceFeed) (float64, error) {
		rows, err := f.Klines(ctx, sym, "1m", 15, end*1000-1)
		if err != nil {
			return 0, err
		}
		return q20(rows, end)
	}
	a, e := read(h.spot)
	if e != nil {
		return Capacity{}, e
	}
	p, e := read(h.futures)
	if e != nil {
		return Capacity{}, e
	}
	return Capacity{a, p, end}, nil
}
