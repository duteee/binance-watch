package market

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func newRecoveryTest() (*Engine, *optionRecoveryWorker, *atomic.Int32) {
	e := NewEngine()
	e.EnableOptionRecovery()
	sc := config.NormalizeScanner(config.ScannerConfig{AlertVolumeRatio: 4})
	sc.Radar.VolumeBaselineMin, sc.Radar.VolumeMinRisePct, sc.Radar.VolumeCooldownSec = 10, 1, 0
	var count atomic.Int32
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: optionHistorySymbol}}, "options", sc, func(ev model.RadarEvent) {
		for _, hit := range ev.Hits {
			if hit.Rule == "volume" {
				count.Add(1)
			}
		}
	})
	base := time.Now().Truncate(time.Minute)
	e.SeedPoint(optionHistorySymbol, model.Point{TS: base.Add(-11 * time.Minute), Price: 100})
	e.SeedPoint(optionHistorySymbol, model.Point{TS: base.Add(-3 * time.Minute), Price: 100, Vol: 2})
	w := &optionRecoveryWorker{engine: e, online: map[string]bool{}}
	w.state(optionHistorySymbol, true)
	return e, w, &count
}

func recoveryTrade(id int64, at time.Time, qty float64) OptionTrade {
	return OptionTrade{Symbol: optionHistorySymbol, ID: id, TS: at, Qty: qty, Price: 99}
}

// 让盘口和逐笔共用测试时钟，无需实际等待分钟边界或重连。
func recoveryBook(e *Engine, at time.Time) {
	s := e.seriesOf(optionHistorySymbol)
	s.mu.Lock()
	quote := radarQuote{seq: s.radar.quoteSeq + 1, bid: 104, ask: 106}
	event := s.updateRadarLocked(e.radar.rules, e.metas[optionHistorySymbol], at, quote, true)
	s.mu.Unlock()
	e.radar.emit(event)
}

func TestOptionRecoverySeedHole(t *testing.T) {
	e, w, _ := newRecoveryTest()
	base := time.Now().Truncate(time.Minute).Add(time.Minute)
	missing := base.Add(-7 * time.Minute)
	for start := base.Add(-longWindowThreshold); start.Before(base); start = start.Add(time.Minute) {
		if start != missing {
			e.SeedPoint(optionHistorySymbol, model.Point{TS: start.Add(time.Minute), Price: 100})
		}
	}
	job := w.next(base.Add(10 * time.Second))
	if job.since != missing {
		t.Fatalf("missing minute %v skipped, checking from %v", missing, job.since)
	}
}

