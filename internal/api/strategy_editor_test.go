package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

// 使用真实 API 与临时策略目录，隔离行情、交易通道与个人配置。
func editorFixture(t *testing.T) (*Server, strategyx.StrategyStore) {
	t.Helper()
	cfg := config.NewOffline()
	book, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { book.Close() })
	defs, err := strategyx.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marketEngine := market.NewEngine()
	marketEngine.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: .01, StepSize: .01}})
	broker := &execution.DisabledBroker{}
	mgr := execution.NewManager(cfg.Get, marketEngine, broker, book, nil, nil)
	srv := NewServer(cfg, marketEngine, mgr, book, NewHub(), broker)
	srv.SetStrategyStore(defs)
	// 连续 48 根已收盘 5m K 线，最后附上仍在形成的尾根。
	end := time.Now().Unix() / 300 * 300
	bars := make([]model.Candle, 49)
	previous := 100.
	for i := range bars {
		price, vol := 100., 10.
		switch {
		case i == 26:
			price, vol = 103, 100
		case i >= 27 && i <= 29:
			price = 103
		case i == 30 || i == 31:
			price = 108
		case i >= 32:
			price = 102
		}
		bars[i] = model.Candle{TS: end + int64(i-48)*300, Open: previous, Close: price, Low: min(previous, price), High: max(previous, price), Vol: vol, QuoteVolume: vol * price}
		previous = price
	}
	bars[27].Low = 99
	srv.SetKlinesFetcher(editorKlines{rangeKlinesStub{candles: bars}, end})
	return srv, defs
}

type editorKlines struct {
	main rangeKlinesStub
	end  int64
}

func (f editorKlines) Klines(ctx context.Context, symbol, tf string, limit int, endMs int64) ([]model.Candle, error) {
	if tf == "5m" {
		return f.main.Klines(ctx, symbol, tf, limit, endMs)
	}
	width := int64(strategyx.IntervalMinutes(tf)) * 60
	latest := strategyx.MarketClosedAt(f.end, tf)
	bars := make([]model.Candle, 51)
	step := map[string]float64{"ETHUSDT": 3, "BTCUSDT": 2, "SOLUSDT": 1}[symbol]
	for i := range bars {
		price := 100 + float64(i)*step
		bars[i] = model.Candle{TS: latest + int64(i-50)*width, Open: price - step, Low: price - step, Close: price, High: price, Vol: 10, QuoteVolume: price * 10}
	}
	return rangeKlinesStub{candles: bars}.Klines(ctx, symbol, tf, limit, endMs)
}

func TestInlinePreviewStagesAndWarnings(t *testing.T) {
	srv, defs := editorFixture(t)
	raw := []byte(`{"symbol":"BTCUSDT","strategy":{"id":"draft","name":"draft","timeframe":"5m",
    "params":{"fast":5},"variables":{"up":"close > ma($fast)"},
    "entryRules":[{"id":"breakout","side":"LONG","when":{"all":[{"expr":"up"},{"atom":{"indicator":"close","op":"gt","rightBarsAgo":1,"value":{"indicator":{"indicator":"highest","params":{"window":20}}}}}]},
    "stages":[{"withinBars":2,"whenExpr":"low < 100"},{"withinBars":2,"when":{"expr":"up"}}]}],
    "exits":{"scaleOut":[{"atPct":3,"fraction":0.5}],"onSignalExpr":"scaledOut(1) && close < entryPrice"},
    "position":{"sizing":{"mode":"fixedUsdt","value":1000}}}}`)
	run := func(data []byte) strategyx.BacktestResult {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/backtests", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		var res strategyx.BacktestResult
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
			t.Fatalf("bad response: %d %s", rec.Code, rec.Body.String())
		}
		return res
	}
	res := run(raw)
	if res.Bars != 48 || len(res.Trades) != 2 || res.Trades[0].EntryIndex != 29 || res.Trades[0].ExitIndex != 31 || res.Trades[1].ExitIndex != 33 || res.OpenAtEnd {
		t.Fatalf("unexpected draft execution: bars=%d trades=%+v warnings=%v", res.Bars, res.Trades, res.Warnings)
	}
	blocked := run(bytes.Replace(raw, []byte("close > ma($fast)"), []byte("spreadPct != 0"), 1))
	if len(blocked.Trades) != 0 || len(blocked.Warnings) == 0 {
		t.Fatalf("missing data silently accepted: %+v", blocked.Warnings)
	}
	if list, err := defs.List(); err != nil || len(list) != 0 {
		t.Fatalf("preview wrote to strategy store: %v %v", list, err)
	}
}

// 先构建 frontend，设置 BT_STRATEGY_UI=1 并让 Node 能加载 Playwright。
func TestStrategyEditorBrowser(t *testing.T) {
	if os.Getenv("BT_STRATEGY_UI") != "1" {
		t.Skip("optional Playwright test")
	}
	srv, _ := editorFixture(t)
	mux := http.NewServeMux()
	mux.Handle("/api/", srv.Echo())
	mux.Handle("/ws", srv.Echo())
	mux.Handle("/", http.FileServer(http.Dir(filepath.Join("..", "..", "frontend", "dist"))))
	server := httptest.NewServer(mux)
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "scripts/strategy_ui.cjs", server.URL)
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Log(string(out))
}
