package trading

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func scaleDesk(t *testing.T, market, side string) (*Desk, model.Signal, *atomic.Int64, string, *config.Config) {
	t.Helper()
	c := tradingConfig(t, Paper)
	c.Execution.OrderType, c.Market.Universe = "MARKET", market
	c.Risk.MaxOpenPositions, c.Risk.MaxSpreadPct = 1, 5
	dir := t.TempDir()
	price := &atomic.Int64{}
	price.Store(100)
	d := fakeDesk(t, &c, dir, price)
	s := model.Signal{Symbol: ticket(Paper, market).Symbol, Side: side, Universe: market, StrategyID: "s",
		StrategyVersion: 1, Price: 100, Metrics: map[string]float64{"stop": 5},
		ExitPolicy: []byte(`{"id":"s","version":1,"enabled":true,"position":{"allowPyramid":true,"sizing":{"mode":"fixedUsdt","value":500},"scaleIn":[{"atPct":5,"fraction":1},{"atPct":8,"fraction":0.5}]}}`)}
	if _, err := d.OpenFromSignalWithSize(t.Context(), s, 200); err != nil {
		t.Fatal(err)
	}
	p := d.Positions()[0]
	s.ExitPolicy, s.Metrics, s.Price = nil, nil, 110
	if side == "SHORT" {
		s.Price = 90
	}
	s.AddStep, s.AddEntryID, s.AddEntryTS = 1, p.EntryClientID, p.EntryTS
	return d, s, price, dir, &c
}

func TestScaleInRequiresRemoteBalanceAndContinuousActivation(t *testing.T) {
	d, lib, def, s, _ := strategyOrderFixture(t, Demo)
	def.Position.AllowPyramid = true
	def.Position.ScaleIn = []strategyx.ScaleIn{{AtPct: 2, Fraction: 1}, {AtPct: 5, Fraction: .5}}
	def.Position.Sizing = strategyx.Sizing{Mode: "fixedUsdt", Value: 225}
	if err := lib.UpdateVersion(def); err != nil {
		t.Fatal(err)
	}
	s.StrategyVersion, s.SwitchRevision = def.Version, def.SwitchRevision
	s.ExitPolicy, _ = strategyx.FreezePolicy(def, nil)
	var id, free string
	var posts int
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Demo)
		if r.Method == "GET" && r.URL.Path == "/api/v3/account" {
			return reply(200, fmt.Sprintf(`{"canTrade":true,"balances":[{"asset":"BTC","free":"%s"},{"asset":"USDT","free":"1000"}]}`, free))
		}
		status, qty, price := "PARTIALLY_FILLED", "0.4", 100
		switch r.Method {
		case "POST":
			posts++
			id = p.Get("newClientOrderId")
			if posts == 1 {
				status, qty, price = "FILLED", "1", 90
			} else if posts != 2 || p.Get("quantity") != "0.8" {
				t.Fatal("unexpected addition", posts)
			}
		case "DELETE":
			if posts != 2 || p.Get("origClientOrderId") != id {
				t.Fatal("cancel targeted the wrong order")
			}
			status, qty = "CANCELED", "0.6"
		default:
			t.Fatal("unexpected private request", r.Method, r.URL.Path)
		}
		return reply(200, fmt.Sprintf(`{"orderId":%d,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","executedQty":"%s","status":"%s","fills":[{"qty":"%s","price":"%d","commission":"0"}]}`, posts, id, qty, status, qty, price))
	})
	open := func(v float64) error {
		_, err := d.OpenFromSignalWithSize(t.Context(), s, v)
		return err
	}
	free = "0"
	if err := open(100); err != nil {
		t.Fatal(err)
	}
	p := d.Positions()[0]
	s.AddEntryID, s.AddEntryTS, s.AddStep = p.EntryClientID, p.EntryTS, 1
	if open(80) == nil || posts != 1 {
		t.Fatal("sent an addition against missing exchange inventory")
	}
	free = "1"
	if err := open(80); err != nil {
		t.Fatal(err)
	}
	stopAndRestart(t, lib, def)
	d.recheckPending(t.Context())
	p = d.Positions()[0]
	if p.Qty != 1.6 || p.EntryPrice != 93.75 || p.EntryClientID != s.AddEntryID ||
		!slices.Equal(p.ScaleInSteps, []int{1}) || len(d.s.Pending) > 0 {
		t.Fatalf("lost or duplicated the final partial fill: %+v", p)
	}
	free, s.AddStep = "1.6", 2
	if err := open(40); !errors.Is(err, strategyx.ErrInactiveStrategy) {
		t.Fatal("stale activation reached an order", err)
	}
	s.SwitchRevision = def.SwitchRevision
	if open(40) == nil || posts != 2 {
		t.Fatal("reactivation adopted the old position")
	}
}

