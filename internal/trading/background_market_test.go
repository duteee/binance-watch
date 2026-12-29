package trading

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestBackgroundMarketLinkedExit(t *testing.T) {
	for _, scenario := range []string{"rank", "missing", "stop"} {
		t.Run(scenario, func(t *testing.T) {
			c := tradingConfig(t, Paper)
			c.Market.Universe = "spot"
			var px atomic.Int64
			px.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &px)
			def := &strategyx.Strategy{
				ID: "linked", Name: "linked", Timeframe: "1m",
				EntryRules: []strategyx.EntryRule{{ID: "buy", Side: "LONG", WhenExpr: "unrelated",
					Trigger: &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "15m"}}},
				Sources: map[string]strategyx.MarketSource{
					"unrelated": {Symbol: "BNBUSDT", Expr: "close > 0"},
					"bear":      {Symbol: "ETHUSDT", Timeframe: "1h", Expr: "close < open"},
				},
				Rankings: map[string]strategyx.Ranking{"standing": {Expr: "close"}},
				Exits:    strategyx.ExitRules{OnSignalExpr: "bear && standing > 1", StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 3}},
			}
			raw, err := strategyx.FreezePolicy(def, &strategyx.MarketData{Universe: []string{"BTCUSDT", "ETHUSDT", "OLDUSDT"}, Excluded: []string{"OLDUSDT"}})
			if err != nil {
				t.Fatal(err)
			}
			in, ctx := ticket(Paper, "spot"), context.Background()
			if _, err = d.submit(ctx, in, model.Signal{StrategyID: def.ID, RuleID: "buy", ExitPolicy: raw}, 0, false); err != nil {
				t.Fatal(err)
			}
			c.Market.Universe = "futures"
			h := d.s.Open[in.key()]
			end := time.Now().Unix() / 60 * 60
			h.Position.EntryTS = time.Unix(end-600, 0)
			d.s.Open[in.key()] = h
			wire := d.x.public.Transport
			var aux atomic.Int64
			d.x.public.Transport = transport(func(req *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(req.URL.Path, "/klines") {
					return wire.RoundTrip(req)
				}
				q := req.URL.Query()
				if req.Method != "GET" || req.URL.Path != "/api/v3/klines" || q.Has("signature") || req.Header.Get("X-MBX-APIKEY") != "" {
					t.Errorf("wrong background market %s", req.URL)
				}
				open, price := end-60, 100
				switch q.Get("symbol") {
				case "BTCUSDT":
					if q.Get("interval") == "15m" {
						t.Error("background exit fetched an entry-only close")
					}
					if scenario == "stop" {
						price = 90
					}
				case "ETHUSDT":
					aux.Add(1)
					if scenario != "rank" {
						return reply(400, `{"msg":"feed down"}`)
					}
					if q.Get("interval") == "1h" {
						open, price = strategyx.MarketClosedAt(end, "1h")-3600, 97
					} else {
						price = 150
					}
				default:
					t.Errorf("read unused entry source or excluded symbol: %s", q.Get("symbol"))
					return reply(400, "{}")
				}
				return reply(200, fmt.Sprintf(`[[%d,"100","150","90","%d","1"]]`, open*1000, price))
			})
			d.pollPosition(ctx, in.key(), true)
			if aux.Load() != 2 {
				t.Fatalf("wrong requests %d problems=%v", aux.Load(), d.problems)
			}
			if scenario == "missing" {
				if len(d.s.Open) != 1 || d.problems[in.key()] == "" {
					t.Fatalf("missing feed triggered exit or silent failure: %+v", d.problems)
				}
			} else if len(d.s.Open) != 0 || len(d.s.Pending) != 0 || len(d.s.Recent) != 2 {
				t.Fatalf("expected only an exit: %+v, %v", d.s.Recent, d.problems)
			}
		})
	}
}

func TestBackgroundRankHistoricalVolumeAndCache(t *testing.T) {
	cfg := tradingConfig(t, Paper)
	d := fakeDesk(t, &cfg, t.TempDir(), &atomic.Int64{})
	threshold := 1400.
	def := &strategyx.Strategy{
		ID: "volume", Name: "volume", Timeframe: "1m",
		EntryRules: []strategyx.EntryRule{{ID: "buy", Side: "LONG", WhenExpr: "true"}},
		Rankings:   map[string]strategyx.Ranking{"standing": {Symbols: []string{"BTCUSDT", "SOLUSDT"}, Expr: "close"}},
		Filters:    strategyx.Filters{MinQuoteVolume24h: &threshold},
		Exits:      strategyx.ExitRules{OnSignalExpr: "standing == 1"},
	}
	cs, err := strategyx.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	d.x.public.Transport = transport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		q := req.URL.Query()
		endMS, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
		n, _ := strconv.Atoi(q.Get("limit"))
		if q.Get("symbol") != "BTCUSDT" || n > 1000 || n <= 0 {
			t.Errorf("unexpected request %s", req.URL)
			return reply(400, "{}")
		}
		rows := make([]string, n)
		for i := range n {
			rows[i] = fmt.Sprintf(`[%d,"100","100","100","100","1",0,"1"]`, endMS+1-int64(n-i)*60000)
		}
		return reply(200, "["+strings.Join(rows, ",")+"]")
	})
	var session backgroundSession
	end := int64(1700000400)
	p := model.Position{Symbol: "BTCUSDT", Universe: "spot", EntryTS: time.Unix(end-600, 0), EntryPrice: 100, Side: "LONG"}
	for range 2 {
		ev := backgroundWindow(end-60, 100)
		data := session.exitMarket(t.Context(), d.x, production["spot"], p, cs.ExitMarketPlan(), &strategyx.FrozenPolicy{MonitorExcluded: []string{"SOLUSDT"}}, ev.Candles, end)
		ev.SetMarket(p.Symbol, data)
		events := session.step(cs, p, ev)
		if len(events) != 1 || events[0].Reason != strategyx.ReasonSignalExit {
			t.Fatalf("%v %+v", ev.Warnings(), events)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected two pages, then reuse: got %d", calls.Load())
	}
}
