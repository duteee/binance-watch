package trading

import (
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"

	"binance-trader/internal/model"
)

func TestFailedControlKeepsPauseAndDrawdown(t *testing.T) {
	for _, reset := range []bool{false, true} {
		c := tradingConfig(t, Paper)
		d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
		d.s.Locks["manual"] = "pause"
		if reset {
			d.s.Peak *= 2
			d.s.Locks["drawdown"] = "drawdown"
		}
		peak := d.s.Peak
		d.path = filepath.Join(t.TempDir(), "missing", "portfolio.json")
		var err error
		if reset {
			err = d.ResetDrawdown()
		} else {
			err = d.Resume("test")
		}
		if err == nil || d.s.Locks["manual"] == "" || d.s.Locks["storage"] == "" || reset && (d.s.Peak != peak || d.s.Locks["drawdown"] == "") {
			t.Fatal("failed control changed state", d.RiskSnapshot(), err)
		}
	}
}

func TestLimitIgnoresContradictoryExchangeIDAndPrice(t *testing.T) {
	for _, side := range []string{"BUY", "SELL"} {
		o := intent{Ticket: Ticket{Type: "LIMIT", Price: 100}, Info: instrument{Unit: 1},
			Order: model.Order{ClientID: "client", Symbol: "BTCUSDT", Side: side, Qty: 1}}
		r := report{ClientOrderID: "client", OrderID: "17", Symbol: "BTCUSDT", Side: side, Status: "FILLED", ExecutedQty: "1", AvgPrice: "101"}
		if side == "SELL" {
			r.AvgPrice = "99"
		}
		if _, _, _, err := o.decode(r); err == nil || o.Order.ExchangeID != 0 {
			t.Fatal("bad report attached to pending order", side)
		}
		r.OrderID, r.AvgPrice = "19", "100"
		if _, _, _, err := o.decode(r); err != nil || o.Order.ExchangeID != 19 {
			t.Fatal("correct lookup blocked", side, err)
		}
	}
}

func TestPaperAmountRespectedAcrossAskLevels(t *testing.T) {
	c := tradingConfig(t, Paper)
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	in := ticket(Paper, "spot")
	in.Amount, in.Qty = 300, 0
	o := mustPlace(t, d, in)
	if o.FilledQty != 2.99 || o.FilledQty*o.FilledPx > in.Amount || o.Status != "EXPIRED" {
		t.Fatal("order book depth bypassed the amount", o)
	}
}

func TestLocalTrailingStopOnlyTracksExecutableSide(t *testing.T) {
	for _, action := range []string{"OPEN", "CLOSE"} {
		t.Run(action, func(t *testing.T) {
			c := tradingConfig(t, Paper)
			c.Risk.MaxSpreadPct = 0
			var price atomic.Int64
			price.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &price)
			in := ticket(Paper, "spot")
			if action == "CLOSE" {
				open := mustPlace(t, d, in)
				in.Action, in.EntryID, in.ExpectedQty, in.RequestID = action, open.ClientID, open.FilledQty, requestID()
			} else {
				in.Qty, in.Amount = 0, 100
			}
			in.Type, in.Trail = "TRAILING_STOP", .2
			id := mustPlace(t, d, in).ClientID
			d.pollOrder(t.Context(), id)
			if d.s.Pending[id].Order.Status != "WAITING" {
				t.Fatal("spread alone triggered an order")
			}
			if action == "OPEN" {
				price.Store(200)
			} else {
				price.Store(90)
			}
			d.pollOrder(t.Context(), id)
			got, err := d.Query(t.Context(), Paper, id)
			if err != nil || got.Status != "FILLED" || action == "OPEN" && (got.FilledQty != .5 || got.FilledQty*got.FilledPx > in.Amount) {
				t.Fatal("wrong triggered quantity", got, err)
			}
		})
	}
}

func TestBorrowDoesNotTreatMissingMarginAssetsAsZero(t *testing.T) {
	c := tradingConfig(t, Live)
	t.Setenv("BT_ALLOW_BORROW", "1")
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	for _, raw := range []string{
		`{"tradeEnabled":true}`,
		`{"tradeEnabled":true,"userAssets":[{"asset":"USDT","free":"5000"}]}`,
		`{"tradeEnabled":true,"userAssets":[{"asset":"USDT","free":"5000"},{"asset":"BTC","free":"0","borrowed":"0","locked":"0"}]}`,
		`{"tradeEnabled":true,"userAssets":[{"asset":"USDT","free":"5000"},{"asset":"BTC","free":"0","borrowed":"-1","locked":"0","interest":"0"}]}`,
	} {
		d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.Path != "/sapi/v1/margin/account" {
				t.Fatal("unsafe request", r.Method, r.URL.Path)
			}
			return reply(200, raw)
		})
		in := ticket(Live, "margin")
		in.Side, in.Borrow = "SHORT", true
		if _, err := d.Place(t.Context(), in); err == nil || len(d.s.Pending) != 0 {
			t.Fatal("incomplete margin response accepted", raw)
		}
	}
}

func TestNonpositiveDayStartStillAllowsExitAfterRestart(t *testing.T) {
	c := tradingConfig(t, Paper)
	var price atomic.Int64
	price.Store(100)
	for _, dayStart := range []float64{0, -1} {
		dir := t.TempDir()
		d := fakeDesk(t, &c, dir, &price)
		mustPlace(t, d, ticket(Paper, "futures"))
		d.s.DayStart = dayStart
		if err := d.save(); err != nil {
			t.Fatal(err)
		}
		d = fakeDesk(t, &c, dir, &price)
		if d.RiskSnapshot().Locks["daily"] == "" || d.CloseAll(t.Context(), "test") != 1 || len(d.Positions()) > 0 {
			t.Fatal("expected exit-only operation", d.RiskSnapshot())
		}
	}
	for _, raw := range []string{`{"Cash":100}`, `{"DayStart":0}`, `{"DayStart":null,"Cash":100}`} {
		if decodeState([]byte(raw), &state{}) == nil {
			t.Fatal("accepted incomplete ledger", raw)
		}
	}
}

func TestDrawdownResetKeepsDustWithoutIgnoringDebtOrConvert(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
	d.s.Locks["manual"], d.s.Locks["drawdown"] = "pause", "drawdown"
	dust := Residual{Universe: "margin", Asset: "BTC", Symbol: "BTCUSDT", Cost: 1, Qty: .001, Borrow: true}
	d.s.Dust["entry"] = dust
	if d.ResetDrawdown() == nil {
		t.Fatal("borrowed dust ignored")
	}
	dust.Borrow = false
	d.s.Dust["entry"] = dust
	d.s.Assets["BTC"], d.s.Rates["BTC"] = 1, 100
	if d.ResetDrawdown() == nil {
		t.Fatal("convert exposure ignored")
	}
	delete(d.s.Assets, "BTC")
	if err := d.ResetDrawdown(); err != nil || !d.Halted() || d.RiskSnapshot().Gross != dust.Cost {
		t.Fatal("ordinary residual balance should remain accounted for", err)
	}
}
