package market

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// EnableOptionRecovery 让新合约从创建起就等待首次回补。即使在两次
// WS 订阅轮询之间出池再入池，新序列也不会短暂暴露未经核对的量比。
func (e *Engine) EnableOptionRecovery() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.recoverOptions = true
	now := time.Now()
	for _, s := range e.series {
		s.mu.Lock()
		if s.options != nil && !s.options.managed {
			s.options.pause(now)
		}
		s.mu.Unlock()
	}
}

func (e *Engine) newOptionVolumesLocked(now time.Time) *optionVolumes {
	v := &optionVolumes{}
	if e.recoverOptions {
		v.pause(now)
	}
	return v
}

// online 只在逐笔流收到 ACK 后建立。调度与盘口、策略订阅及交易账户无关。
type optionRecoveryWorker struct {
	engine       *Engine
	mu           sync.Mutex
	online       map[string]bool
	blockedUntil time.Time
}

func (w *optionRecoveryWorker) state(symbol string, ready bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.online[symbol] && ready {
		return
	}
	if ready {
		w.online[symbol] = true
	} else {
		delete(w.online, symbol)
	}
	if s := w.engine.seriesOf(symbol); s != nil {
		s.mu.Lock()
		if s.options != nil && !s.radar.retired && (!ready || s.options.gap == nil) {
			s.options.pause(time.Now())
		}
		s.mu.Unlock()
	}
}

// 初次连接时只跳过从左边界连续覆盖的闭合分钟。末根 K 线
// 的时间不能证明中间没有缺失，近一分钟仍须核对逐笔。
func (v *optionVolumes) recoveryStart(now time.Time) time.Time {
	since := v.gap.since
	if cut := now.Add(-longWindowThreshold); since.Before(cut) {
		since = cut
	}
	if v.gap.afterID != 0 || !v.verified.IsZero() {
		return since
	}
	recent := now.Add(-time.Minute)
	for since.Before(recent) && since.Before(v.seedEnd) {
		minute := since.Truncate(time.Minute)
		b := &v.minutes[(minute.Unix()/60)%int64(len(v.minutes))]
		if b.start != minute.UnixMilli() || !b.seeded {
			break
		}
		since = minute.Add(time.Minute)
		if since.After(recent) {
			return recent
		}
	}
	return since
}

func (w *optionRecoveryWorker) next(now time.Time) optionJob {
	w.mu.Lock()
	defer w.mu.Unlock()
	var job optionJob
	if now.Before(w.blockedUntil) {
		return job
	}
	for symbol := range w.online {
		s := w.engine.seriesOf(symbol)
		if s == nil {
			continue
		}
		s.mu.RLock()
		if v := s.options; v != nil && v.gap != nil && !s.radar.retired {
			g := v.gap
			if !g.fetching && !g.next.After(now) && (job.gap == nil || g.next.Before(job.gap.next)) {
				job = optionJob{symbol: symbol, series: s, gap: g, start: now}
			}
		}
		s.mu.RUnlock()
	}
	if job.series != nil {
		s := job.series
		s.mu.Lock()
		if s.radar.retired || s.options.gap != job.gap {
			job = optionJob{}
		} else {
			// 选定合约后再读缺口起点，和迟到成交扩大核对范围互斥。
			job.since = s.options.recoveryStart(now)
			job.bridge = job.gap.bridge
			job.through = s.options.highID
			job.gap.fetching = true
		}
		s.mu.Unlock()
	}
	return job
}

// RunOptionVolume 复用原有行情源身份检查。所有网络等待均在账户、行情和
// 序列锁之外。两个后台工作协程共享节拍，每秒最多启动两次非核心回补。
func (f *BinanceFeed) RunOptionVolume(ctx context.Context, e *Engine, getSymbols func() []string, apply func(func())) {
	ctx, cancel := context.WithCancel(ctx)
	w := &optionRecoveryWorker{engine: e, online: make(map[string]bool)}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				var job optionJob
				apply(func() { job = w.next(time.Now()) })
				if job.gap == nil {
					continue
				}
				request, stop := context.WithTimeout(ctx, 10*time.Second)
				patch, err := f.fetchOptionPatch(request, job)
				stop()
				if ctx.Err() != nil {
					return
				}
				var limit *marketRateLimit
				if errors.As(err, &limit) {
					w.mu.Lock()
					if limit.until.After(w.blockedUntil) {
						w.blockedUntil = limit.until
					}
					w.mu.Unlock()
				}
				apply(func() {
					if problem := e.completeOptionJob(job, patch, err, time.Now()); problem != nil {
						slog.Warn("期权成交回补未完成，将重试", "symbol", job.symbol, "err", problem)
					}
				})
			}
		})
	}
	f.RunOptionTradeStream(ctx, getSymbols, func(t OptionTrade) {
		apply(func() { e.OnOptionTrade(t) })
	}, func(symbol string, ready bool) {
		apply(func() { w.state(symbol, ready) })
	})
	cancel()
	workers.Wait()
}
