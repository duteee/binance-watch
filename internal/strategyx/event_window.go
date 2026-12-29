package strategyx

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
)

// 最近 1 小时即使每毫秒都有成交，也保留每毫秒的末价、极值与累计量。
// 只有超过这部分容量的历史才进入归档。每两个连续归档区间的跨度
// 严格大于一个步长，24 小时内最多增加约 2*archiveSpans 个点。
const maxEventPoints = 3600001
const eventBlockSize = 512
const archiveSpans = 172800

func archiveStep(ms int64) int64 {
	return max(1, (ms-(maxEventPoints-1)+archiveSpans-1)/archiveSpans)
}

type windowPlan struct {
	bars             int // 本触发周期所需的已收盘 K 线数量，含预热。
	ms               int64
	volume, extremes bool
	tradeValue       bool // eventValue on trade requires a real volume, without allocating a rolling window.
}

func (p windowPlan) merge(other windowPlan) windowPlan {
	return windowPlan{
		bars: max(p.bars, other.bars), ms: max(p.ms, other.ms),
		volume: p.volume || other.volume, extremes: p.extremes || other.extremes,
		tradeValue: p.tradeValue || other.tradeValue,
	}
}

type priceRange struct{ low, high float64 }

func (r *priceRange) include(low, high float64) {
	if r.low == 0 || low < r.low {
		r.low = low
	}
	r.high = max(r.high, high)
}

type eventPoint struct {
	ms    int64
	price float64
}

type eventBlock struct {
	// 分列存储，时间只需低 32 位。每个精确样本节约的 4 字节已覆盖
	// 最坏情况下的归档空间，按需分配的成交量和极值列不变。
	times   [eventBlockSize]uint32
	prices  [eventBlockSize]float64
	volumes *[eventBlockSize]uint64
	ranges  *[eventBlockSize]priceRange
	bounds  priceRange
}

type eventPages struct {
	blocks       []*eventBlock
	spare        *eventBlock
	first, last  int64
	offset, size int
}

type eventWindow struct {
	eventPages
	archive     eventPages
	warning     string
	volumeScale uint64
	volumeSince int64
}

func (w *eventPages) slot(i int) (*eventBlock, int) {
	i += w.offset
	return w.blocks[i/eventBlockSize], i % eventBlockSize
}

func (w *eventPages) point(i int) eventPoint {
	b, j := w.slot(i)
	// 除窗口左侧唯一的基准外，所有点都在最近 24h 内。以末点为参照，
	// 无符号差在跨过 2^32 毫秒时也成立。基准即使相隔数月也单独保留。
	ms := w.first
	if i != 0 {
		ms = w.last - int64(uint32(w.last)-b.times[j])
	}
	return eventPoint{ms, b.prices[j]}
}

func (w *eventPages) volume(i int) uint64 {
	b, j := w.slot(i)
	return b.volumes[j]
}

// Use the same shortest decimal representation as the price calculation.
// A binary prefix sum can turn (0.2 / 0.1) into a value below 2 depending
// on unrelated trades that have already expired.
func decimalVolume(v float64) (units, scale uint64) {
	var buf [48]byte
	scale = 1
	fraction := false
	for _, c := range strconv.AppendFloat(buf[:0], v, 'f', -1, 64) {
		if c == '.' {
			fraction = true
			continue
		}
		digit := uint64(c - '0')
		if c < '0' || c > '9' || units > (math.MaxUint64-digit)/10 || fraction && scale > math.MaxUint64/10 {
			return 0, 0
		}
		units = units*10 + digit
		if fraction {
			scale *= 10
		}
	}
	return units, scale
}