func TestOptionRecoveryDelayedLastTrade(t *testing.T) {
	e, w, count := newRecoveryTest()
	now := time.Now()
	first := recoveryTrade(1, now.Add(-time.Minute), .5)
	if err := e.completeOptionJob(w.next(now), optionPatch{trades: []OptionTrade{first}}, nil, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	recoveryBook(e, now)
	late := recoveryTrade(2, now.Add(-20*time.Second), 4)
	e.onOptionTrade(late, now)
	job := w.next(now)
	if job.gap == nil || count.Load() != 0 {
		t.Fatal("rejected final trade did not schedule a check")
	}
	if err := e.completeOptionJob(job, optionPatch{trades: []OptionTrade{first}}, nil, now); err == nil {
		t.Fatal("lagging REST page closed the gap before the delayed trade")
	}
	now = now.Add(2 * time.Second)
	job = w.next(now)
	if err := e.completeOptionJob(job, optionPatch{trades: []OptionTrade{first, late}}, nil, now); err != nil {
		t.Fatal(err)
	}
	e.onOptionTrade(late, now)
	s, _ := e.Snapshot(optionHistorySymbol, now, 10, nil, 0, nil)
	if s.OptionVolumeStatus != "" || s.Volume1m != 4 || !s.VolumeAlert || count.Load() != 0 {
		t.Fatalf("delayed trade was lost or replayed: %+v, events %d", s, count.Load())
	}
}

func TestOptionRecoveryDelayedTradeExtendsPendingRequest(t *testing.T) {
	e, w, _ := newRecoveryTest()
	now := time.Now()
	first := recoveryTrade(1, now.Add(-2*time.Minute), 1)
	if err := e.completeOptionJob(w.next(now), optionPatch{trades: []OptionTrade{first}}, nil, now); err != nil {
		t.Fatal(err)
	}
	w.state(optionHistorySymbol, false)
	w.state(optionHistorySymbol, true)
	now = now.Add(time.Second)
	job := w.next(now)
	late := recoveryTrade(2, now.Add(-40*time.Second), 2)
	e.onOptionTrade(late, now)
	// 旧请求的页首早于原核对范围，却没有覆盖刚发现的迟到成交。
	next := recoveryTrade(3, now.Add(-30*time.Second), 4)
	if !next.TS.Before(job.since) {
		t.Fatal("invalid setup: REST would detect the missing trade")
	}
	if err := e.completeOptionJob(job, optionPatch{trades: []OptionTrade{next}}, nil, now); err != nil {
		t.Fatal(err)
	}
	retry := w.next(now)
	if retry.gap == nil || retry.since.After(late.TS) || job.series.options.highID != 1 {
		t.Fatal("response for the shorter range cleared the extended gap")
	}
	if err := e.completeOptionJob(retry, optionPatch{trades: []OptionTrade{late, next}}, nil, now); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Snapshot(optionHistorySymbol, now, 10, nil, 0, nil); s.OptionVolumeStatus != "" || s.Volume1m != 6 {
		t.Fatalf("older trade missing after retry: %+v", s)
	}
}

func TestOptionRecoveryLongDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bridge   bool
		expected int32
	}{{"empty minute", false, 2}, {"continuous", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			e, w, count := newRecoveryTest()
			start := time.Now()
			if err := e.completeOptionJob(w.next(start), optionPatch{}, nil, start); err != nil {
				t.Fatal(err)
			}
			recoveryBook(e, start)
			first := recoveryTrade(1, start, 2)
			e.onOptionTrade(first, start)
			w.state(optionHistorySymbol, false)
			w.state(optionHistorySymbol, true)
			now := start.Add(90 * time.Second)
			recoveryBook(e, now)
			page := []OptionTrade{first}
			if tc.bridge {
				page = append(page, recoveryTrade(2, start.Add(45*time.Second), 5))
			}
			e.onOptionTrade(recoveryTrade(int64(len(page)+1), now, 8), now)
			if err := e.completeOptionJob(w.next(now), optionPatch{trades: page}, nil, now); err != nil {
				t.Fatal(err)
			}
			recoveryBook(e, now)
			if count.Load() != tc.expected {
				t.Fatalf("recorded %d alerts, want %d", count.Load(), tc.expected)
			}
		})
	}
}

func TestOptionRecoveryLiveTradeExpiredBeforeHistory(t *testing.T) {
	e, w, count := newRecoveryTest()
	start := time.Now()
	live := recoveryTrade(1, start, .5)
	e.onOptionTrade(live, start)
	now := start.Add(90 * time.Second)
	recoveryBook(e, now)
	rows := []OptionTrade{live, recoveryTrade(2, now.Add(-time.Second), 4)}
	if err := e.completeOptionJob(w.next(now), optionPatch{trades: rows}, nil, now); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Snapshot(optionHistorySymbol, now, 10, nil, 0, nil); !s.VolumeAlert || count.Load() != 0 {
		t.Fatalf("only historical quantity remains in the window: active=%t events=%d", s.VolumeAlert, count.Load())
	}
}

func TestOptionRecoveryClockSkewDoesNotRearm(t *testing.T) {
	e, w, count := newRecoveryTest()
	now := time.Now().Truncate(time.Minute).Add(59*time.Second + 500*time.Millisecond)
	now = now.Add(time.Minute)
	if err := e.completeOptionJob(w.next(now), optionPatch{}, nil, now); err != nil {
		t.Fatal(err)
	}
	recoveryBook(e, now)
	e.onOptionTrade(recoveryTrade(1, now.Add(time.Second), 2), now)
	for _, delay := range []time.Duration{100 * time.Millisecond, 2 * time.Second} {
		at := now.Add(delay)
		recoveryBook(e, at)
		if s, _ := e.Snapshot(optionHistorySymbol, at, 10, nil, 0, nil); !s.VolumeAlert || s.Volume1m != 2 || count.Load() != 1 {
			t.Errorf("clock skew at %v: volume %v, active %t, events %d", delay, s.Volume1m, s.VolumeAlert, count.Load())
		}
	}
}

