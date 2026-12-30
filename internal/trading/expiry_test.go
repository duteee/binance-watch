package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func expiring(d *Desk, u, suffix, side string, at int64) (string, holding) {
	symbol := "BTCUSDT_261225"
	info := instrument{Expiry: at, Base: "BTC", Quote: "USDT", Unit: 1, Step: 0.01, Tick: 0.1, ContractType: "CURRENT_QUARTER"}
	if u == "coinm" {
		symbol = "BTCUSD_261225"
		info.Inverse = true
		info.Quote = "USD"
		info.Unit = 100
		info.Step = 1
	}
	entry := 100.0
	if u == "options" {
		symbol = "BTC-261225-100-" + suffix
		entry = 5
		info.Underlying = "BTCUSDT"
		info.Strike = 100
	}
	key := Ticket{Universe: u, Symbol: symbol, Side: side}.key()
	h := holding{Position: model.Position{Symbol: symbol, Universe: u, Side: side, EntryTS: time.UnixMilli(at - 60000), EntryClientID: "bt-firstEntry", EntryPrice: entry, Qty: 1}, Info: info, Margin: entry, Fee: 0.1, FX: 1, Updated: time.Now()}
	d.s.Cash -= h.Margin + h.Fee
	d.s.Open[key] = h
	return key, h
}
func TestAutoExpiryAndReplay(t *testing.T) {
	for _, tc := range []struct {
		u, suffix, side string
		price, net      float64
	}{
		{"futures", "", "LONG", 120, 19.78}, {"coinm", "", "SHORT", 120, -20.2},
		{"options", "C", "LONG", 20, 14.88}, {"options", "P", "LONG", 0, -5.1}, {"options", "P", "SHORT", 0, 4.9},
	} {
		t.Run(tc.u+tc.suffix+tc.side, func(t *testing.T) {
			dir := t.TempDir()
			c := tradingConfig(t, Paper)
			at := time.Now().Add(-time.Minute).UnixMilli()
			var px atomic.Int64
			d := fakeDesk(t, &c, dir, &px)
			key, h := expiring(d, tc.u, tc.suffix, tc.side, at)
			h.Position.StrategyID, h.Position.RuleID = "expiry-owner", "entry"
			d.s.Open[key] = h
			if err := d.save(); err != nil {
				t.Fatal(err)
			}
			d = fakeDesk(t, &c, dir, &px)
			var audits []model.AuditEvent
			var trades []model.TradeRecord
			d.emit = func(kind string, v any) {
				switch kind {
				case "audit":
					audits = append(audits, v.(model.AuditEvent))
				case "trade":
					trades = append(trades, v.(model.TradeRecord))
				}
			}
			d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.Header.Get("X-MBX-APIKEY") != "" {
					t.Error("private settlement call")
				}
				if tc.u == "options" {
					if r.URL.Path != "/eapi/v1/exerciseHistory" || r.URL.Query().Get("underlying") != "BTCUSDT" {
						t.Error("wrong history")
					}
					status := "REALISTIC_VALUE_STRICKEN"
					if tc.price == 0 {
						status = "EXTRINSIC_VALUE_EXPIRED"
					}
					return reply(200, fmt.Sprintf(`[{"symbol":"%s","realStrikePrice":"120","strikePrice":"100","expiryDate":%d,"strikeResult":"%s"}]`, h.Position.Symbol, at, status))
				}
				if r.URL.Path != "/futures/data/delivery-price" || r.URL.Query().Get("pair") != h.Info.pair() {
					t.Error("wrong delivery endpoint")
				}
				return reply(200, fmt.Sprintf(`[{"deliveryPrice":5,"deliveryTime":1234},{"deliveryPrice":120,"deliveryTime":%d}]`, at))
			})
			d.poll(context.Background())
			d.settleExpired(context.Background(), key, h)
			if len(audits) != 1 || audits[0].Kind != "SETTLEMENT" || audits[0].StrategyID != h.Position.StrategyID ||
				audits[0].RuleID != h.Position.RuleID || audits[0].Universe != tc.u || audits[0].Side != tc.side || audits[0].Symbol != h.Position.Symbol ||
				len(trades) != 1 || trades[0].Universe != tc.u || trades[0].NetPnL != audits[0].PnL {
				t.Fatal("lost, duplicated or misattributed expiry", audits, trades)
			}
			move := (tc.price - h.Position.EntryPrice) / h.Position.EntryPrice * 100
			if tc.side == "SHORT" {
				move = -move
			}
			if tr := trades[0]; tr.ExcursionSource != "endpoints" || tr.MfePct != max(0, move) || tr.MaePct != min(0, move) {
				t.Fatal("settlement price missing from review", tr)
			}
			d = fakeDesk(t, &c, dir, &px)
			out := d.View()
			if len(out.Settlements) != 1 || len(out.Risk.Positions) != 0 || out.Risk.Halted || out.Settlements[0].Price != tc.price || math.Abs(out.Settlements[0].Net-tc.net) > 1e-7 || math.Abs(d.Cash()-100000-tc.net) > 1e-7 {
				t.Fatal(out)
			}
		})
	}
}
func TestNoGuessingMissingSettlement(t *testing.T) {
	c := tradingConfig(t, Paper)
	var px atomic.Int64
	d := fakeDesk(t, &c, t.TempDir(), &px)
	ctx := context.Background()
	at := time.Now().Add(-time.Minute).UnixMilli()
	key, h := expiring(d, "futures", "", "LONG", at)
	if h.Info.expired("futures", "BTCUSDT", time.Now()) || h.Info.expired("coinm", "BTCUSD_PERP", time.Now()) {
		t.Fatal("perpetual expired")
	}
	in := ticket(Paper, "futures")
	in.Symbol = h.Position.Symbol
	in.Type = "LIMIT"
	in.Price = 90
	in.TIF = "GTC"
	o := intent{Info: h.Info, Ticket: in, Order: model.Order{Status: "NEW", ClientID: "bt-" + in.RequestID, Qty: 1}}
	d.s.Pending[o.Order.ClientID] = o
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		return reply(200, `[{"deliveryPrice":120,"deliveryTime":34}]`)
	})
	d.pollOrder(ctx, o.Order.ClientID)
	if d.View().Recent[0].Status != "EXPIRED" {
		t.Fatal("unfilled paper order survived")
	}
	d.pollPosition(ctx, key, false)
	if !d.Halted() || len(d.Positions()) != 1 || len(d.View().Settlements) != 0 {
		t.Fatal("used another series settlement")
	}
}
func TestSignedSettlementEvidence(t *testing.T) {
	for _, u := range []string{"futures", "coinm", "options"} {
		t.Run(u, func(t *testing.T) {
			c := tradingConfig(t, Live)
			c.Binance.PortfolioMargin = u == "coinm"
			var px atomic.Int64
			d := fakeDesk(t, &c, t.TempDir(), &px)
			at := time.Now().Add(-time.Minute).UnixMilli()
			key, h := expiring(d, u, "C", "LONG", at)
			validProof := false
			tradePrice := 80
			pnl := "-20"
			calls := 0
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				p := signedParams(t, r, Live)
				if p.Get("symbol") != h.Position.Symbol || r.Method != "GET" {
					t.Fatal("settlement sent an order")
				}
				if u == "coinm" && (r.URL.Host != "papi.binance.com" || !strings.HasPrefix(r.URL.Path, "/papi/v1/cm/")) {
					t.Fatal("wrong PM route")
				}
				if u == "options" {
					side := "SHORT"
					if validProof {
						side = "LONG"
					}
					return reply(200, fmt.Sprintf(`[{"symbol":"%s","optionSide":"CALL","positionSide":"%s","createDate":%d,"currency":"USDT","quantity":"1","amount":"20","fee":"0.2","id":"235"}]`, h.Position.Symbol, side, at))
				}
				if strings.HasSuffix(r.URL.Path, "/allOrders") {
					id := "autoclose-liquidation"
					if validProof {
						id = "settlement_autoclose-123"
					}
					return reply(200, fmt.Sprintf(`[{"symbol":"%s","updateTime":%d,"clientOrderId":"%s","side":"SELL","status":"FILLED","positionSide":"BOTH","executedQty":"1","avgPrice":"120","orderId":125}]`, h.Position.Symbol, at, id))
				}
				if !strings.HasSuffix(r.URL.Path, "/userTrades") {
					t.Fatal(r.URL.Path)
				}
				fee, asset := "0.12", "USDT"
				if h.Info.Inverse {
					fee, asset = "0.001", "BTC"
				}
				return reply(200, fmt.Sprintf(`[{"symbol":"%s","id":3,"orderId":125,"side":"SELL","positionSide":"BOTH","commissionAsset":"%s","commission":"%s","qty":"1","price":"%d","realizedPnl":"%s"}]`, h.Position.Symbol, asset, fee, tradePrice, pnl))
			})
			d.pollPosition(context.Background(), key, true)
			if calls == 0 || len(d.Positions()) != 1 || !d.Halted() {
				t.Fatal("misclassified external close")
			}
			validProof = true
			if u != "options" {
				delete(d.nextSettlement, key)
				before := d.Cash()
				d.pollPosition(context.Background(), key, true)
				if len(d.Positions()) != 1 || !d.Halted() || d.Cash() != before || len(d.View().Settlements) != 0 {
					t.Fatal("conflicting trade price credited")
				}
				tradePrice = 120
				delete(d.nextSettlement, key)
				d.pollPosition(context.Background(), key, true)
				if len(d.Positions()) != 1 || !d.Halted() || d.Cash() != before {
					t.Fatal("conflicting realized pnl credited")
				}
				pnl = "20"
				if h.Info.Inverse {
					pnl = "0.16666667"
				}
			}
			delete(d.nextSettlement, key)
			d.pollPosition(context.Background(), key, true)
			s := d.View().Settlements
			if len(s) != 1 || len(d.Positions()) != 0 {
				t.Fatal(s)
			}
			net := 19.78
			if u == "options" {
				net = 14.7
			}
			if math.Abs(s[0].Net-net) > 1e-7 {
				t.Fatal(s)
			}
		})
	}
}

