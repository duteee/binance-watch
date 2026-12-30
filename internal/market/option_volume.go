package market

import (
	"math"
	"time"

	"binance-trader/internal/model"
)

// 期权的价格来自盘口，成交量来自逐笔流。两者使用不同的时钟，
// 因此成交不能作为价格点写入 Series，更不能推进价格看门狗。
// 以下方法均在对应 Series 的锁内执行。
type optionVolumes struct {
	minutes      [71]optionMinute // 最长 70 分钟滚动窗口可跨 71 个自然分钟
	seen         map[int64]optionFill
	latest       time.Time
	highID       int64
	verified     time.Time
	historyStart time.Time
	seedEnd      time.Time
	managed      bool
	gap          *optionGap
	wasActive    bool
	quiet        bool // 只恢复历史，等首次有效盘口同步状态；新的实时成交解除静默
}

type optionMinute struct {
	start     int64
	seed, sum float64
	fills     []optionFill
	seeded    bool // 有已收盘分钟总量，包含明确零量的分钟
	partial   bool // 只有闭合分钟总量，不能按秒拆开
}

type optionFill struct {
	id, ms int64
	qty    float64
}

const minuteMS = int64(time.Minute / time.Millisecond)

func (b *optionMinute) setTotal(total float64) {
	b.seeded = true
	b.seed = total
	b.partial = total-b.sum > 1e-10*math.Max(total, b.sum)
}

func (v *optionVolumes) noteStart(at time.Time) {
	if v.historyStart.IsZero() || at.Before(v.historyStart) {
		v.historyStart = at
	}
}

func (v *optionVolumes) bucket(ms int64) *optionMinute {
	minute := ms / minuteMS
	if minute <= 0 {
		return nil
	}
	b := &v.minutes[minute%int64(len(v.minutes))]
	start := minute * minuteMS
	if b.start > start { // 晚到的旧回填不能覆盖已经复用的桶
		return nil
	}
	if b.start != start {
		for _, fill := range b.fills {
			delete(v.seen, fill.id)
		}
		*b = optionMinute{start: start}
	}
	return b
}

func (v *optionVolumes) seed(p model.Point) {
	// SeedHistory 的时间戳是下一分钟的起点。
	if b := v.bucket(p.TS.UnixMilli() - 1); b != nil && p.Vol >= 0 && !math.IsInf(p.Vol, 0) {
		b.setTotal(p.Vol)
		v.noteStart(time.UnixMilli(b.start))
		if p.TS.After(v.seedEnd) {
			v.seedEnd = p.TS
		}
	}
}

func (v *optionVolumes) add(t OptionTrade) bool {
	if _, duplicate := v.seen[t.ID]; duplicate {
		return false
	}
	ms := t.TS.UnixMilli()
	b := v.bucket(ms)
	if b == nil || math.IsInf(b.sum+t.Qty, 0) {
		return false
	}
	if v.seen == nil {
		v.seen = make(map[int64]optionFill)
	}
	fill := optionFill{t.ID, ms, t.Qty}
	v.seen[t.ID] = fill
	v.highID = max(v.highID, t.ID)
	b.fills = append(b.fills, fill)
	b.sum += t.Qty
	v.noteStart(t.TS)
	if b.partial {
		b.setTotal(b.seed)
	}
	if t.TS.After(v.latest) {
		v.latest = t.TS
	}
	return true
}

// 已接受交易所时钟略快的成交后，盘口、回补和快照必须使用同一窗口，
// 避免本机时钟追上交易所之前短暂丢量，解除并重复触发同一轮异动。
func (v *optionVolumes) windowTime(now time.Time) time.Time {
	if lead := v.latest.Sub(now); lead > 0 && lead <= 2*time.Second {
		return v.latest
	}
	return now
}

// 完整分钟用已收盘量与已收到的逐笔总量中较大者，绝不叠加。
// 窗口边缘只使用有明确成交时间的数量，缺少逐笔时由 status 暂停展示和判定。
func (v *optionVolumes) since(now time.Time, window time.Duration) float64 {
	now = v.windowTime(now)
	from, end := now.Add(-window).UnixMilli(), now.UnixMilli()
	sum := 0.0
	for i := range v.minutes {
		b := &v.minutes[i]
		if b.start == 0 || b.start > end || b.start+minuteMS <= from {
			continue
		}
		if b.start >= from && b.start+minuteMS <= end && (window > time.Minute || v.managed) {
			sum += max(b.seed, b.sum)
			continue
		}
		for _, fill := range b.fills {
			if fill.ms >= from && fill.ms <= end {
				sum += fill.qty
			}
		}
	}
	return sum
}

// OnOptionTrade 只更新期权成交量和量价雷达。按交易所成交时间归桶，
// 以本机收到事件的时间判断行情是否仍新鲜。
func (e *Engine) OnOptionTrade(t OptionTrade) {
	e.onOptionTrade(t, time.Now())
}

