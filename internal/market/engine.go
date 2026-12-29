// Package market 行情域：全市场完整 ticker 与盘口订阅、内存滑动窗口指标计算、
// 监控池过滤与真实 K 线历史回填。引擎不做网络 IO（由适配器喂入 Tick），
// 窗口计算逻辑可脱离网络单测。
//
// 并发结构：Engine.mu 只保护 metas/series/bids/asks 等 map 本身（临界区仅查表/建表），
// 每条 Series 自带 RWMutex，点位读写与指标计算在币种粒度上并行，
// 互不阻塞；全池 Snapshots 再以固定 worker 池协程并行计算各币种快照。
package market

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
)

// Series 单币种环形序列（切片实现，最近 70 分钟点位；小盘池规模下内存可控）。
// 点位按时间升序追加（SeedPoint 回填乱序时内部排序），窗口查询据此二分定位。
type Series struct {
	mu                       sync.RWMutex
	points                   []model.Point
	maxAge                   time.Duration
	radar                    radarState
	radarMinute, radarWindow rollingVolume
}

func NewSeries() *Series { return &Series{maxAge: 70 * time.Minute} }

// firstIdxLocked 返回首个 TS >= t 的下标（须持读/写锁调用）。
func (s *Series) firstIdxLocked(t time.Time) int {
	return sort.Search(len(s.points), func(i int) bool { return !s.points[i].TS.Before(t) })
}

// trimLocked 按 cut 裁剪过期点位（须持写锁）。摊销策略：过期点较少时只前移切片头，
// 积累到阈值才整段搬移，避免稳态下每 tick 全量拷贝整个窗口。
func (s *Series) trimLocked(cut time.Time) {
	i := s.firstIdxLocked(cut)
	if i == 0 {
		return
	}
	s.radarMinute.trim(s.points, i)
	s.radarWindow.trim(s.points, i)
	if i >= 1024 || i*2 >= len(s.points) {
		s.points = append(s.points[:0], s.points[i:]...)
	} else {
		s.points = s.points[i:]
	}
}

// Add 追加采样点到序列尾部，并按 maxAge 裁剪过期点位（头部截断）。
func (s *Series) Add(p model.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addLocked(p)
}

func (s *Series) addLocked(p model.Point) {
	s.points = append(s.points, p)
	s.trimLocked(p.TS.Add(-s.maxAge))
}

// AddSeed 回填历史点位：追加后若与前一点乱序则整体重排（保持序列升序不变量）。
func (s *Series) AddSeed(p model.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// 回填可能重排下标，下次实时更新重新建立滚动量。
	s.radarMinute, s.radarWindow = rollingVolume{}, rollingVolume{}
	s.points = append(s.points, p)
	s.trimLocked(p.TS.Add(-s.maxAge))
	if n := len(s.points); n >= 2 && s.points[n-2].TS.After(p.TS) {
		sort.Slice(s.points, func(i, j int) bool { return s.points[i].TS.Before(s.points[j].TS) })
	}
}

// priceAgoLocked 返回不晚于 now-d 的最新采样价（须持锁调用）。
func (s *Series) priceAgoLocked(now time.Time, d time.Duration) (float64, bool) {
	target := now.Add(-d)
	i := sort.Search(len(s.points), func(i int) bool { return s.points[i].TS.After(target) })
	if i == 0 {
		return 0, false
	}
	return s.points[i-1].Price, true
}

// PriceAgo 返回不晚于 now-d 的最新采样价；窗口内无此时间点的点位时 found=false，
// 调用方据此把对应周期涨跌幅记为 0（数据时长不足该周期）。
func (s *Series) PriceAgo(now time.Time, d time.Duration) (float64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.priceAgoLocked(now, d)
}

func (s *Series) VolumeSince(now time.Time, d time.Duration) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.volumeSinceLocked(now, d)
}

func (s *Series) volumeSinceLocked(now time.Time, d time.Duration) float64 {
	v := 0.0
	for _, p := range s.points[s.firstIdxLocked(now.Add(-d)):] {
		v += p.Vol
	}
	return v
}

func (s *Series) ChangePct(now time.Time, d time.Duration) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.changePctLocked(now, d)
}

func (s *Series) changePctLocked(now time.Time, d time.Duration) float64 {
	cur := s.lastLocked()
	old, ok := s.priceAgoLocked(now, d)
	if !ok || old <= 0 || cur <= 0 {
		return 0
	}
	return (cur - old) / old * 100
}

