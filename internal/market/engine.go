// Package market 行情域：全市场完整 ticker 与盘口订阅、内存滑动窗口指标计算、
// 监控池过滤与真实 K 线历史回填。引擎不做网络 IO（由适配器喂入 Tick），
// 窗口计算逻辑可脱离网络单测。
//
// 并发结构：Engine.mu 只保护 metas/series/bids/asks 等 map 本身（临界区仅查表/建表），
// 每条 Series 自带 RWMutex，点位读写与指标计算在币种粒度上并行，
// 互不阻塞；全池 Snapshots 再以固定 worker 池协程并行计算各币种快照。
package market

import (
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
)

// Series 单币种环形序列（切片实现，最近 70 分钟点位；小盘池规模下内存可控）。
// 点位按时间升序追加（SeedPoint 回填乱序时内部排序），窗口查询据此二分定位。
type Series struct {
	tickMu                   sync.Mutex // 同标的 REST 与 WS 写入按时间排序，禁止倒退
	tickAt                   time.Time
	mu                       sync.RWMutex
	points                   []model.Point
	firstLive                time.Time // 秒级异动不能用分钟回填近似实时起点
	maxAge                   time.Duration
	radar                    radarState
	radarMinute, radarWindow rollingVolume
	options                  *optionVolumes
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
	if s.firstLive.IsZero() {
		s.firstLive = p.TS
	}
	s.points = append(s.points, p)
	s.trimLocked(p.TS.Add(-s.maxAge))
}

// AddSeed 回填历史点位：追加后若与前一点乱序则整体重排（保持序列升序不变量）。
func (s *Series) AddSeed(p model.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.options != nil {
		s.options.seed(p)
		if i := s.firstIdxLocked(p.TS); i < len(s.points) && s.points[i].TS.Equal(p.TS) {
			return
		}
	}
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
	p, ok := s.pointAtLocked(now.Add(-d))
	return p.Price, ok
}

func (s *Series) pointAtLocked(target time.Time) (model.Point, bool) {
	i := sort.Search(len(s.points), func(i int) bool { return s.points[i].TS.After(target) })
	if i == 0 {
		return model.Point{}, false
	}
	return s.points[i-1], true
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
	if s.options != nil {
		return s.options.since(now, d)
	}
	v := 0.0
	for _, p := range s.points[s.firstIdxLocked(now.Add(-d)):] {
		v += p.Vol
	}
	return v
}

func (s *Series) ChangePct(now time.Time, d time.Duration) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pct, _ := s.changePctLocked(now, d)
	return pct
}

func (s *Series) changePctLocked(now time.Time, d time.Duration) (float64, bool) {
	cur := s.lastLocked()
	start := now.Add(-d)
	base, ok := s.pointAtLocked(start)
	if !ok || base.Price <= 0 || cur <= 0 {
		return 0, false
	}
	// 保留已有计算值。断流前的陈旧基准、窗内没有新行情的记录不参加排序。
	available := start.Sub(base.TS) <= min(d, time.Minute) && s.points[len(s.points)-1].TS.After(start)
	return (cur - base.Price) / base.Price * 100, available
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
	if s.options != nil && s.options.status(now, windowMin) != "" {
		return 0
	}
	if windowMin <= 0 {
		windowMin = 60
	}
	if s.options != nil {
		windowMin = min(windowMin, len(s.options.minutes)-1)
	}
	return s.volumeRatioLocked(now, windowMin, s.volumeSinceLocked(now, time.Minute), s.volumeSinceLocked(now, time.Duration(windowMin)*time.Minute))
}