func TestScaleInAtPositionCapAndConcurrentReplay(t *testing.T) {
	for _, tc := range []struct{ market, side string }{
		{"spot", "LONG"}, {"margin", "LONG"}, {"futures", "SHORT"}, {"coinm", "LONG"}, {"options", "LONG"},
	} {
		t.Run(tc.market, func(t *testing.T) {
			d, s, price, _, c := scaleDesk(t, tc.market, tc.side)
			key := ticket(Paper, tc.market)
			key.Side = tc.side
			first := d.s.Open[key.key()]
			add := func() (*model.Order, error) { return d.OpenFromSignalWithSize(t.Context(), s, first.EntryNotional/2) }
			if _, err := add(); err == nil {
				t.Fatal("accepted stale price below trigger")
			}
			price.Store(int64(s.Price))
			c.Risk.MaxGrossPct = first.EntryNotional / c.Risk.CapitalUSDT * 110
			if _, err := add(); err == nil {
				t.Fatal("bypassed gross exposure")
			}
			c.Risk.MaxGrossPct = 100
			var wg sync.WaitGroup
			fills := make(chan *model.Order, 5)
			for range cap(fills) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if order, err := add(); err == nil {
						fills <- order
					}
				}()
			}
			wg.Wait()
			if len(fills) != 1 || len(d.Positions()) != 1 {
				t.Fatalf("expected one accepted addition, got %d", len(fills))
			}
			o := <-fills
			h := d.s.Open[key.key()]
			p := h.Position
			q, a := first.Position.Qty, first.Position.EntryPrice
			total := q + o.FilledQty
			want := (q*a + o.FilledQty*o.FilledPx) / total
			if tc.market == "coinm" {
				want = total / (q/a + o.FilledQty/o.FilledPx)
			}
			if p.EntryClientID != s.AddEntryID || !p.EntryTS.Equal(s.AddEntryTS) || p.EntryMetrics["stop"] != 5 ||
				p.InitialNotional != first.EntryNotional || math.Abs(p.Qty-total) > 1e-10 ||
				math.Abs(p.EntryPrice-want) > 1e-10 || !slices.Equal(p.ScaleInSteps, []int{1}) ||
				math.Abs(h.Fee-h.Margin*feeRate) > 1e-10 {
				t.Fatalf("incorrect position %+v", h)
			}
			req := execution.ExitRequest{Symbol: p.Symbol, EntryTS: p.EntryTS, EntryClientID: p.EntryClientID, Fraction: 1}
			_, realized, err := d.ExitPosition(t.Context(), req)
			if err != nil || math.Abs(d.Cash()-c.Risk.CapitalUSDT-realized) > 1e-8 {
				t.Fatalf("position did not settle: %v, cash %g, profit %g", err, d.Cash(), realized)
			}
			if _, err := add(); err == nil {
				t.Fatal("late addition reopened a closed position")
			}
		})
	}
}

func TestScaleInCumulativeBaseFeeAcrossRestartAndProtectiveExit(t *testing.T) {
	d, s, price, dir, c := scaleDesk(t, "spot", "LONG")
	price.Store(110)
	in := ticket(Paper, "spot")
	in.Type, in.Price, in.TIF = "LIMIT", 105, "GTC"
	o, err := d.submit(t.Context(), in, s, 0, true)
	if err != nil || o.Status != "NEW" {
		t.Fatal(o, err)
	}
	pending := d.s.Pending[o.ClientID]
	pending.BaseFee = .0004
	if _, err = d.apply(pending, "PARTIALLY_FILLED", .4, 105, ""); err != nil {
		t.Fatal(err)
	}
	d = fakeDesk(t, c, dir, price)
	cash := d.Cash()
	pending = d.s.Pending[o.ClientID]
	if _, err = d.apply(pending, "PARTIALLY_FILLED", .4, 105, ""); err != nil || d.Cash() != cash {
		t.Fatal("replayed a partial fill after restart", err)
	}
	pending.BaseFee = .0007
	if _, err = d.apply(pending, "PARTIALLY_FILLED", .7, 104, ""); err != nil {
		t.Fatal(err)
	}
	h := d.s.Open[in.key()]
	p := h.Position
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-8 }
	if p.InitialQty != 2 || p.Qty != 2.69 || !near(p.EntryPrice, (200+.69*104)/2.69) ||
		!slices.Equal(p.ScaleInSteps, []int{1}) || !near(h.Fee, .2+.0007*104) || !near(h.Margin, 200+.69*104) ||
		!near(d.s.Dust[o.ClientID].Qty, .0093) || !near(d.Cash(), c.Risk.CapitalUSDT-200.2-.7*104) {
		t.Fatalf("wrong partial position: %+v", h)
	}
	req := execution.ExitRequest{Symbol: p.Symbol, EntryClientID: s.AddEntryID, EntryTS: s.AddEntryTS, Fraction: 1, TriggerActivity: &model.Activity{}}
	exit, realized, err := d.ExitPosition(t.Context(), req)
	if err != nil || exit.FilledQty != p.Qty || len(d.s.Open)+len(d.s.Pending) != 0 ||
		!near(d.Cash()+d.s.Dust[o.ClientID].Cost-c.Risk.CapitalUSDT, realized) {
		t.Fatalf("exit did not cancel only the unfilled remainder: %+v %v", exit, err)
	}
}