// Prefixes wrap modulo 2^64. Only their differences over the retained
// window must fit. Increasing precision rescales the retained pages once
// per additional decimal place. Overflow invalidates volume alone.
func (w *eventWindow) nextVolume(in MarketEvent) uint64 {
	// The first point can only serve as an excluded left boundary.
	if w.size == 0 || in.TimeMS == w.volumeSince {
		w.volumeSince, w.volumeScale = in.TimeMS, 1
		return 0
	}
	units, scale := decimalVolume(in.Volume)
	last := w.volume(w.size - 1)
	first := uint64(0)
	oldest := &w.eventPages
	if w.archive.size > 0 {
		oldest = &w.archive
	}
	if oldest.first >= w.volumeSince {
		first = oldest.volume(0)
	}
	if scale != 0 {
		target := max(scale, w.volumeScale)
		mul, factor := target/scale, target/w.volumeScale
		if units <= math.MaxUint64/mul && last-first <= (math.MaxUint64-units*mul)/factor {
			if factor > 1 {
				for _, pages := range []*eventPages{&w.archive, &w.eventPages} {
					for i := 0; i < pages.size; i++ {
						b, j := pages.slot(i)
						b.volumes[j] *= factor
					}
				}
				w.volumeScale = target
			}
			return last*factor + units*mul
		}
	}
	w.volumeSince, w.volumeScale = in.TimeMS, 1
	return 0
}

func ratioOfVolumes(current, prior uint64, count int) float64 {
	if prior <= 1<<53 && current <= (1<<53)/uint64(count) {
		return float64(current) * float64(count) / float64(prior)
	}
	num := new(big.Int).SetUint64(current)
	num.Mul(num, big.NewInt(int64(count)))
	ratio, _ := new(big.Rat).SetFrac(num, new(big.Int).SetUint64(prior)).Float64()
	return ratio
}

// 整页回收，滚动不移动历史样本。每次最多持有一个空闲页。
func (w *eventPages) drop() {
	w.first = w.point(1).ms
	w.size--
	w.offset++
	if w.offset == eventBlockSize {
		w.spare = w.blocks[0]
		w.blocks[0] = nil
		w.blocks = w.blocks[1:]
		w.offset = 0
	}
}

func (w *eventPages) trim(left int64) {
	for w.size > 1 && w.point(1).ms <= left {
		w.drop()
	}
}

func (w *eventPages) appendPoint(p eventPoint, volume uint64, bounds priceRange, plan windowPlan, merge bool) {
	if !merge {
		if (w.size+w.offset)%eventBlockSize == 0 {
			b := w.spare
			w.spare = nil
			if b == nil {
				b = &eventBlock{}
				if plan.volume {
					b.volumes = new([eventBlockSize]uint64)
				}
				if plan.extremes {
					b.ranges = new([eventBlockSize]priceRange)
				}
			}
			b.bounds = priceRange{}
			w.blocks = append(w.blocks, b)
		}
		w.size++
	}
	b, j := w.slot(w.size - 1)
	w.last = p.ms
	if w.size == 1 {
		w.first = p.ms
	}
	b.times[j], b.prices[j] = uint32(p.ms), p.price
	if plan.volume {
		b.volumes[j] = volume
	}
	if plan.extremes {
		if !merge {
			b.ranges[j] = priceRange{}
		}
		b.ranges[j].include(bounds.low, bounds.high)
		b.bounds.include(bounds.low, bounds.high)
	}
}

func (w *eventWindow) archiveFirst(plan windowPlan) {
	p, a := w.point(0), &w.archive
	step := archiveStep(plan.ms)
	// 永远不覆盖最早基准。只有上一个保留点到新末点的距离不超过
	// 步长时才能合并，避免稀疏行情让边界退回很久以前。
	merge := a.size >= 2 && p.ms-a.point(a.size-2).ms <= step
	if merge && w.warning == "" {
		w.warning = fmt.Sprintf("高频历史已归档，超过 %d 个毫秒样本的旧边界向过去对齐最多 %d 毫秒，量比和极值按对齐区间计算", maxEventPoints, step-1)
	}
	var volume uint64
	var bounds priceRange
	if plan.volume {
		volume = w.volume(0)
	}
	if plan.extremes {
		b, j := w.slot(0)
		bounds = b.ranges[j]
	}
	a.appendPoint(p, volume, bounds, plan, merge)
	w.drop()
}

