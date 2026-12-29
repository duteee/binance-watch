package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func strategyOrderFixture(t *testing.T, mode string) (*Desk, *strategyx.SQLiteStore, *strategyx.Strategy, model.Signal, *store.Database) {
	t.Helper()
	c := tradingConfig(t, mode)
	c.Execution.OrderType = "MARKET"
	c.Risk.MaxSpreadPct = 2
	t.Setenv("BT_AUTO_TRADE", "1")
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	id := "default-" + mode
	lib, err := strategyx.NewSQLiteStore(db.SQL(), t.TempDir(), id)
	if err != nil {
		t.Fatal(err)
	}
	def := strategyx.DefaultStrategy(c)
	def.Enabled = true
	if err := lib.Create(def); err != nil {
		t.Fatal(err)
	}
	d, err := New(func() config.Config { return c }, "", db.Account(id), nil)
	if err != nil {
		t.Fatal(err)
	}
	var quote atomic.Int64
	quote.Store(100)
	d.x = fakeDesk(t, &c, t.TempDir(), &quote).x
	sig := model.Signal{Universe: "spot", Symbol: "BTCUSDT", Side: "LONG", StrategyID: def.ID, StrategyVersion: def.Version, Price: 100}
	return d, lib, def, sig, db
}

func stopAndRestart(t *testing.T, lib *strategyx.SQLiteStore, def *strategyx.Strategy) {
	t.Helper()
	for _, on := range []bool{false, true} {
		def.Enabled = on
		if err := lib.UpdateVersion(def); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExpiredEventCannotReserveNewExposure(t *testing.T) {
	d, _, _, sig, _ := strategyOrderFixture(t, Paper)
	sig.EntryDeadlineMS = time.Now().Add(-time.Second).UnixMilli()
	if _, err := d.OpenFromSignalWithSize(t.Context(), sig, 100); err == nil || err.Error() != sig.CheckEntryTime(time.Now()).Error() {
		t.Fatalf("expired signal should stop at reservation, got %v", err)
	}
	if len(d.Positions()) != 0 || len(d.View().Pending) != 0 {
		t.Fatal(d.View())
	}
}

func TestStrategyStopAfterReservationBeforeDispatch(t *testing.T) {
	for _, mode := range []string{Live, Paper} {
		t.Run(mode, func(t *testing.T) {
			d, lib, def, sig, db := strategyOrderFixture(t, mode)
			var saved, live []model.Activity
			recordDeskJournal(t, db, d, &saved, &live)
			ctx := t.Context()
			in := ticket(mode, "spot")
			i, err := d.x.instrument(ctx, in.Universe, in.Symbol)
			if err != nil {
				t.Fatal(err)
			}
			b, err := d.x.depth(ctx, in.Universe, in.Symbol, i)
			if err != nil {
				t.Fatal(err)
			}
			id := "bt-" + in.RequestID
			o := intent{Ticket: in, Signal: sig, Info: i, Order: model.Order{Mode: mode, ClientID: id, Side: "BUY",
				Type: in.Type, Symbol: in.Symbol, Universe: in.Universe, Qty: in.Qty, Status: "SUBMITTING", TS: time.Now()}}
			a := account{leverage: 1, available: 1000}
			if err := o.reprice(a, b, 100, 100); err != nil {
				t.Fatal(err)
			}
			if err := d.reserve(&o, a, b); err != nil {
				t.Fatal(err)
			}
			stopAndRestart(t, lib, def)
			var result *model.Order
			if mode == Paper {
				result, err = d.match(o, b)
			} else {
				// The fake private transport fails the test on any request.
				result, err = d.send(ctx, o)
			}
			d.release(id)
			if !errors.Is(err, strategyx.ErrInactiveStrategy) || result == nil || result.Status != "CANCELED" {
				t.Fatal("stale reservation survived re-enable", err, result)
			}
			if d.Halted() || d.Cash() != d.cfg().Risk.CapitalUSDT || len(d.s.Open)+len(d.s.Pending) != 0 {
				t.Fatal("unsubmitted entry was booked", d.RiskSnapshot())
			}
			// The simulated fill was projected before the transaction checked
			// admission. Only committed facts can be replayed.
			var committed string
			if err := db.SQL().QueryRow(`SELECT json_extract(body,'$._notice') FROM orders WHERE client_id=?`, id).Scan(&committed); err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(live)
			if err != nil || len(live) != 1 || live[0].Kind != "order.cancelled" || committed != string(want) {
				t.Fatal("unsent strategy reservation announced a submission", committed, live)
			}
			if mode == Paper {
				sig.SwitchRevision = def.SwitchRevision
				result, err = d.OpenFromSignalWithSize(ctx, sig, 100)
				if err != nil || result.Status != "FILLED" || len(d.s.Open) != 1 {
					t.Fatal("fresh activation could not open", err, result)
				}
			}
		})
	}
}

func TestStopDuringPostCancelsOnlyUnfilledQuantity(t *testing.T) {
	d, lib, def, sig, _ := strategyOrderFixture(t, Live)
	var id string
	posts, cancels := 0, 0
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Live)
		if r.Method == "GET" && r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
		}
		if r.URL.Path != "/api/v3/order" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		status, qty := "PARTIALLY_FILLED", "0.4"
		switch r.Method {
		case "POST":
			posts++
			id = p.Get("newClientOrderId")
			stopAndRestart(t, lib, def)
			d.recheckPending(t.Context()) // busy; the POST owner must finish the cancellation
		case "DELETE":
			cancels++
			if id == "" || p.Get("origClientOrderId") != id {
				t.Fatal("wrong cancellation target")
			}
			status, qty = "CANCELED", "0.6"
		default:
			t.Fatal("unexpected method", r.Method)
		}
		return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","origQty":"1","executedQty":"%s","status":"%s","fills":[{"qty":"%s","price":"100","commission":"0"}]}`, id, qty, status, qty))
	})
	o, err := d.OpenFromSignalWithSize(t.Context(), sig, 100)
	if err != nil || o == nil || o.Status != "CANCELED" || o.FilledQty != 0.6 || posts != 1 || cancels != 1 {
		t.Fatal("unexpected stop result", err, o, posts, cancels)
	}
	if len(d.s.Pending) != 0 || len(d.Positions()) != 1 || d.Positions()[0].Qty != 0.6 || math.Abs(d.Cash()-99939.94) > 1e-6 {
		t.Fatal("partial fill lost or double counted", d.RiskSnapshot())
	}

	// The old position still has to be closable on restart, even while
	// UID verification is pending and the strategy no longer exists.
	if err := lib.DeleteVersion(def.ID, def.Version); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(d.cfg, "", d.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.x = d.x
	restarted.RequireIdentity(func(int64) error { return errors.New("conflict") })
	restarted.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Live)
		if r.Method == "GET" && r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"BTC","free":"0.6"}]}`)
		}
		if r.Method != "POST" || r.URL.Path != "/api/v3/order" || p.Get("side") != "SELL" || p.Get("quantity") != "0.6" {
			t.Fatal("unexpected exit request", r.Method, r.URL.Path)
		}
		return reply(200, fmt.Sprintf(`{"orderId":24,"symbol":"BTCUSDT","clientOrderId":"%s","side":"SELL","origQty":"0.6","executedQty":"0.6","avgPrice":"99","status":"FILLED"}`, p.Get("newClientOrderId")))
	})
	pos := restarted.Positions()[0]
	closed, _, err := restarted.ExitPosition(t.Context(), execution.ExitRequest{
		Symbol: pos.Symbol, Fraction: 1, EntryTS: pos.EntryTS, EntryClientID: pos.EntryClientID,
	})
	if err != nil || closed == nil || closed.Status != "FILLED" || len(restarted.Positions()) != 0 || !restarted.Halted() {
		t.Fatal("identity guard blocked the exit or cleared the lock", closed, err)
	}
}

func TestRevokedUnknownOrderReconcilesAfterRestart(t *testing.T) {
	d, lib, def, sig, _ := strategyOrderFixture(t, Demo)
	var id string
	posts, gets, deletes := 0, 0, 0
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Demo)
		if r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
		}
		if r.Method == "POST" {
			posts++
			id = p.Get("newClientOrderId")
			return reply(503, "{}")
		}
		if id == "" || p.Get("origClientOrderId") != id {
			t.Fatal("reconciliation changed client order ID")
		}
		status := "NEW"
		switch r.Method {
		case "GET":
			gets++
			if gets == 1 {
				return reply(503, "{}")
			}
		case "DELETE":
			deletes++
			if gets < 2 {
				t.Fatal("unconfirmed order canceled without lookup")
			}
			if deletes == 1 {
				return reply(503, "{}")
			}
			status = "CANCELED"
		default:
			t.Fatal(r.Method)
		}
		return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","origQty":"1","executedQty":"0","status":"%s"}`, id, status))
	})
	if order, err := d.OpenFromSignalWithSize(t.Context(), sig, 100); err == nil || order == nil || order.Status != "UNKNOWN" {
		t.Fatal("lost response was treated as final", order, err)
	}
	if err := lib.DeleteVersion(def.ID, def.Version); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(d.cfg, "", d.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.x = d.x
	restarted.pollOrder(t.Context(), id)
	if len(restarted.s.Pending) != 1 || deletes != 1 || gets != 3 || !restarted.Halted() {
		t.Fatal("failed cancellation released the reservation", deletes, gets)
	}
	restarted.pollOrder(t.Context(), id)
	if len(restarted.s.Pending) != 0 || posts != 1 || deletes != 2 || len(restarted.Positions()) != 0 || restarted.Halted() {
		t.Fatal("failed to finish revocation", posts, deletes)
	}
}

