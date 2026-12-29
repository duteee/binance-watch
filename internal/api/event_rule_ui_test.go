package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type rollingTemplateBars []model.Candle

func TestDraftDoesNotSilentlyChangeTriggerOrParams(t *testing.T) {
	srv, _ := editorFixture(t)
	var aliases strategyx.Strategy
	for _, raw := range []string{
		`{"Params":{"threshold":null}}`, `{"position":{"ReverseOnOpposite":true}}`,
		`{"sources":{"params":{"Expr":"close"}}}`, `{"entryRules":[{"WhenExpr":"true"}]}`,
		`{"position":{"sizing":{"value":null}}}`, `{"position":{"sizing":null}}`, `{"position":null}`,
		`{"position":{"sizing":{"mode":null,"value":1}}}`,
	} {
		var inline *strategyx.Strategy
		if err := decodeStrategyDraft([]byte(raw), &inline); err == nil {
			t.Errorf("ambiguous strategy accepted: %s", raw)
		}
	}
	if err := decodeStrategyDraft([]byte(`{"sources":{"params":{"expr":"close"},"Trigger":{"expr":"close"}},"params":{"x":1,"X":2}}`), &aliases); err != nil {
		t.Fatalf("valid user-defined names rejected: %v", err)
	}
	for _, fields := range []string{
		`"triger":{"type":"trade"}`, `"Trigger":{"type":"trade"}`, `"trigger":null`,
		`"trigger":{"type":"trade"},"trigger":{"type":"barClose"}`,
		`"trigger":{"type":"trade","type":"mark"}`,
		`"trigger":{"type":"trade"},"whenExpr":"close < 0"`,
	} {
		raw := `{"id":"clock","name":"clock","timeframe":"1m","entryRules":[{"id":"r","side":"LONG","whenExpr":"close > 0",` + fields + `}]}`
		for _, path := range []string{"/api/strategies/validate", "/api/strategies", "/api/backtests"} {
			body := raw
			if path == "/api/backtests" {
				body = `{"symbol":"BTCUSDT","strategy":` + raw + `}`
			}
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.Echo().ServeHTTP(rec, req)
			if path == "/api/strategies/validate" {
				if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(`"ok":false`)) {
					t.Errorf("validated %s: %s", raw, rec.Body)
				}
			} else if rec.Code != http.StatusBadRequest {
				t.Errorf("%s accepted %s: %s", path, raw, rec.Body)
			}
		}
	}
	for _, field := range []string{`null`, `"fast"`, `"$"`, `""`} {
		raw := `{"entryRules":[{"when":{"atom":{"params":{"period":` + field + `}}}}]}`
		if err := decodeStrategyDraft([]byte(raw), &strategyx.Strategy{}); err == nil {
			t.Errorf("invalid indicator parameter accepted: %s", raw)
		}
	}
	for _, dir := range []string{"docs/examples", "configs/strategies"} {
		files, err := filepath.Glob(filepath.Join("..", "..", dir, "*.json"))
		if err != nil || len(files) == 0 {
			t.Fatal(dir, err)
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := decodeStrategyDraft(raw, &strategyx.Strategy{}); err != nil {
				t.Errorf("%s: %v", file, err)
			}
		}
	}
}

func (bars rollingTemplateBars) Klines(ctx context.Context, symbol, tf string, limit int, endMs int64) ([]model.Candle, error) {
	return rangeKlinesStub{candles: strategyx.Resample(bars, tf)}.Klines(ctx, symbol, tf, limit, endMs)
}

// Keep the downloadable example on the same API path as an editor draft.
func TestRollingTemplateAPI(t *testing.T) {
	srv, defs := editorFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "rolling-ma.json"))
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	var reply struct{ OK bool }
	validation := post("/api/strategies/validate", http.StatusOK)
	if err := json.Unmarshal(validation, &reply); err != nil || !reply.OK {
		t.Fatalf("validation failed: %s", validation)
	}
	post("/api/strategies", http.StatusCreated)
	d, err := defs.Get("rolling-ma")
	if err != nil {
		t.Fatal(err)
	}
	if d.Enabled || len(d.EntryRules) != 1 || d.EntryRules[0].Trigger == nil ||
		d.EntryRules[0].Trigger.Type != strategyx.TriggerTrade || d.EntryRules[0].Trigger.Edge != "rising" ||
		d.Exits.Trigger == nil || d.Exits.Trigger.Type != strategyx.TriggerBarClose ||
		d.Exits.Trigger.Timeframe != "5m" || d.Exits.Trigger.ProfitOnly {
		t.Fatalf("saved template has unexpected triggers: %+v", d)
	}

	// Replay the four observations in STRATEGY_RULES.md. Every minute closes
	// at 100 except for the first valid 5m death cross after the live entry.
	const start = int64(1704067200)
	bars := make(rollingTemplateBars, 110)
	for i := range bars {
		bars[i] = model.Candle{TS: start + int64(i)*60, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10}
	}
	bars[60].High = 121
	bars[104].Low, bars[104].Close = 98, 98
	srv.SetKlinesFetcher(bars)
	var events []strategyx.MarketEvent
	for i, ms := range []int64{0, 3600000, 3600123, 3600135} {
		events = append(events, strategyx.MarketEvent{
			Type: "trade", Symbol: "BTCUSDT", TimeMS: start*1000 + ms, Price: []float64{100, 119, 120, 121}[i], Volume: 1,
		})
	}
	raw, err = json.Marshal(map[string]any{
		"strategy": d, "symbol": "BTCUSDT", "universe": srv.cfg.Get().Market.Universe, "interval": "1m",
		"startTime": start, "endTime": bars[len(bars)-1].TS, "capital": 1000,
		"eventReplay": strategyx.EventReplay{Mode: "events", Events: events},
	})
	if err != nil {
		t.Fatal(err)
	}
	var result strategyx.BacktestResult
	if err := json.Unmarshal(post("/api/backtests", http.StatusOK), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Trades) != 1 {
		t.Fatalf("expected one trade, got %d: %v", len(result.Trades), result.Warnings)
	}
	tr := result.Trades[0]
	if tr.EntrySignalTimeMS != events[2].TimeMS || tr.EntryTimeMS != events[3].TimeMS || tr.EntryPrice != 121 ||
		tr.ExitSignalTimeMS != bars[105].TS*1000 || tr.ExitReason != strategyx.ReasonSignalExit || tr.PnL >= 0 {
		t.Fatalf("unexpected signal or fill: %+v", tr)
	}
}