func (s *Series) volumeRatioLocked(now time.Time, windowMin int, v1, total float64) float64 {
	if windowMin <= 0 {
		windowMin = 60
	}
	effMin := float64(windowMin)
	var from time.Time
	if len(s.points) > 0 {
		from = s.points[0].TS
	}
	if v := s.options; v != nil && v.managed && !v.historyStart.IsZero() && (from.IsZero() || v.historyStart.Before(from)) {
		from = v.historyStart
	}
	if !from.IsZero() {
		spanMin := now.Sub(from).Minutes()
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
	radar                   radarState
	last                    float64
	changes                 []model.WindowChange
	volume1m                float64
	volumeRatio             float64
	optionVolumeStatus      string
	optionRadarVolumeStatus string
	volatility              float64
	volatilityState         volatilityCoverage
}

func (s *Series) stats(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration) seriesStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if volWindowMin <= 0 {
		volWindowMin = 60
	}
	st := seriesStats{changes: make([]model.WindowChange, len(windows)), radar: s.radar}
	for i, w := range windows {
		// 长窗由 Snapshot 读取分钟线或交易所 24h 数据。新入池时仍保留所有列。
		c := model.WindowChange{WindowSec: int(w / time.Second), Unavailable: true}
		if w <= longWindowThreshold {
			pct, ok := s.changePctLocked(now, w)
			c.Pct, c.Unavailable = pct, !ok
		}
		st.changes[i] = c
	}
	if s.options != nil {
		volWindowMin = min(volWindowMin, len(s.options.minutes)-1)
		st.optionVolumeStatus = s.options.status(now, volWindowMin)
		if st.optionVolumeStatus == "" {
			st.volume1m = s.options.since(now, time.Minute)
			total := s.options.since(now, time.Duration(volWindowMin)*time.Minute)
			st.volumeRatio = s.volumeRatioLocked(now, volWindowMin, st.volume1m, total)
		}
		// 行情列与量价雷达可使用不同的滚动基准，只有各自切到缺口时才停用。
		if rule := st.radar.rules.criteria[volumeRule]; rule.Threshold > 0 {
			st.optionRadarVolumeStatus = s.options.status(now, rule.BaselineMin)
			if st.optionRadarVolumeStatus != "" {
				st.radar.active[volumeRule] = false
				st.radar.reading.VolumeRatio = 0
			} else {
				s.recheckOptionVolumeLocked(now, &st.radar)
			}
		}
	}
	if len(s.points) == 0 {
		return st
	}
	if volatilityWindow <= 0 {
		volatilityWindow = 15 * time.Minute
	}
	winStart := now.Add(-time.Duration(volWindowMin) * time.Minute)
	volStart := now.Add(-volatilityWindow)
	// 单遍扫描覆盖三路窗口（量比窗口 / 波动率窗口 / 1m 成交量），
	// 起点取三者最早界，后续由各下标界分流。
	v1Idx := s.firstIdxLocked(now.Add(-time.Minute))
	volIdx := s.firstIdxLocked(volStart)
	winIdx := s.firstIdxLocked(winStart)
	startIdx := min(winIdx, volIdx)

	st.last = s.lastLocked()

	volTotal := 0.0
	hi, lo, first := 0.0, 0.0, 0.0
	for i := startIdx; i < len(s.points); i++ {
		p := s.points[i]
		if s.options == nil && i >= winIdx {
			volTotal += p.Vol
			if i >= v1Idx {
				st.volume1m += p.Vol
			}
		}
		if i >= volIdx {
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
		// 窗口首个样本过迟、仅有同一时刻的报价，都不能当成完整的零波动。
		begin, end := s.points[volIdx], s.points[len(s.points)-1]
		if !s.points[0].TS.After(volStart) && begin.TS.Sub(volStart) <= min(volatilityWindow, time.Minute) &&
			begin.Price > 0 && end.Price > 0 && end.TS.After(begin.TS) && lo > 0 {
			st.volatilityState = volatilityComplete
		}
	}
	if s.options == nil {
		st.volumeRatio = s.volumeRatioLocked(now, volWindowMin, st.volume1m, volTotal)
		s.recheckTickerVolumeLocked(now, &st.radar)
	}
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
	mu             sync.RWMutex
	recoverOptions bool // 正式行情源需在新合约可接收逐笔前开启回补
	radar          radarConfig
	radarHistory   map[radarKey]radarCooldown // 只在监控池变更时读写
	quoteSeq       uint64                     // ticker 和盘口并发到达，在更新报价时确定先后顺序
	poolSet        bool                       // 显式空池也拒绝市场全量推送
	metas          map[string]model.SymbolMeta
	series         map[string]*Series
	bars           map[string]*barRing // 长窗口（>70min）1m K 线缓冲，与 tick 序列并行
	bids           map[string]float64
	asks           map[string]float64
	bookAt         map[string]time.Time
	display        displayBooks // isolated from live books and all strategy readers
	cooldownUntil  map[string]time.Time
	lastSignal     map[string]string
	lastTick       time.Time
	startedAt      time.Time // 引擎创建时间，lastTick 为零时以此计算陈旧时长（看门狗判活）
}

func NewEngine() *Engine {
	return &Engine{
		metas: map[string]model.SymbolMeta{}, series: map[string]*Series{}, bars: map[string]*barRing{},
		bids: map[string]float64{}, asks: map[string]float64{}, bookAt: map[string]time.Time{},
		cooldownUntil: map[string]time.Time{}, lastSignal: map[string]string{},
		startedAt: time.Now(),
	}
}

func (e *Engine) SetUniverse(metas []model.SymbolMeta) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setUniverseLocked(metas)
}

