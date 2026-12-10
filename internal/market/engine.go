package market

import (
	"sort"
	"sync"
	"time"

	"binance-trader/internal/model"
)

// Series 单币种环形序列（切片实现，最近 70 分钟点位；小盘池规模下内存可控）。
type Series struct {
	points []model.Point
	maxAge time.Duration
}

func NewSeries() *Series { return &Series{maxAge: 70 * time.Minute} }

func (s *Series) Add(p model.Point) {
	s.points = append(s.points, p)
	cut := p.TS.Add(-s.maxAge)
	i := 0
	for i < len(s.points) && s.points[i].TS.Before(cut) {
		i++
	}
	if i > 0 {
		s.points = append([]model.Point{}, s.points[i:]...)
	}
}

// PriceAgo 返回 d 之前最接近的价点。
func (s *Series) PriceAgo(now time.Time, d time.Duration) (float64, bool) {
	target := now.Add(-d)
	best := 0.0
	found := false
	for _, p := range s.points {
		if !p.TS.After(target) {
			best = p.Price
			found = true
		} else {
			break
		}
	}
	return best, found
}

func (s *Series) VolumeSince(now time.Time, d time.Duration) float64 {
	from := now.Add(-d)
	v := 0.0
	for _, p := range s.points {
		if !p.TS.Before(from) {
			v += p.Vol
		}
	}
	return v
}

func (s *Series) ChangePct(now time.Time, d time.Duration) float64 {
	cur := s.Last()
	old, ok := s.PriceAgo(now, d)
	if !ok || old <= 0 || cur <= 0 {
		return 0
	}
	return (cur - old) / old * 100
}

func (s *Series) Last() float64 {
	if len(s.points) == 0 {
		return 0
	}
	return s.points[len(s.points)-1].Price
}