func (s *Series) Last() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastLocked()
}

func (s *Series) lastLocked() float64 {
	if len(s.points) == 0 {
		return 0
	}
	return s.points[len(s.points)-1].Price
}

// VolumeRatio 当前1分钟量 / 过去窗口分钟均量。
// 数据跨度均摊：不足整窗时按已有分钟数作分母，避免只有 1 分钟数据时量比被
// 窗口长度倍数放大而误触发。
func (s *Series) VolumeRatio(now time.Time, windowMin int) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.volumeRatioLocked(now, windowMin, s.volumeSinceLocked(now, time.Minute), s.volumeSinceLocked(now, time.Duration(max(windowMin, 1))*time.Minute))
}

func (s *Series) volumeRatioLocked(now time.Time, windowMin int, v1, total float64) float64 {
	if windowMin <= 0 {
		windowMin = 60
	}
	effMin := float64(windowMin)
	if len(s.points) > 0 {
		spanMin := now.Sub(s.points[0].TS).Minutes()
		if spanMin < effMin {
			effMin = spanMin
		}
		if effMin < 1 {
			effMin = 1
		}
	}
	avg1m := total / effMin
	if avg1m <= 0 {
		return 0
	}
	return v1 / avg1m
}

func (s *Series) VolatilityPct(now time.Time, d time.Duration) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.volatilityLocked(now, d)
}

func (s *Series) volatilityLocked(now time.Time, d time.Duration) float64 {
	hi, lo, first := 0.0, 0.0, 0.0
	for _, p := range s.points[s.firstIdxLocked(now.Add(-d)):] {
		if first == 0 {
			first = p.Price
		}
		if hi == 0 || p.Price > hi {
			hi = p.Price
		}
		if lo == 0 || p.Price < lo {
			lo = p.Price
		}
	}
	if first <= 0 || hi <= 0 {
		return 0
	}
	return (hi - lo) / first * 100
}

// seriesStats 一次扫描得到的窗口指标（单锁内单遍计算，替代原多遍重复扫描）。
// changes 与入参 windows 一一对应（可配置涨跌幅窗口，见 config.Scanner）。
type seriesStats struct {
	radar       radarState
	last        float64
	changes     []float64
	volume1m    float64
	volumeRatio float64
	volatility  float64
}

func (s *Series) stats(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration) seriesStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.points) == 0 {
		// 无点位也要按窗口数返回零值 changes，否则上层按窗口下标访问会越界 panic
		//（新入池币种在 tick/回填到达前必然经历此状态）。
		return seriesStats{changes: make([]float64, len(windows))}
	}
	if volWindowMin <= 0 {
		volWindowMin = 60
	}
	if volatilityWindow <= 0 {
		volatilityWindow = 15 * time.Minute
	}
	winStart := now.Add(-time.Duration(volWindowMin) * time.Minute)
	volStart := now.Add(-volatilityWindow)
	// 单遍扫描覆盖三路窗口（量比窗口 / 波动率窗口 / 1m 成交量），
	// 起点取三者最早界，后续由各下标界分流。
	startIdx := s.firstIdxLocked(winStart)
	if i := s.firstIdxLocked(volStart); i < startIdx {
		startIdx = i
	}
	v1Idx := s.firstIdxLocked(now.Add(-time.Minute))
	vol15Idx := s.firstIdxLocked(volStart)
	winIdx := s.firstIdxLocked(winStart)

	var st seriesStats
	st.radar = s.radar
	st.last = s.lastLocked()
	st.changes = make([]float64, len(windows))
	for i, w := range windows {
		st.changes[i] = s.changePctLocked(now, w)
	}

	volTotal := 0.0
	hi, lo, first := 0.0, 0.0, 0.0
	for i := startIdx; i < len(s.points); i++ {
		p := s.points[i]
		if i >= winIdx {
			volTotal += p.Vol
			if i >= v1Idx {
				st.volume1m += p.Vol
			}
		}
		if i >= vol15Idx {
			if first == 0 {
				first = p.Price
			}
			if hi == 0 || p.Price > hi {
				hi = p.Price
			}
			if lo == 0 || p.Price < lo {
				lo = p.Price
			}
		}
	}
	if first > 0 && hi > 0 {
		st.volatility = (hi - lo) / first * 100
	}
	st.volumeRatio = s.volumeRatioLocked(now, volWindowMin, st.volume1m, volTotal)
	return st
}

