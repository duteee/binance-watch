package market

import (
	"sort"
	"sync"
	"time"

	"binance-trader/internal/model"
)

// barRing 单币种 1m K 线环形缓冲（最近 25 小时，1500 根）：tick 序列只保留约 70 分钟，
// 超过该跨度的扫描器窗口（最长 24h）无法从 tick 点位计算，故另用 1m bar 承载长窗口
// 涨跌幅与波动率。内存有界（每币种约 1500×48B），与 tick 序列并行维护。
const barRingMax = model.MinuteHistoryLimit

// longWindowThreshold tick 序列可直接支撑的窗口上限；超过则走 barRing（24h 整走 ticker 元数据）。
const longWindowThreshold = 70 * time.Minute

type barRing struct {
	mu      sync.RWMutex
	candles []model.Candle // 按 TS 升序的 1m 桶（末根为进行中分钟）
}

func (r *barRing) trimLocked() {
	if len(r.candles) <= barRingMax {
		return
	}
	drop := len(r.candles) - barRingMax
	if drop >= 256 || drop*2 >= len(r.candles) {
		r.candles = append(r.candles[:0], r.candles[drop:]...)
	} else {
		r.candles = r.candles[drop:]
	}
}

// addTick 把一笔 tick 并入其分钟桶（乱序旧于当前桶的 tick 忽略）。
func (r *barRing) addTick(t model.Tick) {
	if t.Price <= 0 {
		return
	}
	bucket := t.TS.Unix() / 60 * 60
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.candles)
	if n == 0 || bucket > r.candles[n-1].TS {
		r.candles = append(r.candles, model.Candle{
			FromTicks: true,
			TS:        bucket, Open: t.Price, High: t.Price, Low: t.Price, Close: t.Price, Vol: t.VolDelta,
		})
		r.trimLocked()
		return
	}
	if bucket < r.candles[n-1].TS {
		return
	}
	last := &r.candles[n-1]
	last.FromTicks = true
	last.Close = t.Price
	if t.Price > last.High {
		last.High = t.Price
	}
	if t.Price < last.Low {
		last.Low = t.Price
	}
	last.Vol += t.VolDelta
}

// seed 回填一根 1m K 线（按 TS 有序插入/替换，供启动期历史回填）。
func (r *barRing) seed(c model.Candle) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := sort.Search(len(r.candles), func(i int) bool { return r.candles[i].TS >= c.TS })
	if i < len(r.candles) && r.candles[i].TS == c.TS {
		r.candles[i] = c
		return
	}
	r.candles = append(r.candles, model.Candle{})
	copy(r.candles[i+1:], r.candles[i:])
	r.candles[i] = c
	r.trimLocked()
}

// changePct 长窗口涨跌幅：以目标时刻不晚于 target 的最新桶收盘为基期、末桶收盘为现价。
func (r *barRing) changePct(now time.Time, w time.Duration) (float64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.candles) == 0 {
		return 0, false
	}
	target := now.Add(-w).Unix()
	i := sort.Search(len(r.candles), func(i int) bool { return r.candles[i].TS > target })
	if i == 0 {
		return 0, false
	}
	old := r.candles[i-1].Close
	cur := r.candles[len(r.candles)-1].Close
	if old <= 0 || cur <= 0 {
		return 0, false
	}
	return (cur - old) / old * 100, true
}

// volatility 长窗口波动率：窗口内 (最高−最低)/首桶收盘 ×100（与 tick 口径对应）。
func (r *barRing) volatility(now time.Time, w time.Duration) (float64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.candles) == 0 {
		return 0, false
	}
	target := now.Add(-w).Unix()
	start := sort.Search(len(r.candles), func(i int) bool { return r.candles[i].TS+60 > target })
	if start >= len(r.candles) {
		return 0, false
	}
	hi, lo := r.candles[start].High, r.candles[start].Low
	first := r.candles[start].Close
	for _, c := range r.candles[start:] {
		if c.High > hi {
			hi = c.High
		}
		if c.Low < lo {
			lo = c.Low
		}
	}
	if first <= 0 || hi <= 0 {
		return 0, false
	}
	return (hi - lo) / first * 100, true
}

func (r *barRing) snapshot(limit int) []model.Candle {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.candles) == 0 {
		return nil
	}
	start := 0
	if limit > 0 && len(r.candles) > limit {
		start = len(r.candles) - limit
	}
	out := make([]model.Candle, len(r.candles)-start)
	copy(out, r.candles[start:])
	return out
}