// Exercise the production parsers on public history, without any credentials.
func TestPublicSettlementHistory(t *testing.T) {
	if os.Getenv("BT_PUBLIC_SMOKE") != "1" {
		t.Skip("opt-in public history")
	}
	c := config.Default()
	c.Execution.Mode = Paper
	x, err := newExchange(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"futures", "coinm", "options"} {
		t.Run(u, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			i := instrument{Base: "BTC", Quote: "USDT", Underlying: "BTCUSDT"}
			if u == "options" {
				var rows []struct {
					Symbol          string
					ExpiryDate      int64
					RealStrikePrice json.Number
				}
				p := url.Values{"underlying": {i.Underlying}, "limit": {"2"}}
				if err := x.call(ctx, u, "GET", "/eapi/v1/exerciseHistory", p, false, &rows); err != nil || len(rows) == 0 {
					t.Fatal(err)
				}
				for _, v := range rows {
					i.Expiry = v.ExpiryDate
					price, index, e := x.publicExercise(ctx, v.Symbol, i)
					if e == nil && index == number(v.RealStrikePrice) {
						t.Log(v.Symbol, price, index)
						return
					}
					t.Log(e)
				}
				t.Fatal("no consistent exercise result")
			}
			if u == "coinm" {
				i.Quote = "USD"
			}
			var rows []struct {
				DeliveryTime  int64
				DeliveryPrice json.Number
			}
			if err := x.call(ctx, u, "GET", "/futures/data/delivery-price", url.Values{"pair": {i.pair()}}, false, &rows); err != nil || len(rows) == 0 {
				t.Fatal(err)
			}
			i.Expiry = rows[0].DeliveryTime
			price, e := x.publicDelivery(ctx, u, i)
			if e != nil || price != number(rows[0].DeliveryPrice) {
				t.Fatal(e)
			}
			t.Log(i.pair(), i.Expiry, price)
		})
	}
}
