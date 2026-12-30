package market

import (
	"strconv"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

const (
	riseRule = iota
	dropRule
	volumeRule
	spreadRule
	ruleCount
)

type radarRule struct {
	tag            string
	model.RadarHit // 静态参数。输出时填入对应的实测值。
}

// 每条规则单独标记版本。即使快速关开后参数相同，旧行情也不能重新激活规则。
type radarRules struct {
	universe string
	criteria [ruleCount]radarRule
	revision [ruleCount]uint64
	enabled  bool
}

func radarPeriod(sec int) string {
	if sec%60 == 0 {
		return strconv.Itoa(sec/60) + "m"
	}
	return strconv.Itoa(sec) + "s"
}

func newRadarRules(universe string, sc config.ScannerConfig) *radarRules {
	c := config.NormalizeScanner(sc).Radar
	r := &radarRules{universe: universe}
	r.criteria = [ruleCount]radarRule{
		riseRule: {radarPeriod(c.RiseWindowSec) + "急涨", model.RadarHit{Rule: "rise", Threshold: sc.AlertChange1mPct,
			WindowSec: c.RiseWindowSec, CooldownSec: c.RiseCooldownSec}},
		dropRule: {radarPeriod(c.DropWindowSec) + "急跌", model.RadarHit{Rule: "drop", Threshold: sc.AlertDrop5mPct,
			WindowSec: c.DropWindowSec, CooldownSec: c.DropCooldownSec}},
		volumeRule: {"量价齐升", model.RadarHit{Rule: "volume", Threshold: sc.AlertVolumeRatio,
			WindowSec: c.VolumeWindowSec, BaselineMin: c.VolumeBaselineMin, MinRisePct: c.VolumeMinRisePct, CooldownSec: c.VolumeCooldownSec}},
		spreadRule: {"价差异动", model.RadarHit{Rule: "spread", Threshold: sc.AlertSpreadPct, CooldownSec: c.SpreadCooldownSec}},
	}
	for i, on := range [...]bool{c.RiseEnabled, c.DropEnabled, c.VolumeEnabled, c.SpreadEnabled} {
		if !c.Enabled || !on || r.criteria[i].Threshold <= 0 {
			r.criteria[i].Threshold = 0
		} else {
			r.enabled = true
		}
	}
	return r
}

type radarConfig struct {
	rules  *radarRules
	record func(model.RadarEvent)
}

// SetMonitoredUniverse 原子安装行情池与异动阈值。定时发现刷新不会重新触发同一轮异动。
func (e *Engine) SetMonitoredUniverse(metas []model.SymbolMeta, universe string, sc config.ScannerConfig, record func(model.RadarEvent)) {
	r := newRadarRules(universe, sc)
	e.mu.Lock()
	defer e.mu.Unlock()
	if prev := e.radar.rules; prev != nil && prev.universe != universe {
		// 同名交易对在不同市场的价格基准、盘口和冷却均不可复用。
		e.setUniverseLocked(nil)
	}
	e.radar.record = record
	e.setRadarLocked(r)
	e.setUniverseLocked(metas)
}

// UpdateRadar 只替换当前市场的雷达规则，保留监控池、行情序列和历史记录器。
func (e *Engine) UpdateRadar(sc config.ScannerConfig) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if prev := e.radar.rules; prev != nil {
		e.setRadarLocked(newRadarRules(prev.universe, sc))
	}
}

