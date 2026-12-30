package market

import (
	"math"
	"time"
)

// 价格先相减再转成百分数，0.100 → 0.103 可能得到 2.999999999999989。
// 只在浮点运算误差范围内归齐到下限，命中与输出证据使用同一个值。
func radarBoundary(value, threshold float64) float64 {
	const epsilon = 0x1p-52
	if value > 0 && value < threshold && threshold-value <= math.Min(4*epsilon*math.Max(100, threshold), threshold*1e-6) {
		return threshold
	}
	return value
}

// 未积累足够的实时点时，分钟收盘可能比秒级窗口起点早近一分钟。
// 此时只接受时间正好落在起点的回填价，不影响表格、策略或分钟级雷达。
func (s *Series) radarChangeLocked(now time.Time, window time.Duration) float64 {
	return s.radarChangeAtLocked(now, window, s.lastLocked())
}

func (s *Series) radarChangeAtLocked(now time.Time, window time.Duration, price float64) float64 {
	target := now.Add(-window)
	p, ok := s.pointAtLocked(target)
	if !ok || p.OptionLastPrice || p.Price <= 0 || price <= 0 {
		return 0
	}
	if window < time.Minute && !p.TS.Equal(target) &&
		(s.firstLive.IsZero() || target.Before(s.firstLive) || target.Sub(p.TS) >= window) {
		return 0 // 断流已跨过整个短周期，不能继续沿用断流前的起点
	}
	if !s.firstLive.IsZero() && !p.TS.Before(s.firstLive) && target.Sub(p.TS) > time.Minute {
		return 0 // 起点附近整分钟无实时样本，避免把长时间断流的变化记到当前周期
	}
	return (price - p.Price) / p.Price * 100
}