func TestAutomaticPermissionRemovedWhileIdentityReadStalls(t *testing.T) {
	d, _, _, sig, _ := strategyOrderFixture(t, Demo)
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Demo)
		if r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
		}
		if r.Method != "POST" || r.URL.Path != "/api/v3/order" {
			t.Fatal("unexpected setup request", r.Method, r.URL.Path)
		}
		return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","executedQty":"0","status":"NEW"}`, p.Get("newClientOrderId")))
	})
	o, err := d.OpenFromSignalWithSize(t.Context(), sig, 100)
	if err != nil || o.Status != "NEW" {
		t.Fatal("could not create a pending strategy order", o, err)
	}
	t.Setenv("BT_AUTO_TRADE", "")
	restarted, err := New(d.cfg, "", d.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.x = d.x
	restarted.RequireIdentity(func(int64) error { return errors.New("unexpected UID") })
	reading, canceled := make(chan struct{}), make(chan struct{}, 1)
	restarted.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && r.URL.Path == "/api/v3/account" {
			close(reading)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if r.Method != "DELETE" || r.URL.Path != "/api/v3/order" || r.URL.Query().Get("origClientOrderId") != o.ClientID {
			t.Errorf("unexpected signed request %s %s", r.Method, r.URL.Path)
			return reply(400, "{}")
		}
		select {
		case <-reading:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		canceled <- struct{}{}
		return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","executedQty":"0","status":"CANCELED"}`, o.ClientID))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	drain, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		restarted.RunUntil(ctx, drain)
	}()
	select {
	case <-canceled:
	case <-ctx.Done():
		<-done
		t.Fatal("legacy entry was left live during verification")
	}
	close(drain)
	<-done
	if ctx.Err() != nil || len(restarted.s.Pending) != 0 || len(restarted.s.Recent) != 1 || restarted.s.Recent[0].Status != "CANCELED" {
		t.Fatal("cancellation failed to drain before session shutdown")
	}
}

func TestPauseOnlyWithdrawsAutomaticEntries(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
	for _, id := range []string{"manualOrder", "strategyClose", "strategyOpen"} {
		o := intent{Ticket: ticket(Paper, "spot"), Order: model.Order{ClientID: id, Status: "NEW"}}
		if id != "manualOrder" {
			o.Signal.StrategyID = "test"
		}
		if id == "strategyClose" {
			o.Ticket.Action = "CLOSE"
		}
		d.s.Pending[id] = o
	}
	if err := d.PauseEntries("operator"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-d.recheckEntries:
		d.recheckPending(t.Context())
	default:
		t.Fatal("pause did not wake the monitor")
	}
	if len(d.s.Pending) != 2 || d.s.Pending["manualOrder"].Order.Status != "NEW" || d.s.Pending["strategyClose"].Order.Status != "NEW" {
		t.Fatal("wrong orders canceled", d.s.Pending)
	}
}