func (e *Engine) setRadarLocked(next *radarRules) {
	prev := e.radar.rules
	if prev == nil || prev.universe != next.universe {
		e.radar.rules = next
		for _, s := range e.series {
			s.mu.Lock()
			s.radar.rules = next
			if next.universe == "options" {
				s.options = e.newOptionVolumesLocked(time.Now())
				for _, p := range s.points {
					s.options.seed(p)
				}
			}
			s.mu.Unlock()
		}
		return
	}
	next.revision = prev.revision
	if *prev == *next {
		return
	}
	var changed radarFlags
	for i, rule := range next.criteria {
		old := prev.criteria[i]
		// 单改冷却仍属于同一轮命中。最近写入时间也不因调整条件或开关而丢失。
		old.CooldownSec = rule.CooldownSec
		changed[i] = old != rule
		if changed[i] {
			next.revision[i]++
		}
	}
	e.radar.rules = next
	resetVolume := prev.criteria[volumeRule].BaselineMin != next.criteria[volumeRule].BaselineMin
	// 仅变更参数时按 Engine → Series 加锁，行情入口释放两把锁后才回调。
	for _, s := range e.series {
		s.mu.Lock()
		a := &s.radar
		for i, reset := range changed {
			if reset {
				a.active[i] = false
				if i == volumeRule && s.options != nil {
					s.options.quiet = false
					s.options.wasActive = false
				}
			}
		}
		if resetVolume {
			s.radarWindow = rollingVolume{}
			a.reading.VolumeRatio = 0
		}
		a.rules = next
		s.mu.Unlock()
	}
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

type radarFlags [ruleCount]bool

type radarState struct {
	rules       *radarRules
	retired     bool
	active      radarFlags
	values      [ruleCount]float64
	recorded    [ruleCount]time.Time
	volumeRise  float64
	reading     model.RadarReading
	quoteSeq    uint64
	priceSeq    uint64
	lastPrice   time.Time
	volumeUntil time.Time
	lastMid     time.Time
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
	r := &a.rules.criteria
	if age >= time.Duration(r[riseRule].WindowSec)*time.Second {
		a.active[riseRule] = false
	}
	if age >= time.Duration(r[dropRule].WindowSec)*time.Second {
		a.active[dropRule] = false
	}
	expired := age >= time.Duration(min(60, r[volumeRule].WindowSec))*time.Second
	if a.rules.universe == "options" {
		expired = !a.optionMidFresh(now) || now.After(a.volumeUntil)
	}
	if expired {
		a.active[volumeRule] = false
	}
	if age >= time.Minute {
		a.reading.Change1mPct = 0
		if a.rules.universe != "options" || expired {
			a.reading.VolumeRatio = 0
		}
	}
	if age >= 5*time.Minute {
		a.reading.Change5mPct = 0
	}
}

// 同一份证据用于实时和历史。实时返回全部活动项，历史只返回本次新进入且不在冷却期的项。
func (a *radarState) describe(flags radarFlags) model.RadarReading {
	m := a.reading
	for i, matched := range flags {
		if !matched {
			continue
		}
		r := a.rules.criteria[i]
		hit := r.RadarHit
		hit.Value = a.values[i]
		if i == volumeRule {
			hit.RisePct = a.volumeRise
		}
		m.Tags = append(m.Tags, r.tag)
		m.Hits = append(m.Hits, hit)
	}
	return m
}

func (a radarState) current(now time.Time) (*model.RadarReading, bool) {
	if a.active == (radarFlags{}) {
		return nil, false
	}
	a.expirePrice(now)
	if a.active == (radarFlags{}) {
		return nil, false
	}
	m := a.describe(a.active)
	return &m, a.active[volumeRule]
}

func (a *radarState) evaluate(i int, value float64) {
	r := a.rules.criteria[i]
	value = radarBoundary(value, r.Threshold)
	a.values[i] = value
	a.active[i] = r.Threshold > 0 && value >= r.Threshold
	if i == volumeRule {
		a.volumeRise = radarBoundary(a.volumeRise, r.MinRisePct)
		a.active[i] = a.active[i] && a.volumeRise > 0 && a.volumeRise >= r.MinRisePct
	}
}

func (a *radarState) match(i int, value float64, now time.Time) bool {
	wasActive := a.active[i]
	a.evaluate(i, value)
	if !a.active[i] || wasActive {
		return false
	}
	r := a.rules.criteria[i]
	if last := a.recorded[i]; !last.IsZero() && now.Sub(last) < time.Duration(r.CooldownSec)*time.Second {
		return false
	}
	a.recorded[i] = now
	return true
}

func (s *Series) optionVolumeValueLocked(now time.Time, a *radarState) float64 {
	rule := a.rules.criteria[volumeRule]
	a.reading.VolumeRatio = s.volumeRatioLocked(now, rule.BaselineMin, s.options.since(now, time.Minute),
		s.options.since(now, time.Duration(rule.BaselineMin)*time.Minute))
	a.volumeRise = s.radarChangeAtLocked(now, time.Duration(rule.WindowSec)*time.Second, a.reading.ReferencePrice)
	return a.reading.VolumeRatio
}

// 大单滑出近一分钟后，较新的小单仍可能留在窗口。先用旧成交复核
// 上次命中再加入新成交。此处只解除已有命中，快照在副本上做同样的复核。
func (s *Series) recheckOptionVolumeLocked(now time.Time, a *radarState) {
	if !a.active[volumeRule] || !a.optionMidFresh(now) ||
		s.options.status(now, a.rules.criteria[volumeRule].BaselineMin) != "" {
		return
	}
	a.evaluate(volumeRule, s.optionVolumeValueLocked(now, a))
}

func (s *Series) recheckTickerVolumeLocked(now time.Time, a *radarState) {
	if !a.active[volumeRule] || !now.After(a.lastPrice) {
		return
	}
	// 只移动局部副本的游标，读快照不能推进真实窗口或修改历史冷却。
	minute, baseline := s.radarMinute, s.radarWindow
	rule := a.rules.criteria[volumeRule]
	a.reading.VolumeRatio = s.volumeRatioLocked(now, rule.BaselineMin,
		minute.since(s.points, now.Add(-time.Minute)),
		baseline.since(s.points, now.Add(-time.Duration(rule.BaselineMin)*time.Minute)))
	a.volumeRise = s.radarChangeLocked(now, time.Duration(rule.WindowSec)*time.Second)
	a.evaluate(volumeRule, a.reading.VolumeRatio)
}

// 只在接收实时数据时推进状态。历史回填、查询快照和浏览器重连不会制造事件。
// 盘口只检查价差及期权的量价条件，不推进策略和主图的价格时钟。
func (s *Series) updateRadarLocked(source *radarRules, meta model.SymbolMeta, now time.Time, quote radarQuote, bookOnly bool) *model.RadarEvent {
	if source == nil || !source.enabled || source.universe == "" || !bookOnly && s.lastLocked() <= 0 {
		return nil
	}
	a := &s.radar
	if a.rules == nil { // 同规则下新入池的标的
		a.rules = source
	}
	r := a.rules
	if a.retired || !r.enabled || source.universe != r.universe ||
		!bookOnly && (quote.seq <= a.priceSeq || now.Before(a.lastPrice)) {
		return nil
	}
	// 等待序列锁时只改了另一条规则，仍要捕获这笔行情中未改规则的短暂尖峰。
	eligible := func(i int) bool {
		return source.revision[i] == r.revision[i] && r.criteria[i].Threshold > 0
	}
	price := !bookOnly && (source == r || eligible(riseRule) || eligible(dropRule) || eligible(volumeRule))
	book := quote.seq > a.quoteSeq && quote.bid > 0 && quote.ask > 0 &&
		(source == r || eligible(spreadRule) || s.options != nil && eligible(volumeRule))
	if !price && !book {
		return nil
	}
	a.expirePrice(now)
	var entered radarFlags
	m := &a.reading
	if s.options != nil && s.options.status(now, r.criteria[volumeRule].BaselineMin) != "" {
		m.VolumeRatio = 0
		a.active[volumeRule] = false
	}
	if price {
		if s.options == nil {
			m.ReferencePrice = 0
		}
		a.lastPrice, a.priceSeq = now, quote.seq
		m.Change1mPct = s.radarChangeLocked(now, time.Minute)
		m.Change5mPct = s.radarChangeLocked(now, 5*time.Minute)
		change := func(sec int) float64 {
			switch sec {
			case 60:
				return m.Change1mPct
			case 300:
				return m.Change5mPct
			}
			return s.radarChangeLocked(now, time.Duration(sec)*time.Second)
		}
		if eligible(riseRule) {
			entered[riseRule] = a.match(riseRule, change(r.criteria[riseRule].WindowSec), now)
		}
		if eligible(dropRule) {
			entered[dropRule] = a.match(dropRule, -change(r.criteria[dropRule].WindowSec), now)
		}
		if s.options == nil {
			v := r.criteria[volumeRule]
			m.VolumeRatio = s.volumeRatioLocked(now, v.BaselineMin, s.radarMinute.since(s.points, now.Add(-time.Minute)),
				s.radarWindow.since(s.points, now.Add(-time.Duration(v.BaselineMin)*time.Minute)))
			if eligible(volumeRule) {
				a.volumeRise = change(v.WindowSec)
				entered[volumeRule] = a.match(volumeRule, m.VolumeRatio, now)
			}
		}
	}
	// 纯价格 ticker 不重放旧盘口，迟到的 ticker 也不能覆盖新价差。
	if book {
		a.quoteSeq = quote.seq
		m.SpreadPct, _ = bookSpread(quote.bid, quote.ask)
		if eligible(spreadRule) {
			entered[spreadRule] = a.match(spreadRule, m.SpreadPct, now)
		}
		if bookOnly && (s.options != nil || s.lastLocked() <= 0) {
			m.ReferencePrice = (quote.bid + quote.ask) / 2
		}
		if bookOnly && s.options != nil && eligible(volumeRule) {
			a.lastMid = now
			entered[volumeRule] = s.matchOptionVolumeLocked(now)
		}
	}
	if price || a.active[spreadRule] || a.active[volumeRule] && s.options != nil {
		m.TS = now
	}
	if entered == (radarFlags{}) {
		return nil
	}
	ref := m.ReferencePrice
	if ref <= 0 {
		ref = s.lastLocked()
	}
	return &model.RadarEvent{RadarReading: a.describe(entered), Universe: r.universe,
		Symbol: meta.Symbol, TickSize: meta.TickSize, Price: ref}
}