// Candles1m 按分钟桶聚合最近 limit 根 1m K 线：open 为桶内首价、close 为桶内末价、
// volume 为桶内成交量之和，输出按时间升序。点位序列本身升序，单遍顺序分桶即可
// （原实现建 map 后再排序，纯重复工作）。
func (s *Series) Candles1m(limit int) []model.Candle {
	if limit <= 0 {
		limit = 60
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]model.Candle, 0, 64)
	for _, p := range s.points {
		ts := p.TS.Unix() / 60 * 60
		if len(out) == 0 || out[len(out)-1].TS != ts {
			out = append(out, model.Candle{TS: ts, Open: p.Price, High: p.Price, Low: p.Price, Close: p.Price})
		}
		c := &out[len(out)-1]
		c.Close = p.Price
		if p.Price > c.High {
			c.High = p.Price
		}
		if p.Price < c.Low {
			c.Low = p.Price
		}
		c.Vol += p.Vol
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (s *Series) pointCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.points)
}

func (s *Series) spanSeconds() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.points) == 0 {
		return 0
	}
	return int64(s.points[len(s.points)-1].TS.Sub(s.points[0].TS).Seconds())
}

// Engine 全市场内存行情引擎：元数据 + 每币种滑动窗口 + 最新 bid/ask。
// mu 只保护 map 结构本身；点位序列的读写在 Series 粒度上并行（见包注释）。
type Engine struct {
	mu            sync.RWMutex
	radar         radarConfig
	quoteSeq      uint64 // ticker 和盘口并发到达，在更新报价时确定先后顺序
	poolSet       bool   // 显式空池也拒绝市场全量推送
	metas         map[string]model.SymbolMeta
	series        map[string]*Series
	bars          map[string]*barRing // 长窗口（>70min）1m K 线缓冲，与 tick 序列并行
	bids          map[string]float64
	asks          map[string]float64
	cooldownUntil map[string]time.Time
	lastSignal    map[string]string
	lastTick      time.Time
	startedAt     time.Time // 引擎创建时间，lastTick 为零时以此计算陈旧时长（看门狗判活）
}

func NewEngine() *Engine {
	return &Engine{
		metas: map[string]model.SymbolMeta{}, series: map[string]*Series{}, bars: map[string]*barRing{},
		bids: map[string]float64{}, asks: map[string]float64{},
		cooldownUntil: map[string]time.Time{}, lastSignal: map[string]string{},
		startedAt: time.Now(),
	}
}

func (e *Engine) SetUniverse(metas []model.SymbolMeta) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setUniverseLocked(metas)
}

func (e *Engine) setUniverseLocked(metas []model.SymbolMeta) {
	newMetas := map[string]model.SymbolMeta{}
	for _, m := range metas {
		newMetas[m.Symbol] = m
		if _, ok := e.series[m.Symbol]; !ok {
			e.series[m.Symbol] = NewSeries()
		}
		if _, ok := e.bars[m.Symbol]; !ok {
			e.bars[m.Symbol] = &barRing{}
		}
	}
	e.metas = newMetas
	e.poolSet = true
	if len(metas) == 0 {
		clear(e.bars)
		clear(e.bids)
		clear(e.asks)
		clear(e.cooldownUntil)
		clear(e.lastSignal)
		e.lastTick, e.startedAt = time.Time{}, time.Now()
	}
	// 清理已下架币种的序列与伴随状态
	for s := range e.series {
		if _, ok := newMetas[s]; !ok {
			delete(e.series, s)
			delete(e.bars, s)
			delete(e.bids, s)
			delete(e.asks, s)
			delete(e.cooldownUntil, s)
			delete(e.lastSignal, s)
		}
	}
}

func (e *Engine) Metas() []model.SymbolMeta {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]model.SymbolMeta, 0, len(e.metas))
	for _, m := range e.metas {
		out = append(out, m)
	}
	return out
}

// Meta 单币种元数据查表（替代调用方遍历 Metas() 全量过滤的 O(n) 扫描）。
func (e *Engine) Meta(symbol string) (model.SymbolMeta, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	m, ok := e.metas[symbol]
	return m, ok
}

