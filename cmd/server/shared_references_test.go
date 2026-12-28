package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestConcurrentRunnersShareClosedReferences(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	source := mockReferences(func(symbol, tf string, limit int, endMS int64) ([]model.Candle, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return []model.Candle{referenceBar(60, 99)}, nil
	})
	feed, cancelFeed := context.WithCancel(t.Context())
	defer cancelFeed()
	s := newSharedReferences(feed, source)
	stopped, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := s.Klines(stopped, "BTCUSDT", "1m", 1, 119999); done <- err }()
	<-started
	stop()
	if err := <-done; err != context.Canceled {
		t.Fatal("stopping one runner was not independent", err)
	}
	close(release)
	for i := 0; i < 3; i++ {
		rows, err := s.Klines(t.Context(), "BTCUSDT", "1m", 1, 119999)
		if err != nil || len(rows) != 1 || rows[0].Close != 99 {
			t.Fatal(rows, err)
		}
		rows[0].Close = 0
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate feed requests", calls.Load())
	}
	cancelFeed()
	if _, err := s.Klines(t.Context(), "BTCUSDT", "1m", 1, 119999); err != context.Canceled {
		t.Fatal("used an old feed", err)
	}
}

func TestLateReferenceIsRetriedAndWorkBounded(t *testing.T) {
	var attempts, running, high atomic.Int64
	s := newSharedReferences(t.Context(), mockReferences(func(symbol, tf string, limit int, endMS int64) ([]model.Candle, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for peak := high.Load(); peak < n && !high.CompareAndSwap(peak, n); peak = high.Load() {
		}
		time.Sleep(2 * time.Millisecond)
		end := (endMS+1)/1000 - 60
		if attempts.Add(1) == 1 {
			end -= 60
		}
		return []model.Candle{referenceBar(end, 1)}, nil
	}))
	for i := 0; i < 2; i++ {
		if _, err := s.Klines(t.Context(), "BTCUSDT", "1m", 1, 179999); err != nil {
			t.Fatal(err)
		}
	}
	if attempts.Load() != 2 {
		t.Fatal("lagging boundary response suppressed retry")
	}
	results := make(chan error, 32)
	for i := range 32 {
		go func() { _, err := s.Klines(t.Context(), "ETHUSDT", "1m", 1, int64(239999+60000*i)); results <- err }()
	}
	for range 32 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if high.Load() > 8 || attempts.Load() != 34 {
		t.Fatal(high.Load(), attempts.Load())
	}
}
