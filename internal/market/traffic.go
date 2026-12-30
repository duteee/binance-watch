package market

import (
	"strings"
	"sync/atomic"
	"time"
)

// TrafficMeter 仅按固定来源累计行情 TCP 载荷，不保留地址、报文或账户信息。
// 进程内共享，独立于行情任务生命周期；无需界面轮询或常驻统计协程。
type TrafficMeter struct {
	since                time.Time
	sources              [trafficSourceCount]trafficCounters
	book, history, other atomic.Int64
}

func NewTrafficMeter() *TrafficMeter {
	return &TrafficMeter{since: time.Now()}
}

type trafficSource int

const (
	trafficBook trafficSource = iota
	trafficMini
	trafficTicker
	trafficTrade
	trafficMark
	trafficStrategy
	trafficOptionTrade
	trafficOther
	trafficREST
	trafficSourceCount
)

var trafficNames = [trafficSourceCount]string{
	trafficBook: "bookTicker", trafficMini: "miniTicker", trafficTicker: "ticker",
	trafficTrade: "aggTrade", trafficMark: "markPrice", trafficStrategy: "strategy",
	trafficOptionTrade: "optionTrade", trafficOther: "wsOther", trafficREST: "rest",
}

type TrafficStats struct {
	RxBps       int64 `json:"rxBps"`
	TxBps       int64 `json:"txBps"`
	RxMinute    int64 `json:"rxMinute"`
	TxMinute    int64 `json:"txMinute"`
	RxHour      int64 `json:"rxHour"`
	TxHour      int64 `json:"txHour"`
	RxToday     int64 `json:"rxToday"`
	TxToday     int64 `json:"txToday"`
	Connections int64 `json:"connections"`
}

type TrafficBySource struct {
	Source string `json:"source"`
	TrafficStats
}

type RESTRequests struct {
	Book    int64 `json:"book"`
	History int64 `json:"history"`
	Other   int64 `json:"other"`
}

type TrafficSnapshot struct {
	TrafficStats
	Since        int64             `json:"since"`
	Sources      []TrafficBySource `json:"sources"`
	RESTRequests RESTRequests      `json:"restRequests"`
}

// REST 连接池允许复用和多路复用，同一条 TCP 连接的字节不能按首个请求归类。
// 明细只计通过权重门槛、实际交给客户端的请求次数。
func (m *TrafficMeter) observeREST(path string) {
	if m == nil {
		return
	}
	switch {
	case strings.HasSuffix(path, "/ticker/bookTicker"):
		m.book.Add(1)
	case strings.HasSuffix(path, "/klines"), strings.HasSuffix(path, "/trades"):
		m.history.Add(1)
	default:
		m.other.Add(1)
	}
}

type trafficBucket struct {
	from, until int64 // 本秒或本地自然日 [from, until)，创建后不变
	rx, tx      atomic.Int64
}

type trafficCounters struct {
	connections atomic.Int64
	day         atomic.Pointer[trafficBucket]
	seconds     [3600]atomic.Pointer[trafficBucket]
}

// 仅跨秒、跨日时替换桶，不在读写路径上等待界面统计或持有交易锁。
// CAS 失败后重读，避免相邻时刻同时写入的连接将较新的桶替换为旧桶。
func trafficBucketAt(slot *atomic.Pointer[trafficBucket], now time.Time, daily bool) *trafficBucket {
	t := now.Unix()
	for {
		b := slot.Load()
		if b != nil && b.until > t {
			if t < b.from {
				return nil // 跨日并发到达的旧样本不能计入新的一天。
			}
			return b
		}
		next := &trafficBucket{from: t, until: t + 1}
		if daily {
			y, m, d := now.Date()
			next.from = time.Date(y, m, d, 0, 0, 0, 0, now.Location()).Unix()
			next.until = time.Date(y, m, d+1, 0, 0, 0, 0, now.Location()).Unix()
		}
		if slot.CompareAndSwap(b, next) {
			return next
		}
	}
}

func (s *trafficCounters) record(now time.Time, rx, tx int64) {
	trafficBucketAt(&s.seconds[now.Unix()%3600], now, false).add(rx, tx)
	trafficBucketAt(&s.day, now, true).add(rx, tx)
}

func (b *trafficBucket) add(rx, tx int64) {
	if b == nil {
		return
	}
	if rx > 0 {
		b.rx.Add(rx)
	}
	if tx > 0 {
		b.tx.Add(tx)
	}
}

func (s *trafficCounters) stats(now, rateWindow int64) TrafficStats {
	out := TrafficStats{Connections: s.connections.Load()}
	if day := s.day.Load(); day != nil && day.from <= now && day.until > now {
		out.RxToday, out.TxToday = day.rx.Load(), day.tx.Load()
	}
	for i := range s.seconds {
		b := s.seconds[i].Load()
		if b == nil {
			continue
		}
		age := now - b.from
		if age < 0 || age >= 3600 {
			continue
		}
		rx, tx := b.rx.Load(), b.tx.Load()
		out.RxHour += rx
		out.TxHour += tx
		if age < 60 {
			out.RxMinute += rx
			out.TxMinute += tx
		}
		// 使用最近 5 个已结束的秒，避免界面轮询恰逢整秒时速度骤降。
		if age > 0 && age <= rateWindow {
			out.RxBps += rx
			out.TxBps += tx
		}
	}
	out.RxBps /= rateWindow
	out.TxBps /= rateWindow
	return out
}

func (m *TrafficMeter) Snapshot() TrafficSnapshot {
	return m.snapshotAt(time.Now())
}

func (m *TrafficMeter) snapshotAt(now time.Time) TrafficSnapshot {
	out := TrafficSnapshot{Sources: []TrafficBySource{}}
	if m == nil {
		return out
	}
	out.Since = m.since.UnixMilli()
	out.RESTRequests = RESTRequests{Book: m.book.Load(), History: m.history.Load(), Other: m.other.Load()}
	rateWindow := max(1, min(5, now.Unix()-m.since.Unix()))
	for i, name := range trafficNames {
		item := m.sources[i].stats(now.Unix(), rateWindow)
		if item == (TrafficStats{}) {
			continue
		}
		out.Sources = append(out.Sources, TrafficBySource{Source: name, TrafficStats: item})
		out.Connections += item.Connections
		out.RxBps += item.RxBps
		out.TxBps += item.TxBps
		out.RxMinute += item.RxMinute
		out.TxMinute += item.TxMinute
		out.RxHour += item.RxHour
		out.TxHour += item.TxHour
		out.RxToday += item.RxToday
		out.TxToday += item.TxToday
	}
	return out
}