func (w *eventWindow) push(in MarketEvent, plan windowPlan) {
	left := in.TimeMS - plan.ms
	if w.archive.size > 0 {
		if w.first <= left {
			w.archive, w.warning = eventPages{}, ""
		} else {
			w.archive.trim(left)
		}
	}
	w.trim(left)
	same := w.size > 0 && w.last == in.TimeMS
	var volume uint64
	if plan.volume {
		volume = w.nextVolume(in)
	}
	if !same && w.size == maxEventPoints {
		w.archiveFirst(plan)
	}
	w.appendPoint(eventPoint{in.TimeMS, in.Price}, volume, priceRange{in.Price, in.Price}, plan, same)
}

func (w *eventPages) atOrBefore(ms int64) int {
	return sort.Search(w.size, func(i int) bool { return w.point(i).ms > ms }) - 1
}

func (w *eventWindow) boundary(ms int64) (*eventPages, int) {
	pages := &w.eventPages
	if ms < w.first {
		pages = &w.archive
	}
	return pages, pages.atOrBefore(ms)
}

func (w *eventWindow) read(name string, duration int64, count int) (any, error) {
	if w.size == 0 {
		return nil, fmt.Errorf("%s 缺少事件历史", name)
	}
	now := w.point(w.size - 1)
	pages, base := w.boundary(now.ms - duration*int64(count+1))
	if base < 0 {
		return nil, fmt.Errorf("%s 缺少完整事件窗口，尚未预热", name)
	}
	switch name {
	case "changePct":
		start := pages.point(base)
		return formulaNumber(eventChangePct(now.price, start.price))
	case "volumeRatio":
		if pages.point(base).ms < w.volumeSince || count <= 0 {
			return nil, fmt.Errorf("量比超出可精确累计的范围，需重新预热")
		}
		prior := pages.volume(base)
		middle, index := w.boundary(now.ms - duration)
		cut := middle.volume(index)
		if cut == prior {
			return nil, fmt.Errorf("量比缺少有效基准成交量")
		}
		return formulaNumber(ratioOfVolumes(w.volume(w.size-1)-cut, cut-prior, count))
	}
	var bounds priceRange
	pages.includeFrom(base+1, &bounds)
	if pages == &w.archive {
		w.includeFrom(0, &bounds)
	}
	if name == "lowest" {
		return bounds.low, nil
	}
	return bounds.high, nil
}

// 极值统计 (start,now]，整块使用摘要，只有两端需要逐笔读取。
func (w *eventPages) includeFrom(i int, bounds *priceRange) {
	for i < w.size {
		b, j := w.slot(i)
		if j == 0 && i+eventBlockSize <= w.size {
			bounds.include(b.bounds.low, b.bounds.high)
			i += eventBlockSize
		} else {
			p := b.ranges[j]
			bounds.include(p.low, p.high)
			i++
		}
	}
}

// 二进制价格在十进制阈值附近可能相差几个 ULP。仅在误差带内用报价的
// 最短十进制表示重算百分数，不直接抬高报价或放宽整个公式的比较条件。
func eventChangePct(price, base float64) float64 {
	if price == base {
		return 0
	}
	pct := (price - base) * 100 / base
	epsilon := math.Ldexp(max(100, math.Abs(pct)), -50)
	if !formulaFinite(pct) || math.Abs(pct-math.Round(pct*1e8)/1e8) > epsilon {
		return pct
	}
	a, _ := new(big.Rat).SetString(strconv.FormatFloat(price, 'g', -1, 64))
	b, _ := new(big.Rat).SetString(strconv.FormatFloat(base, 'g', -1, 64))
	corrected, _ := a.Sub(a, b).Mul(a, big.NewRat(100, 1)).Quo(a, b).Float64()
	return corrected
}