// seriesOf 取币种序列指针（只在 map 锁下取指针，序列内部读写自锁）。
func (e *Engine) seriesOf(symbol string) *Series {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.series[symbol]
}

// OnTick 全市场推送入口：监控池已建立时只接受池内币种（池外 Tick 直接丢弃，
// 不建序列）；写入点位序列，并以 Tick.Bid/Ask（大于 0 时）更新盘口。
// map 临界区仅查表/更新盘口，点位追加在锁外完成，不阻塞其他币种。
func (e *Engine) OnTick(t model.Tick) {
	e.mu.Lock()
	if e.poolSet || len(e.metas) > 0 {
		if _, ok := e.metas[t.Symbol]; !ok {
			e.mu.Unlock()
			return
		}
	}
	s := e.series[t.Symbol]
	if s == nil {
		s = NewSeries()
		e.series[t.Symbol] = s
		e.metas[t.Symbol] = model.SymbolMeta{Symbol: t.Symbol, Status: "TRADING"}
	}
	ring := e.bars[t.Symbol]
	if ring == nil {
		ring = &barRing{}
		e.bars[t.Symbol] = ring
	}
	if t.Bid > 0 {
		e.bids[t.Symbol] = t.Bid
	}
	if t.Ask > 0 {
		e.asks[t.Symbol] = t.Ask
	}
	meta := e.metas[t.Symbol]
	if t.Price > 0 {
		meta.LastPrice = t.Price
		e.metas[t.Symbol] = meta
	}
	e.quoteSeq++
	cfg, quote := e.radar, radarQuote{e.quoteSeq, e.bids[t.Symbol], e.asks[t.Symbol]}
	e.lastTick = t.TS
	e.mu.Unlock()

	s.mu.Lock()
	s.addLocked(model.Point{TS: t.TS, Price: t.Price, Vol: t.VolDelta})
	event := s.updateRadarLocked(cfg.rules, meta, t.TS, quote, false)
	s.mu.Unlock()
	ring.addTick(t)
	cfg.emit(event)
}

// barRingOf 取币种长窗口缓冲指针（map 锁下取指针，缓冲内部自锁）。
func (e *Engine) barRingOf(symbol string) *barRing {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.bars[symbol]
}

// SeedCandle 回填一根 1m K 线到长窗口缓冲（启动期历史回填）。
func (e *Engine) SeedCandle(symbol string, c model.Candle) {
	e.mu.Lock()
	ring := e.bars[symbol]
	if ring == nil && e.poolSet {
		e.mu.Unlock()
		return
	}
	if ring == nil {
		ring = &barRing{}
		e.bars[symbol] = ring
	}
	e.mu.Unlock()
	ring.seed(c)
}

// SeedPoint 回填历史点位（可选预热窗口，避免早期指标为空）。
func (e *Engine) SeedPoint(symbol string, p model.Point) {
	e.mu.Lock()
	s := e.series[symbol]
	if s == nil && e.poolSet {
		e.mu.Unlock()
		return
	}
	if s == nil {
		s = NewSeries()
		e.series[symbol] = s
	}
	e.mu.Unlock()
	s.AddSeed(p)
}

// OnBook 仅更新最新买卖一（不写入价格序列）。
func (e *Engine) OnBook(symbol string, bid, ask float64) {
	if bid <= 0 || ask <= 0 || bid > ask {
		return // 交叉/残缺盘口丢弃，保留上次有效值
	}
	// 合理性守卫：与最新成交价偏离超 25% 视为错位数据（解析或订阅异常），丢弃。
	if s := e.seriesOf(symbol); s != nil {
		if last := s.Last(); last > 0 {
			if bid < last*0.75 || bid > last*1.25 || ask < last*0.75 || ask > last*1.25 {
				return
			}
		}
	}
	e.mu.Lock()
	s := e.series[symbol]
	if e.poolSet && s == nil {
		e.mu.Unlock()
		return
	}
	e.bids[symbol] = bid
	e.asks[symbol] = ask
	e.quoteSeq++
	cfg, meta, quote := e.radar, e.metas[symbol], radarQuote{e.quoteSeq, bid, ask}
	e.mu.Unlock()
	if s != nil && cfg.rules.spread > 0 {
		s.mu.Lock()
		event := s.updateRadarLocked(cfg.rules, meta, time.Now(), quote, true)
		s.mu.Unlock()
		cfg.emit(event)
	}
}

