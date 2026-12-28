package market

import (
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

type radarRules struct {
	universe                   string
	window                     int
	rise, drop, volume, spread float64
}

type radarConfig struct {
	rules  radarRules
	record func(model.RadarEvent)
}

// SetMonitoredUniverse 原子安装行情池与异动阈值。定时发现刷新不会重新触发同一轮异动。
func (e *Engine) SetMonitoredUniverse(metas []model.SymbolMeta, universe string, sc config.ScannerConfig, record func(model.RadarEvent)) {
	sc = config.NormalizeScanner(sc)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.radar = radarConfig{rules: radarRules{
		universe: universe, window: sc.VolumeSurgeWindowMin,
		rise: sc.AlertChange1mPct, drop: sc.AlertDrop5mPct,
		volume: sc.AlertVolumeRatio, spread: sc.AlertSpreadPct,
	}, record: record}
	e.setUniverseLocked(metas)
}

// 记录器只在引擎和序列解锁后调用，不能等待文件或客户端。
func (c radarConfig) emit(event *model.RadarEvent) {
	if event != nil && c.record != nil {
		c.record(*event)
	}
}

func bookSpread(bid, ask float64) (float64, bool) {
	if bid <= 0 || ask < bid {
		return 0, false
	}
	return (ask - bid) / ((ask + bid) / 2) * 100, true
}

type radarFlags uint8

const (
	rise1m radarFlags = 1 << iota
	drop5m
	volumeRise
	wideSpread
)

func (f radarFlags) tags() []string {
	var tags []string
	for i, label := range [...]string{"1m急涨", "5m急跌", "量价齐升", "价差异动"} {
		if f&(1<<i) != 0 {
			tags = append(tags, label)
		}
	}
	return tags
}

type radarState struct {
	rules     radarRules
	active    radarFlags
	reading   model.RadarReading
	quoteSeq  uint64
	lastPrice time.Time
}

type radarQuote struct {
	seq      uint64
	bid, ask float64
}

// rollingVolume 维护 points[start:end] 的成交量，避免行情入口每次重扫一小时。
// 普通追加和裁剪中每个点只计入、移除各一次。由持有 Series 写锁的调用方维护。
type rollingVolume struct {
	start, end int
	sum        float64
}

func (v *rollingVolume) trim(points []model.Point, n int) {
	if n >= v.end {
		*v = rollingVolume{}
		return
	}
	for v.start < n {
		v.sum -= points[v.start].Vol
		v.start++
	}
	v.start -= n
	v.end -= n
}

func (v *rollingVolume) since(points []model.Point, cut time.Time) float64 {
	for v.start < v.end && points[v.start].TS.Before(cut) {
		v.sum -= points[v.start].Vol
		v.start++
	}
	if v.start == v.end {
		v.sum = 0
	}
	for v.end < len(points) {
		if points[v.end].TS.Before(cut) {
			v.start++
		} else {
			v.sum += points[v.end].Vol
		}
		v.end++
	}
	return max(0, v.sum)
}

// 稀疏成交时盘口仍可连续更新，过期的价格异动应解除。
func (a *radarState) expirePrice(now time.Time) {
	age := now.Sub(a.lastPrice)
	if age >= time.Minute {
		a.active &^= rise1m | volumeRise
		a.reading.Change1mPct, a.reading.VolumeRatio = 0, 0
	}
	if age >= 5*time.Minute {
		a.active &^= drop5m
		a.reading.Change5mPct = 0
	}
}

func (a radarState) current(rules radarRules, now time.Time) *model.RadarReading {
	a.expirePrice(now)
	if a.active == 0 || a.rules != rules {
		return nil
	}
	a.reading.Tags = a.active.tags()
	return &a.reading
}

// 只在接收实时数据时推进状态。历史回填、查询快照和浏览器重连不会制造事件。
// 盘口频率远高于 ticker，盘口更新只检查价差，沿用上次 ticker 的价格与量比指标。
func (s *Series) updateRadarLocked(r radarRules, meta model.SymbolMeta, now time.Time, quote radarQuote, bookOnly bool) *model.RadarEvent {
	if r.universe == "" || s.lastLocked() <= 0 {
		return nil
	}
	a := &s.radar
	if a.rules != r {
		s.radarMinute, s.radarWindow = rollingVolume{}, rollingVolume{}
		*a = radarState{rules: r}
	}
	if r.rise == 0 && r.drop == 0 && r.volume == 0 && r.spread == 0 {
		return nil
	}
	a.expirePrice(now)
	prev := a.active
	m := &a.reading
	if !bookOnly {
		a.lastPrice = now
		a.active &= wideSpread
		m.Change1mPct = s.changePctLocked(now, time.Minute)
		m.Change5mPct = s.changePctLocked(now, 5*time.Minute)
		if r.rise > 0 && m.Change1mPct >= r.rise {
			a.active |= rise1m
		}
		if r.drop > 0 && m.Change5mPct <= -r.drop {
			a.active |= drop5m
		}
		m.VolumeRatio = s.volumeRatioLocked(now, r.window, s.radarMinute.since(s.points, now.Add(-time.Minute)),
			s.radarWindow.since(s.points, now.Add(-time.Duration(r.window)*time.Minute)))
		if r.volume > 0 && m.VolumeRatio >= r.volume && m.Change1mPct > 0 {
			a.active |= volumeRise
		}
	}
	// ticker 可能在更新序列时落后于新的盘口，不能用旧价差覆盖。
	if quote.seq > a.quoteSeq {
		a.quoteSeq = quote.seq
		m.SpreadPct, _ = bookSpread(quote.bid, quote.ask)
		a.active &^= wideSpread
		if r.spread > 0 && m.SpreadPct >= r.spread {
			a.active |= wideSpread
		}
	}
	if !bookOnly || a.active&wideSpread != 0 {
		m.TS = now
	}
	entered := a.active &^ prev
	if entered == 0 {
		return nil
	}
	event := &model.RadarEvent{RadarReading: *m, Universe: r.universe,
		Symbol: meta.Symbol, TickSize: meta.TickSize, Price: s.lastLocked()}
	event.Tags = entered.tags()
	return event
}