// SyncExitOnly reconciles the extra symbols needed by open orders and
// positions. Keep all eligible metadata, live prices and existing series.
func (e *Engine) SyncExitOnly(tracked map[string]float64) ([]model.SymbolMeta, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var changed bool
	for sym, meta := range e.metas {
		if meta.ExitOnly {
			if _, held := tracked[sym]; !held {
				changed = true
				break
			}
		}
	}
	for sym := range tracked {
		if _, exists := e.metas[sym]; !exists {
			changed = true
			break
		}
	}
	if !changed {
		return nil, false
	}
	next := make([]model.SymbolMeta, 0, len(e.metas)+len(tracked))
	for sym, meta := range e.metas {
		if _, held := tracked[sym]; held || !meta.ExitOnly {
			next = append(next, meta)
		}
	}
	for sym, tick := range tracked {
		if _, exists := e.metas[sym]; !exists {
			next = append(next, model.SymbolMeta{Symbol: sym, TickSize: tick, ExitOnly: true})
		}
	}
	e.setUniverseLocked(next)
	return next, true
}

func (e *Engine) setUniverseLocked(metas []model.SymbolMeta) {
	now := time.Now()
	newMetas := map[string]model.SymbolMeta{}
	for _, m := range metas {
		newMetas[m.Symbol] = m
		if _, ok := e.series[m.Symbol]; !ok {
			e.series[m.Symbol] = e.newRadarSeriesLocked(m.Symbol, now)
		}
		if _, ok := e.bars[m.Symbol]; !ok {
			e.bars[m.Symbol] = &barRing{}
		}
	}
	e.metas = newMetas
	e.poolSet = true
	if len(metas) == 0 {
		e.display = displayBooks{}
		clear(e.bars)
		clear(e.bids)
		clear(e.asks)
		clear(e.bookAt)
		clear(e.cooldownUntil)
		clear(e.lastSignal)
		e.lastTick, e.startedAt = time.Time{}, time.Now()
	}
	// 清理已下架币种的序列与伴随状态
	for s := range e.series {
		if _, ok := newMetas[s]; !ok {
			e.retireRadarLocked(s, now)
			delete(e.series, s)
			delete(e.bars, s)
			delete(e.bids, s)
			delete(e.asks, s)
			delete(e.bookAt, s)
			delete(e.display.books, s)
			delete(e.cooldownUntil, s)
			delete(e.lastSignal, s)
		}
	}
	e.pruneRadarHistoryLocked(now)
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
	if t.Symbol == "" || !(t.Price > 0) || math.IsInf(t.Price, 0) || !(t.VolDelta >= 0) || math.IsInf(t.VolDelta, 0) {
		return
	}
	s := e.seriesOf(t.Symbol)
	if s == nil {
		e.mu.Lock()
		s = e.series[t.Symbol]
		if s == nil && !e.poolSet && len(e.metas) == 0 {
			s = NewSeries()
			e.series[t.Symbol] = s
			e.metas[t.Symbol] = model.SymbolMeta{Symbol: t.Symbol, Status: "TRADING"}
		}
		e.mu.Unlock()
		if s == nil {
			return
		}
	}
	// 等待同合约写入时不占用全市场锁。快照、K 线和雷达只能接受同一批点。
	s.tickMu.Lock()
	e.mu.Lock()
	if e.series[t.Symbol] != s || t.TS.Before(s.tickAt) || t.OptionLastPrice && t.TS.Before(e.bookAt[t.Symbol]) {
		e.mu.Unlock()
		s.tickMu.Unlock()
		return
	}
	s.tickAt = t.TS
	ring := e.bars[t.Symbol]
	if ring == nil {
		ring = &barRing{}
		e.bars[t.Symbol] = ring
	}
	if t.Bid > 0 && t.Ask >= t.Bid && !math.IsInf(t.Ask, 0) && !t.TS.Before(e.bookAt[t.Symbol]) && e.display.books[t.Symbol] == nil {
		e.bids[t.Symbol] = t.Bid
		e.asks[t.Symbol] = t.Ask
		e.bookAt[t.Symbol] = t.TS
	} else {
		t.Bid, t.Ask = 0, 0
	}
	meta := e.metas[t.Symbol]
	meta.LastPrice = t.Price
	e.metas[t.Symbol] = meta
	e.quoteSeq++
	cfg, quote := e.radar, radarQuote{e.quoteSeq, t.Bid, t.Ask}
	if t.TS.After(e.lastTick) {
		e.lastTick = t.TS
	}
	e.mu.Unlock()

	s.mu.Lock()
	if s.options == nil {
		s.recheckTickerVolumeLocked(t.TS, &s.radar)
	}
	s.addLocked(model.Point{TS: t.TS, Price: t.Price, Vol: t.VolDelta, OptionLastPrice: t.OptionLastPrice})
	var event *model.RadarEvent
	if !t.OptionLastPrice {
		event = s.updateRadarLocked(cfg.rules, meta, t.TS, quote, false)
	}
	s.mu.Unlock()
	ring.addTick(t)
	s.tickMu.Unlock()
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
	if !(bid > 0 && ask >= bid) || math.IsInf(ask, 0) {
		return // 交叉/残缺盘口丢弃，保留上次有效值
	}
	// U 本位和期权已经独立校验推送来源、时间与序号。旧成交价不能掩盖真实宽价差。
	if s := e.seriesOf(symbol); s != nil {
		s.mu.RLock()
		last, r := s.lastLocked(), s.radar.rules
		s.mu.RUnlock()
		if (r == nil || r.universe != "options" && r.universe != "futures") && last > 0 {
			if bid < last*0.75 || bid > last*1.25 || ask < last*0.75 || ask > last*1.25 {
				return
			}
		}
	}
	e.mu.Lock()
	s := e.series[symbol]
	if e.poolSet && s == nil || e.display.books[symbol] != nil {
		e.mu.Unlock()
		return
	}
	e.bids[symbol] = bid
	e.asks[symbol] = ask
	e.bookAt[symbol] = time.Now()
	e.quoteSeq++
	cfg, meta, quote := e.radar, e.metas[symbol], radarQuote{e.quoteSeq, bid, ask}
	e.mu.Unlock()
	if s != nil && cfg.rules != nil && (cfg.rules.criteria[spreadRule].Threshold > 0 ||
		cfg.rules.universe == "options" && cfg.rules.criteria[volumeRule].Threshold > 0) {
		s.mu.Lock()
		event := s.updateRadarLocked(cfg.rules, meta, time.Now(), quote, true)
		s.mu.Unlock()
		cfg.emit(event)
	}
}

