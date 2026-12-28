package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

const exampleJobID = "abcdef1234567890abcdef1234567890"

func jobRequest(t *testing.T, portfolio bool) *http.Request {
	t.Helper()
	req := backtestRequest{Strategy: historyStrategy("close > 0"), Symbol: "ETHUSDT",
		StartTime: historyMonday, EndTime: historyMonday + 600}
	if portfolio {
		req.Portfolio = &strategyx.PortfolioOptions{Symbols: []string{"ETHUSDT", "SOLUSDT"}}
		req.Symbol = ""
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := commandRequest(t.Context(), "/api/backtests", string(data))
	r.Header.Set("X-Backtest-Id", exampleJobID)
	return r
}

func TestBacktestResultSurvivesClientExit(t *testing.T) {
	for _, portfolio := range []bool{false, true} {
		t.Run(fmt.Sprint("portfolio=", portfolio), func(t *testing.T) {
			s, _, _ := newTestServer(t)
			ctx, done := context.WithTimeout(t.Context(), 5*time.Second)
			defer done()
			reached, finished := make(chan struct{}), make(chan struct{})
			var once sync.Once
			var request context.Context
			feed := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
				{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 101, 102, 103, 104),
				{Symbol: "SOLUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 101, 102, 103, 104),
			}}
			feed.hook = func(strategyx.SeriesKey) error {
				once.Do(func() { close(reached) })
				select {
				case <-request.Done():
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			s.SetKlinesFetcher(feed)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request = r.Context()
				defer close(finished)
				s.Echo().ServeHTTP(w, r)
			}))
			defer server.Close()
			r := jobRequest(t, portfolio)
			clientCtx, drop := context.WithCancel(ctx)
			defer drop()
			post, err := http.NewRequestWithContext(clientCtx, "POST", server.URL+"/api/backtests", r.Body)
			if err != nil {
				t.Fatal(err)
			}
			post.Header = r.Header
			post.ContentLength = r.ContentLength
			clientDone := make(chan struct{})
			go func() {
				defer close(clientDone)
				resp, err := server.Client().Do(post)
				if err == nil {
					resp.Body.Close()
				}
			}()
			select {
			case <-reached:
			case <-ctx.Done():
				t.Fatal("job not running")
			}
			drop()
			<-clientDone
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("worker did not finish after disconnect")
			}
			get := func(path string) []byte {
				w := httptest.NewRecorder()
				s.Echo().ServeHTTP(w, httptest.NewRequest("GET", "/api/backtests/jobs"+path, nil))
				if w.Code != 200 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				return w.Body.Bytes()
			}
			list := get("")
			if !bytes.Contains(list, []byte(`"state":"completed"`)) || bytes.Contains(list, []byte("entryRules")) {
				t.Fatalf("list=%s", list)
			}
			if !bytes.Contains(get("/"+exampleJobID), []byte(`"bars":3`)) {
				t.Fatal("missing result")
			}
			w := httptest.NewRecorder()
			s.Echo().ServeHTTP(w, jobRequest(t, portfolio))
			if w.Code != 409 {
				t.Fatal("duplicate request executed")
			}
		})
	}
}

func TestBacktestCancelAndBounds(t *testing.T) {
	s, _, _ := newTestServer(t)
	b := &s.backtests
	ctx, job, err := b.start(t.Context(), backtestInfo{ID: exampleJobID})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, job2, err := b.start(t.Context(), backtestInfo{ID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.start(t.Context(), backtestInfo{ID: "extra"}); err == nil {
		t.Fatal("concurrency unbounded")
	}
	w := httptest.NewRecorder()
	s.Echo().ServeHTTP(w, commandRequest(t.Context(), "/api/backtests/jobs/"+exampleJobID+"/cancel", ""))
	if w.Code != 202 || ctx.Err() == nil || ctx2.Err() != nil {
		t.Fatal("wrong task cancelled")
	}
	b.finish(ctx, job, []byte("{}"), "")
	if job.info.State != "cancelled" || job.result != nil {
		t.Fatal("published cancelled result")
	}
	for i := 0; i < maxRecentBacktests+4; i++ {
		c, j, e := b.start(t.Context(), backtestInfo{ID: fmt.Sprint(i)})
		if e != nil {
			t.Fatal(e)
		}
		b.finish(c, j, nil, "failed")
	}
	b.finish(ctx2, job2, []byte("{}"), "")
	if len(b.recent) != maxRecentBacktests || b.recent[0] != job2 {
		t.Fatal("incorrect retention")
	}
	r := jobRequest(t, false)
	r.Header.Set("X-Backtest-Id", strings.Repeat("X", 32))
	w = httptest.NewRecorder()
	s.SetKlinesFetcher(&historyFeed{})
	s.Echo().ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal("missing job ID validation")
	}
}