// PointCount 当前窗口内的点位数量（回填判重用）。
func (e *Engine) PointCount(symbol string) int {
	if s := e.seriesOf(symbol); s != nil {
		return s.pointCount()
	}
	return 0
}

// HistorySpanSeconds 窗口内最新与最老点位的时间跨度（秒），无点位为 0。
func (e *Engine) HistorySpanSeconds(symbol string) int64 {
	if s := e.seriesOf(symbol); s != nil {
		return s.spanSeconds()
	}
	return 0
}

// RecentPrice refuses to price a timer or external signal from an old ticker.
func (e *Engine) RecentPrice(symbol string, now time.Time, maxAge time.Duration) (float64, bool) {
	s := e.seriesOf(symbol)
	if s == nil {
		return 0, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.points) == 0 {
		return 0, false
	}
	p := s.points[len(s.points)-1]
	age := now.Sub(p.TS)
	return p.Price, p.Price > 0 && age >= -2*time.Second && age <= maxAge
}

// EventSnapshot reads only the metadata used by filters and live expressions.
// Building the scanner's volatility and radar history for every trade is O(n).
func (e *Engine) EventSnapshot(symbol string) (model.Snapshot, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	m, ok := e.metas[symbol]
	spread, hasSpread := bookSpread(e.bids[symbol], e.asks[symbol])
	return model.Snapshot{Symbol: symbol, ExitOnly: m.ExitOnly, ContractType: m.ContractType, SpreadPct: spread, HasSpread: hasSpread,
		QuoteVolume24h: m.QuoteVolume24h, HasQuoteVolume24h: m.HasQuoteVolume24h || m.QuoteVolume24h > 0,
		Change24hPct: m.PriceChange24h, HasChange24h: m.HasChange24h || m.PriceChange24h != 0}, ok
}

func (e *Engine) Price(symbol string) (float64, bool) {
	s := e.seriesOf(symbol)
	if s == nil {
		return 0, false
	}
	if last := s.Last(); last > 0 {
		return last, true
	}
	return 0, false
}

func (e *Engine) BidAsk(symbol string) (bid, ask float64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.bids[symbol], e.asks[symbol]
}

func (e *Engine) LastTickAge() time.Duration {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.lastTick.IsZero() {
		return time.Since(e.startedAt)
	}
	return time.Since(e.lastTick)
}

func (e *Engine) MarkTriggered(symbol string, typ string, until time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cooldownUntil[symbol] = until
	e.lastSignal[symbol] = typ
}

func (e *Engine) InCooldown(symbol string, now time.Time) (bool, int64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	u := e.cooldownUntil[symbol]
	if u.After(now) {
		return true, int64(time.Until(u).Seconds())
	}
	return false, 0
}