// InvalidateBook 断线或任一侧撤空后，不能拿上次的盘口继续展示价差或检查委托。
// 保留命中记忆，重连首帧仍为同一轮宽价差时不重复记录。
func (e *Engine) InvalidateBook(symbol string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.display.books[symbol] != nil {
		return
	}
	e.invalidateBookLocked(symbol)
}

func (e *Engine) invalidateBookLocked(symbol string) {
	delete(e.bids, symbol)
	delete(e.asks, symbol)
	delete(e.bookAt, symbol)
	if s := e.series[symbol]; s != nil {
		e.quoteSeq++
		s.mu.Lock()
		s.radar.quoteSeq = e.quoteSeq
		s.radar.reading.BookSource = ""
		s.radar.reading.SpreadPct = 0
		s.radar.reading.ReferencePrice = 0
		if s.options != nil {
			s.radar.lastMid = time.Time{}
			s.radar.active[volumeRule] = false
		}
		s.mu.Unlock()
	}
}

const derivativeBookTTL = time.Minute

// 两条独立的公共盘口流即便长时间静默，价格时钟也可能仍在推进。
func (e *Engine) bookLocked(symbol string, now time.Time) (float64, float64) {
	if r := e.radar.rules; r != nil && (r.universe == "futures" || r.universe == "options") &&
		now.Sub(e.bookAt[symbol]) >= derivativeBookTTL {
		return 0, 0
	}
	return e.bids[symbol], e.asks[symbol]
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
	spread, hasSpread := bookSpread(e.bookLocked(symbol, time.Now()))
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
	return e.bookLocked(symbol, time.Now())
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
	return e.snapshot(symbol, now, volWindowMin, windows, volatilityWindow, hasPos, false)
}