// VolumeRatio 当前1分钟量 / 过去窗口分钟均量。
// 冷启动修正：分母按实际数据跨度（不足窗口时按已有分钟数均摊），
// 避免只有 1 分钟数据时量比被放大到约 windowMin 倍误触发。
func (s *Series) VolumeRatio(now time.Time, windowMin int) float64 {
	if windowMin <= 0 {
		windowMin = 60
	}
	v1 := s.VolumeSince(now, time.Minute)
	total := s.VolumeSince(now, time.Duration(windowMin)*time.Minute)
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
	from := now.Add(-d)
	hi, lo, first := 0.0, 0.0, 0.0
	for _, p := range s.points {
		if p.TS.Before(from) {
			continue
		}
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

// Candles1m 聚合最近 limit 根 1m K 线。
func (s *Series) Candles1m(limit int) []model.Candle {
	if limit <= 0 {
		limit = 60
	}
	buckets := map[int64]*model.Candle{}
	order := []int64{}
	for _, p := range s.points {
		k := p.TS.Unix() / 60
		c := buckets[k]
		if c == nil {
			c = &model.Candle{TS: k * 60, Open: p.Price, High: p.Price, Low: p.Price, Close: p.Price}
			buckets[k] = c
			order = append(order, k)
		}
		c.Close = p.Price
		if p.Price > c.High {
			c.High = p.Price
		}
		if p.Price < c.Low {
			c.Low = p.Price
		}
		c.Vol += p.Vol
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	if len(order) > limit {
		order = order[len(order)-limit:]
	}
	out := make([]model.Candle, 0, len(order))
	for _, k := range order {
		out = append(out, *buckets[k])
	}
	return out
}

// Engine 全市场内存行情引擎：元数据 + 每币种滑动窗口 + 最新 bid/ask。
type Engine struct {
	mu            sync.RWMutex
	metas         map[string]model.SymbolMeta
	series        map[string]*Series
	bids          map[string]float64
	asks          map[string]float64
	cooldownUntil map[string]time.Time
	lastSignal    map[string]string
	lastTick      time.Time
}

func NewEngine() *Engine {
	return &Engine{
		metas: map[string]model.SymbolMeta{}, series: map[string]*Series{},
		bids: map[string]float64{}, asks: map[string]float64{},
		cooldownUntil: map[string]time.Time{}, lastSignal: map[string]string{},
	}
}

func (e *Engine) SetUniverse(metas []model.SymbolMeta) {
	e.mu.Lock()
	defer e.mu.Unlock()
	newMetas := map[string]model.SymbolMeta{}
	for _, m := range metas {
		newMetas[m.Symbol] = m
		if _, ok := e.series[m.Symbol]; !ok {
			e.series[m.Symbol] = NewSeries()
		}
	}
	e.metas = newMetas
	// 清理已下架币种的序列
	for s := range e.series {
		if _, ok := newMetas[s]; !ok {
			delete(e.series, s)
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

func (e *Engine) OnTick(t model.Tick) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// 全市场流会推送池外币种：监控池已建立时只接受池内币种（种子期 metas 为空才放行）。
	if len(e.metas) > 0 {
		if _, ok := e.metas[t.Symbol]; !ok {
			return
		}
	}
	s := e.series[t.Symbol]
	if s == nil {
		s = NewSeries()
		e.series[t.Symbol] = s
		e.metas[t.Symbol] = model.SymbolMeta{Symbol: t.Symbol, Status: "TRADING"}
	}
	vol := t.VolDelta
	// miniTicker 给累计量时在此换算增量（调用方也可直接给 VolDelta）
	s.Add(model.Point{TS: t.TS, Price: t.Price, Vol: vol})
	if t.Bid > 0 {
		e.bids[t.Symbol] = t.Bid
	}
	if t.Ask > 0 {
		e.asks[t.Symbol] = t.Ask
	}
	if meta, ok := e.metas[t.Symbol]; ok && t.Price > 0 {
		meta.LastPrice = t.Price
		e.metas[t.Symbol] = meta
	}
	e.lastTick = t.TS
}

// SeedPoint 回填历史点位（可选预热窗口，避免早期指标为空）。
func (e *Engine) SeedPoint(symbol string, p model.Point) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.series[symbol]
	if s == nil {
		s = NewSeries()
		e.series[symbol] = s
	}
	s.Add(p)
	// 乱序兜底：回填点位时间早于已有实时点位时保持序列有序。
	if n := len(s.points); n >= 2 && s.points[n-2].TS.After(p.TS) {
		sort.Slice(s.points, func(i, j int) bool { return s.points[i].TS.Before(s.points[j].TS) })
	}
}

// OnBook 仅更新最新买卖一（不写入价格序列）。
func (e *Engine) OnBook(symbol string, bid, ask float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if bid <= 0 || ask <= 0 || bid > ask {
		return // 交叉/残缺盘口丢弃，保留上次有效值
	}
	// 合理性守卫：与最新成交价偏离超 25% 视为错位数据（解析或订阅异常），丢弃。
	if s := e.series[symbol]; s != nil {
		if last := s.Last(); last > 0 {
			if bid < last*0.75 || bid > last*1.25 || ask < last*0.75 || ask > last*1.25 {
				return
			}
		}
	}
	e.bids[symbol] = bid
	e.asks[symbol] = ask
}

// PointCount 当前窗口内的点位数量（回填判重用）。
func (e *Engine) PointCount(symbol string) int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.series[symbol]
	if s == nil {
		return 0
	}
	return len(s.points)
}

func (e *Engine) Price(symbol string) (float64, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.series[symbol]
	if s == nil || s.Last() <= 0 {
		return 0, false
	}
	return s.Last(), true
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
		return 0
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

func (e *Engine) Snapshot(symbol string, now time.Time, volWindowMin int, hasPos map[string]bool) (model.Snapshot, bool) {
	// 持读锁直至计算完成：序列点位由 OnTick 写端并发追加，锁外读取属数据竞态。
	e.mu.RLock()
	defer e.mu.RUnlock()
	meta, ok := e.metas[symbol]
	s := e.series[symbol]
	bid, ask := e.bids[symbol], e.asks[symbol]
	coolUntil := e.cooldownUntil[symbol]
	lastSig := e.lastSignal[symbol]
	if !ok || s == nil {
		return model.Snapshot{}, false
	}
	spread := 0.0
	mid := (bid + ask) / 2
	if mid > 0 && bid > 0 && ask > 0 {
		spread = (ask - bid) / mid * 100
	}
	cool := coolUntil.After(now)
	var remain int64
	if cool {
		remain = int64(coolUntil.Sub(now).Seconds())
	}
	return model.Snapshot{
		Symbol: symbol, Price: s.Last(),
		Change1mPct:    s.ChangePct(now, time.Minute),
		Change5mPct:    s.ChangePct(now, 5*time.Minute),
		Change15mPct:   s.ChangePct(now, 15*time.Minute),
		Change24hPct:   meta.PriceChange24h,
		Volume1m:       s.VolumeSince(now, time.Minute),
		VolumeRatio:    s.VolumeRatio(now, volWindowMin),
		SpreadPct:      spread,
		QuoteVolume24h: meta.QuoteVolume24h,
		VolatilityPct:  s.VolatilityPct(now, 15*time.Minute),
		InCooldown:     cool, CooldownRemain: remain,
		HasPosition: hasPos[symbol], SignalType: lastSig,
		TS: now,
	}, true
}

func (e *Engine) Snapshots(now time.Time, volWindowMin int, hasPos map[string]bool) []model.Snapshot {
	e.mu.RLock()
	syms := make([]string, 0, len(e.metas))
	for s := range e.metas {
		syms = append(syms, s)
	}
	e.mu.RUnlock()
	out := make([]model.Snapshot, 0, len(syms))
	for _, s := range syms {
		if snap, ok := e.Snapshot(s, now, volWindowMin, hasPos); ok {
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
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.series[symbol]
	if s == nil {
		return nil
	}
	return s.Candles1m(limit)
}