func (e *Engine) onOptionTrade(t OptionTrade, now time.Time) {
	age := now.Sub(t.TS)
	if t.ID <= 0 || !(t.Qty > 0) || math.IsInf(t.Qty, 0) || age < -2*time.Second {
		return
	}
	e.mu.RLock()
	s, meta, cfg := e.series[t.Symbol], e.metas[t.Symbol], e.radar
	e.mu.RUnlock()
	if s == nil || cfg.rules == nil || cfg.rules.universe != "options" {
		return
	}
	s.mu.Lock()
	event := s.optionTradeLocked(t, now, meta, cfg.rules)
	s.mu.Unlock()
	cfg.emit(event)
}

func (s *Series) optionTradeLocked(t OptionTrade, now time.Time, meta model.SymbolMeta, source *radarRules) *model.RadarEvent {
	a := &s.radar
	v := s.options
	if a.retired || v == nil {
		return nil
	}
	if now.Sub(t.TS) > 15*time.Second {
		v.delayed(t, now)
		return nil
	}
	prev := v.highID
	jump := prev > 0 && t.ID-prev > 1
	if v.managed && v.gap == nil && jump {
		v.pause(now) // 连接未关闭也可能丢帧。先固定缺口前的编号，再接收后续逐笔。
	}
	if _, duplicate := v.seen[t.ID]; !duplicate && v.gap == nil && a.active[volumeRule] {
		s.recheckOptionVolumeLocked(now, a)
		v.wasActive = a.active[volumeRule]
	}
	if !v.add(t) {
		return nil
	}
	v.quiet = false
	if v.gap != nil {
		if t.ID > prev {
			v.gap.live = t.TS
			if jump || v.gap.bridge.id == 0 {
				v.gap.bridge = v.seen[t.ID]
			}
		}
		return nil
	}
	return s.optionEventLocked(now, meta, source)
}

func (s *Series) optionEventLocked(now time.Time, meta model.SymbolMeta, source *radarRules) *model.RadarEvent {
	a := &s.radar
	r := a.rules
	if r == nil || r.revision[volumeRule] != source.revision[volumeRule] || r.criteria[volumeRule].Threshold <= 0 {
		return nil
	}
	a.expirePrice(now)
	if !a.optionMidFresh(now) {
		return nil // 量仍入窗，等待下一笔有效价格
	}
	a.reading.TS = now
	if !s.matchOptionVolumeLocked(now) {
		return nil
	}
	return &model.RadarEvent{RadarReading: a.describe(radarFlags{volumeRule: true}), Universe: r.universe,
		Symbol: meta.Symbol, TickSize: meta.TickSize, Price: a.reading.ReferencePrice}
}

func (a *radarState) optionMidFresh(now time.Time) bool {
	age := now.Sub(a.lastMid)
	return age >= 0 && age < time.Duration(min(a.rules.criteria[volumeRule].WindowSec, 15))*time.Second && a.reading.ReferencePrice > 0
}

func (s *Series) matchOptionVolumeLocked(now time.Time) bool {
	a := &s.radar
	v := a.rules.criteria[volumeRule]
	if s.options.status(now, v.BaselineMin) != "" {
		a.active[volumeRule] = false
		a.reading.VolumeRatio = 0
		return false
	}
	// 盘口可能与逐笔连接一同中断。恢复后再收到盘口撤回/重建时，
	// 上一次已命中的成交仍在窗口内，不能仅因报价的短暂失效再次通知。
	continuous := s.options.managed && s.options.wasActive && s.options.continuous(a.volumeUntil, now)
	a.volumeUntil = s.options.latest.Add(time.Minute)
	s.optionVolumeValueLocked(now, a)
	if continuous || s.options.quiet {
		a.active[volumeRule] = true
		s.options.quiet = false
	}
	entered := a.match(volumeRule, a.reading.VolumeRatio, now)
	s.options.wasActive = a.active[volumeRule]
	return entered
}

// 上次命中对应的逐笔已经过期时，检查回补是否证明中间出现过整分钟无成交。
// 同一自然分钟的逐笔相隔必然不足一分钟，乱序到达也只需取两端。
func (v *optionVolumes) continuous(until, now time.Time) bool {
	if !now.After(until) {
		return true
	}
	if until.Before(now.Add(-longWindowThreshold)) {
		return false
	}
	through := until.UnixMilli()
	end := v.windowTime(now).UnixMilli()
	for minute := through/minuteMS - 1; minute <= end/minuteMS; minute++ {
		start := minute * minuteMS
		b := &v.minutes[minute%int64(len(v.minutes))]
		if b.start != start {
			continue
		}
		first, last := start+minuteMS, start-1
		if b.partial {
			// 只有总量时不能证明分钟内何时断开，保守保留之前的命中。
			first, last = start, start+minuteMS-1
		} else {
			for _, fill := range b.fills {
				first, last = min(first, fill.ms), max(last, fill.ms)
			}
		}
		if first > last {
			continue
		}
		if first > through {
			return false
		}
		through = max(through, last+minuteMS)
		if through >= end {
			return true
		}
	}
	return false
}