func (e *Engine) snapshot(symbol string, now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool, display bool) (model.Snapshot, bool) {
	if len(windows) == 0 {
		windows = defaultChangeWindows
	}
	if volatilityWindow <= 0 {
		volatilityWindow = 15 * time.Minute
	}
	e.mu.RLock()
	meta, ok := e.metas[symbol]
	s := e.series[symbol]
	bid, ask := e.bookLocked(symbol, now)
	var source string
	var bookAt int64
	if display {
		if book := e.display.books[symbol]; book != nil {
			source = "paused"
			if e.display.interval > 0 {
				source = "snapshot"
				if !book.at.IsZero() && now.Sub(book.at) < 2*e.display.interval {
					bid, ask, bookAt = book.bid, book.ask, book.at.UnixMilli()
				}
			}
		} else if bid > 0 {
			source, bookAt = "realtime", e.bookAt[symbol].UnixMilli()
		}
	}
	coolUntil := e.cooldownUntil[symbol]
	lastSig := e.lastSignal[symbol]
	e.mu.RUnlock()
	if !ok || s == nil {
		return model.Snapshot{}, false
	}
	st := s.stats(now, volWindowMin, windows, volatilityWindow)
	ring := e.barRingOf(symbol)
	if volatilityWindow > longWindowThreshold {
		st.volatilityState = volatilityIncomplete
		if ring != nil {
			if v, ok, coverage := ring.volatility(now, volatilityWindow); ok {
				st.volatility = v
				st.volatilityState = coverage
			}
		}
	}

	// 长窗口数据源分流：=24h 取交易所 ticker 元数据；>70min 取 1m K 线缓冲；其余用 tick 序列结果。
	hasChange24h := meta.HasChange24h || meta.PriceChange24h != 0
	var ch1m, ch5m, ch15m float64
	for i, w := range windows {
		change := &st.changes[i]
		switch {
		case w == 24*time.Hour:
			change.Pct, change.Unavailable = meta.PriceChange24h, !hasChange24h
		case w > longWindowThreshold && ring != nil:
			pct, ok := ring.changePct(now, w)
			change.Pct, change.Unavailable = pct, !ok
		}
		switch w {
		case time.Minute:
			ch1m = change.Pct
		case 5 * time.Minute:
			ch5m = change.Pct
		case 15 * time.Minute:
			ch15m = change.Pct
		}
	}

	spread, hasSpread := bookSpread(bid, ask)
	cool := coolUntil.After(now)
	var remain int64
	if cool {
		remain = int64(coolUntil.Sub(now).Seconds())
	}
	if !hasSpread {
		st.radar.active[spreadRule] = false
		st.radar.reading.SpreadPct = 0
		if st.radar.reading.BookSource == "snapshot" {
			st.radar.reading.ReferencePrice = 0
			st.radar.reading.BookSource = ""
		}
	}
	radar, volumeAlert := st.radar.current(now)
	return model.Snapshot{
		Symbol: symbol, Price: st.last, ExitOnly: meta.ExitOnly, ContractType: meta.ContractType,
		Radar:                   radar,
		VolumeAlert:             volumeAlert,
		OptionVolumeStatus:      st.optionVolumeStatus,
		OptionRadarVolumeStatus: st.optionRadarVolumeStatus,
		Changes:                 st.changes,
		Change1mPct:             ch1m,
		Change5mPct:             ch5m,
		Change15mPct:            ch15m,
		Change24hPct:            meta.PriceChange24h,
		Volume1m:                st.volume1m,
		VolumeRatio:             st.volumeRatio,
		SpreadPct:               spread,
		HasSpread:               hasSpread,
		BookSource:              source, BookAt: bookAt,
		HasQuoteVolume24h:    meta.HasQuoteVolume24h || meta.QuoteVolume24h > 0,
		HasChange24h:         hasChange24h,
		QuoteVolume24h:       meta.QuoteVolume24h,
		VolatilityPct:        st.volatility,
		VolatilityWindowSec:  int(volatilityWindow / time.Second),
		VolatilityIncomplete: st.volatilityState == volatilityIncomplete,
		VolatilityGapped:     st.volatilityState == volatilityGapped,
		InCooldown:           cool, CooldownRemain: remain,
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
	return e.snapshots(now, volWindowMin, windows, volatilityWindow, hasPos, true)
}

// LiveSnapshots intentionally excludes scanner-only observations from exports.
func (e *Engine) LiveSnapshots(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool) []model.Snapshot {
	return e.snapshots(now, volWindowMin, windows, volatilityWindow, hasPos, false)
}

func (e *Engine) snapshots(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool, display bool) []model.Snapshot {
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
				if snap, ok := e.snapshot(syms[i], now, volWindowMin, windows, volatilityWindow, hasPos, display); ok {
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
