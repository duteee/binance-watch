package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestReplayExecutionSingleAPI(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.SetKlinesFetcher(&historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "BTCUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 100, 100, 110),
	}})
	req := backtestRequest{Strategy: historyStrategy("idx==0"), Symbol: "BTCUSDT", StartTime: historyMonday, EndTime: historyMonday + 600, Capital: 1000, FeeRate: -1,
		Execution: &strategyx.ReplayExecution{Margin: &strategyx.ReplayMargin{Leverage: 5, MaintenancePct: 1}, Funding: []strategyx.FundingSettlement{
			{Symbol: "BTCUSDT", TimeMS: (historyMonday + 301) * 1000, MarkPrice: 100, RatePct: 1},
		}},
	}
	r := historyResult(t, s, req)
	if r.TotalFunding != -10 || r.FinalEquity != 1090 || len(r.Trades) != 1 || r.Trades[0].Funding != -10 {
		t.Fatalf("missing execution settings %+v", r)
	}
	req.Execution.Funding[0].Symbol = "OTHER"
	historyHTTP(t, s, t.Context(), req, 400)
}

func TestSharedPortfolioAPI(t *testing.T) {
	s, _, _ := newTestServer(t)
	k := strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "5m"}
	peer := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "5m"}
	f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		k:    historyCandles(historyMonday, 300, 100, 100, 110),
		peer: historyCandles(historyMonday-300, 300, 102, 103, 104, 105),
	}}
	s.SetKlinesFetcher(f)
	a, b := historyStrategy("idx==0"), historyStrategy("peerPrice>100")
	a.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}}
	b.Scope = a.Scope
	b.ID = "second"
	b.Sources = map[string]strategyx.MarketSource{"peerPrice": {Symbol: "ETHUSDT", Timeframe: "5m", Expr: "close"}}
	b.EntryRules[0].Priority = 10
	req := map[string]any{
		"startTime": historyMonday, "endTime": historyMonday + 600, "strategy": a, "additionalStrategies": []*strategyx.Strategy{b},
		"portfolio": map[string]any{"allocation": "strategy"}, "feeRate": -1, "capital": 1000,
		"execution": map[string]any{"participationPct": 50},
	}
	post := func(status int) []byte {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		q := httptest.NewRequest(http.MethodPost, "/api/backtests", bytes.NewReader(body))
		q.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, q)
		if rec.Code != status {
			t.Fatalf("got %d, want %d: %s", rec.Code, status, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var r strategyx.PortfolioResult
	if err := json.Unmarshal(post(200), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.StrategyIDs) != 2 || len(r.Allocations) < 2 || r.Allocations[0].StrategyID != b.ID || r.Allocations[0].Allocated != 50 || r.PartialFills != 1 || r.FinalEquity != 1005 || len(f.calls[peer]) != 1 || len(f.calls[k]) != 1 {
		t.Fatalf("missing scope union/priority/unique histories: %+v; %+v", r, f.calls)
	}
	b.ID = a.ID
	post(400)
	b.ID = "second"
	b.Timeframe = "1m"
	post(400)
	b.Timeframe = a.Timeframe
	req["execution"] = map[string]any{"funding": []any{map[string]any{"symbol": "BTCUSDT", "timeMs": (historyMonday + 303) * 1000, "markPrice": 110}}}
	post(400)
	req["execution"] = map[string]any{"ParticipationPct": 50}
	post(400)
	delete(req, "execution")
	delete(req, "portfolio")
	req["symbol"] = "BTCUSDT"
	post(400)
}