// defaultChangeWindows 未配置窗口时的回退（与 config 默认一致）。
var defaultChangeWindows = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// Snapshot 计算单币种扫描投影：可配置窗口涨跌幅、近 1 分钟量、量比、价差、波动率与冷却状态。
// windows/volatilityWindow 由 config.Scanner 注入（空则回退默认 1m/5m/15m 与 15m 波动窗）；
// 旧字段 change1m/5m/15mPct 在对应窗口存在时镜像同步，兼容旧消费方。
// 只短暂持有 Engine 读锁摘取元数据/盘口/冷却状态，指标计算在序列锁内单遍完成，
// 不再像旧实现那样持全局锁全程扫描（期间所有币种 OnTick 都被阻塞）。
func (e *Engine) Snapshot(symbol string, now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool) (model.Snapshot, bool) {
	if len(windows) == 0 {
		windows = defaultChangeWindows
	}
	if volatilityWindow <= 0 {
		volatilityWindow = 15 * time.Minute
	}
	e.mu.RLock()
	meta, ok := e.metas[symbol]
	s := e.series[symbol]
	bid, ask := e.bids[symbol], e.asks[symbol]
	coolUntil := e.cooldownUntil[symbol]
	lastSig := e.lastSignal[symbol]
	rules := e.radar.rules
	e.mu.RUnlock()
	if !ok || s == nil {
		return model.Snapshot{}, false
	}
	st := s.stats(now, volWindowMin, windows, volatilityWindow)
	if volatilityWindow > longWindowThreshold {
		if ring := e.barRingOf(symbol); ring != nil {
			if v, ok := ring.volatility(now, volatilityWindow); ok {
				st.volatility = v
			}
		}
	}

	// 长窗口数据源分流：=24h 取交易所 ticker 元数据；>70min 取 1m K 线缓冲；其余用 tick 序列结果。
	ring := e.barRingOf(symbol)
	changes := make([]model.WindowChange, len(windows))
	var ch1m, ch5m, ch15m float64
	for i, w := range windows {
		var pct float64
		switch {
		case w == 24*time.Hour:
			pct = meta.PriceChange24h
		case w > longWindowThreshold:
			if ring != nil {
				if v, ok := ring.changePct(now, w); ok {
					pct = v
				}
			}
		case i < len(st.changes):
			pct = st.changes[i]
		}
		changes[i] = model.WindowChange{WindowSec: int(w / time.Second), Pct: pct}
		switch w {
		case time.Minute:
			ch1m = pct
		case 5 * time.Minute:
			ch5m = pct
		case 15 * time.Minute:
			ch15m = pct
		}
	}

	spread, hasSpread := bookSpread(bid, ask)
	cool := coolUntil.After(now)
	var remain int64
	if cool {
		remain = int64(coolUntil.Sub(now).Seconds())
	}
	return model.Snapshot{
		Symbol: symbol, Price: st.last, ExitOnly: meta.ExitOnly, ContractType: meta.ContractType,
		Radar:               st.radar.current(rules, now),
		VolumeAlert:         rules.volume > 0 && st.volumeRatio >= rules.volume,
		Changes:             changes,
		Change1mPct:         ch1m,
		Change5mPct:         ch5m,
		Change15mPct:        ch15m,
		Change24hPct:        meta.PriceChange24h,
		Volume1m:            st.volume1m,
		VolumeRatio:         st.volumeRatio,
		SpreadPct:           spread,
		HasSpread:           hasSpread,
		HasQuoteVolume24h:   meta.HasQuoteVolume24h || meta.QuoteVolume24h > 0,
		HasChange24h:        meta.HasChange24h || meta.PriceChange24h != 0,
		QuoteVolume24h:      meta.QuoteVolume24h,
		VolatilityPct:       st.volatility,
		VolatilityWindowSec: int(volatilityWindow / time.Second),
		InCooldown:          cool, CooldownRemain: remain,
		TickSize:    meta.TickSize,
		HasPosition: hasPos[symbol], SignalType: lastSig,
		TS: now,
	}, true
}

// snapshotWorkers 全池快照并行度上限（指标计算为 CPU 型，worker 数与核数同量级即可）。
const snapshotWorkers = 8

// Snapshots 全池快照（服务端初始序按 1m 涨跌幅绝对值降序，前端展示时再按用户选择排序）。
// 各币种快照以固定 worker 池协程并行计算，结果按收集序拼装后统一排序。
func (e *Engine) Snapshots(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool) []model.Snapshot {
	e.mu.RLock()
	syms := make([]string, 0, len(e.metas))
	for s := range e.metas {
		syms = append(syms, s)
	}
	e.mu.RUnlock()
	if len(syms) == 0 {
		return []model.Snapshot{}
	}

	results := make([]model.Snapshot, len(syms))
	oks := make([]bool, len(syms))
	workers := snapshotWorkers
	if len(syms) < workers {
		workers = len(syms)
	}
	var next atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(syms) {
					return
				}
				if snap, ok := e.Snapshot(syms[i], now, volWindowMin, windows, volatilityWindow, hasPos); ok {
					results[i] = snap
					oks[i] = true
				}
			}
		}()
	}
	wg.Wait()

	out := make([]model.Snapshot, 0, len(results))
	for i, snap := range results {
		if oks[i] {
			out = append(out, snap)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return absf(out[i].Change1mPct) > absf(out[j].Change1mPct)
	})
	return out
}

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func (e *Engine) Candles(symbol string, limit int) []model.Candle {
	if ring := e.barRingOf(symbol); ring != nil {
		if bars := ring.snapshot(limit); len(bars) > 0 {
			return bars
		}
	}
	s := e.seriesOf(symbol)
	if s == nil {
		return nil
	}
	return s.Candles1m(limit)
}