func TestOptionRecoveryJoinsConcurrentTradesOnce(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, count := newRecoveryTest()
	initial := w.next(time.Now())
	if err := e.completeOptionJob(initial, optionPatch{}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.OnBook(sym, 104, 106)
	at := time.Now().Add(-time.Second)
	first, second, third := recoveryTrade(10, at, 2), recoveryTrade(11, at, 2), recoveryTrade(12, at, 1)
	e.OnOptionTrade(first)
	if count.Load() != 1 {
		t.Fatal("first live trade suppressed")
	}
	w.state(sym, false)
	e.InvalidateBook(sym)
	e.OnBook(sym, 104, 106)
	if s, _ := e.Snapshot(sym, time.Now(), 10, nil, 0, nil); s.OptionVolumeStatus != "syncing" ||
		s.VolumeAlert || s.VolumeRatio != 0 || !s.HasSpread || w.next(time.Now()).gap != nil {
		t.Fatalf("should wait for ACK and keep book: %+v", s)
	}
	w.state(sym, true)
	job := w.next(time.Now())
	e.OnOptionTrade(third)
	patch := optionPatch{trades: []OptionTrade{first, second, third}}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for _, tr := range patch.trades {
				e.OnOptionTrade(tr)
			}
			if err := e.completeOptionJob(job, patch, nil, time.Now()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// 独立的盘口连接可能比逐笔更晚重建，同一轮命中仍不能追发。
	e.InvalidateBook(sym)
	e.OnBook(sym, 104, 106)
	s, _ := e.Snapshot(sym, time.Now(), 10, nil, 0, nil)
	if s.OptionVolumeStatus != "" || !s.VolumeAlert || s.Volume1m != 5 ||
		math.Abs(s.VolumeRatio-50.0/7) > 1e-10 || count.Load() != 1 {
		t.Fatalf("replay double counted or re-alerted: %+v, events %d", s, count.Load())
	}
	e.OnBook(sym, 99, 101)
	e.OnBook(sym, 104, 106)
	if count.Load() != 2 {
		t.Fatal("a genuine second crossing should remain actionable")
	}
}

func TestOptionRecoveryIndependentBaselineWindows(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, _ := newRecoveryTest()
	job := w.next(time.Now())
	now := job.series.options.seedEnd.Add(3*time.Minute + 30*time.Second)
	if err := e.completeOptionJob(job, optionPatch{}, nil, now); err != nil {
		t.Fatal(err)
	}
	e.onOptionTrade(recoveryTrade(1, now, 2), now)
	// 原始基准为 10 分钟，只有总量的历史分钟落在行情列 4 分钟窗口的边界。
	s, _ := e.Snapshot(sym, now, 4, nil, 0, nil)
	if s.OptionVolumeStatus != "partial" || s.OptionRadarVolumeStatus != "" || s.VolumeRatio != 0 {
		t.Fatalf("table coverage incorrectly affected radar: %+v", s)
	}
	sc := config.NormalizeScanner(config.ScannerConfig{AlertVolumeRatio: 4})
	sc.Radar.VolumeBaselineMin = 4
	e.UpdateRadar(sc)
	s, _ = e.Snapshot(sym, now, 10, nil, 0, nil)
	if s.OptionVolumeStatus != "" || s.OptionRadarVolumeStatus != "partial" || s.VolumeRatio != 5 {
		t.Fatalf("radar coverage incorrectly affected table: %+v", s)
	}
}

func TestOptionRecoveryAfterRestOutageLongerThanCache(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, _ := newRecoveryTest()
	start := time.Now()
	next := start.Add(71 * time.Minute)
	e.onOptionTrade(recoveryTrade(5, start, 10), start)
	e.onOptionTrade(recoveryTrade(6, next, 2), next)
	job := w.next(next)
	if _, exists := job.series.options.seen[5]; exists || job.bridge.id != 5 || job.through != 6 {
		t.Fatal("expected evicted first trade from a continuous live sequence")
	}
	p := optionPatch{trades: []OptionTrade{recoveryTrade(7, next, 3)}}
	if err := e.completeOptionJob(job, p, nil, next); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Snapshot(sym, next, 10, nil, 0, nil); s.OptionVolumeStatus != "" || s.Volume1m != 5 {
		t.Fatalf("evicted trades should not block future recovery: %+v", s)
	}
}

func TestOptionRecoverySilentHistoryAndLiveSequenceHole(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, count := newRecoveryTest()
	at := time.Now().Add(-time.Second)
	first := recoveryTrade(1, at, 2)
	if err := e.completeOptionJob(w.next(time.Now()), optionPatch{trades: []OptionTrade{first}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.OnOptionTrade(first)
	e.OnBook(sym, 104, 106)
	if s, _ := e.Snapshot(sym, time.Now(), 10, nil, 0, nil); !s.VolumeAlert || count.Load() != 0 {
		t.Fatalf("historical page should restore the condition silently: %+v", s)
	}
	e.OnBook(sym, 99, 101)
	e.OnOptionTrade(recoveryTrade(3, at, 1))
	e.OnBook(sym, 104, 106)
	job := w.next(time.Now())
	if job.gap == nil || job.gap.afterID != 1 || count.Load() != 0 {
		t.Fatal("missing sequence was not held for recovery")
	}
	if err := e.completeOptionJob(job, optionPatch{trades: []OptionTrade{first}}, nil, time.Now()); err == nil {
		t.Fatal("lagging page did not reach trade 3")
	}
	if s, _ := e.Snapshot(sym, time.Now(), 10, nil, 0, nil); s.OptionVolumeStatus != "incomplete" || s.VolumeAlert || w.next(time.Now()).gap != nil {
		t.Fatalf("expected retry with backoff: %+v", s)
	}
	job = w.next(time.Now().Add(2 * time.Second))
	if err := e.completeOptionJob(job, optionPatch{trades: []OptionTrade{first, recoveryTrade(2, at, 1)}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Snapshot(sym, time.Now(), 10, nil, 0, nil); !s.VolumeAlert || s.Volume1m != 4 || count.Load() != 1 {
		t.Fatalf("joined trade 3 should trigger once: %+v", s)
	}
}

func TestOptionRecoveryIgnoresSupersededConnectionAndSeries(t *testing.T) {
	const sym = optionHistorySymbol
	e, w, _ := newRecoveryTest()
	old := w.next(time.Now())
	w.state(sym, false)
	w.state(sym, true)
	newer := w.next(time.Now())
	p := optionPatch{trades: []OptionTrade{recoveryTrade(5, time.Now(), 200)}}
	if err := e.completeOptionJob(old, p, nil, time.Now()); err != nil || newer.gap == old.gap ||
		newer.series.options.gap != newer.gap || newer.series.options.highID != 0 {
		t.Fatal("second disconnect failed to fence stale result")
	}
	e.SetUniverse(nil)
	e.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	if err := e.completeOptionJob(newer, p, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	current := w.next(time.Now())
	if current.series == nil || current.series == newer.series || current.series.options.highID != 0 {
		t.Fatal("replacement contract inherited a stale page or did not resync")
	}
	if err := e.completeOptionJob(current, optionPatch{}, errors.New("offline"), time.Now()); err == nil {
		t.Fatal("expected retry")
	}
	w.state(sym, false)
	w.state(sym, true)
	if next := w.next(time.Now()); next.gap == nil || next.gap.attempts != 0 {
		t.Fatal("new connection inherited failed request backoff")
	}
}

func TestOptionRecoveryRejectsConflictingPageAtomically(t *testing.T) {
	now := time.Now().Truncate(time.Minute).Add(30 * time.Second)
	old := now.Add(-2 * time.Minute)
	v := &optionVolumes{}
	v.add(recoveryTrade(7, old, 2))
	v.pause(now)
	job := optionJob{gap: v.gap, start: now}
	conflict := optionPatch{trades: []OptionTrade{recoveryTrade(7, old, 1)}}
	if err := v.merge(job, conflict); err == nil {
		t.Fatal("same ID with conflicting quantity accepted")
	}
	closed := old.Truncate(time.Minute).Unix()
	p := optionPatch{trades: []OptionTrade{recoveryTrade(8, old, 2)}, bars: []model.Candle{
		{TS: closed - 60, Vol: 7}, {TS: closed, Vol: 3},
	}}
	if err := v.merge(job, p); err == nil || v.highID != 7 || v.since(now, 10*time.Minute) != 2 || !v.verified.IsZero() {
		t.Fatal("a rejected page changed cached trades or earlier minutes")
	}
	p.bars[1].Vol = 5
	if err := v.merge(job, p); err != nil {
		t.Fatal(err)
	}
	v.gap = nil
	if v.status(now, 10) != "" || v.since(now, 10*time.Minute) != 12 ||
		v.status(now, 2) != "partial" || v.status(now.Add(-time.Minute), 10) != "partial" ||
		v.status(now.Add(60*time.Second), 2) != "" {
		t.Fatal("closed minutes must count once and only when wholly inside the window")
	}
}

func TestOptionRecoveryChecksTimesAtBothLiveBoundaries(t *testing.T) {
	now := time.Now()
	v := &optionVolumes{}
	v.add(recoveryTrade(100, now.Add(-2*time.Second), 2))
	v.pause(now)
	v.add(recoveryTrade(102, now, 2))
	job := optionJob{gap: v.gap, start: now}
	for _, offset := range []time.Duration{-3 * time.Second, time.Second} {
		p := optionPatch{trades: []OptionTrade{recoveryTrade(101, now.Add(offset), 4)}}
		if err := v.merge(job, p); err == nil || len(v.seen) != 2 || !v.verified.IsZero() {
			t.Fatalf("accepted timestamp outside WS neighbors at %v", offset)
		}
	}
	if err := v.merge(job, optionPatch{trades: []OptionTrade{recoveryTrade(101, now, 4)}}); err != nil {
		t.Fatalf("same millisecond as next trade should be valid: %v", err)
	}
}
