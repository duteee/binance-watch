package trading

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/store"
)

func TestSQLiteDeskFillRestartAndRetry(t *testing.T) {
	c := tradingConfig(t, Paper)
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var quotes atomic.Int64
	quotes.Store(100)
	// The fixture supplies only its mocked exchange. Its filesystem ledger
	// is unrelated to the instances under test.
	x := fakeDesk(t, &c, t.TempDir(), &quotes).x
	open := func(id string) *Desk {
		t.Helper()
		d, err := New(func() config.Config { return c }, "", db.Account(id), nil)
		if err != nil {
			t.Fatal(err)
		}
		d.x = x
		return d
	}
	d := open("alpha")
	entry := ticket(Paper, "spot")
	opened := mustPlace(t, d, entry)
	if opened.Status != "FILLED" || d.SwitchReady() == nil {
		t.Fatal("open exposure unguarded")
	}
	d = open("alpha")
	d.poll(t.Context())
	if d.Halted() || len(d.Positions()) != 1 {
		t.Fatal(d.RiskSnapshot().Locks)
	}
	closeTicket := ticket(Paper, "spot")
	closeTicket.Action, closeTicket.EntryID, closeTicket.ExpectedQty = "CLOSE", opened.ClientID, opened.FilledQty
	prior := d.Cash()
	if _, err = db.SQL().Exec(`CREATE TRIGGER fail_trade BEFORE INSERT ON trades BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Place(t.Context(), closeTicket); err == nil {
		t.Fatal("accepted failed commit")
	}
	if !d.Halted() || len(d.Positions()) != 1 || d.Cash() != prior || len(d.s.Pending) != 1 {
		t.Fatal("lost reservation after storage failure")
	}
	// A later unrelated write must not persist the uncommitted fill.
	if err = d.save(); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SQL().Exec("DROP TRIGGER fail_trade"); err != nil {
		t.Fatal(err)
	}
	count := func(table string, want int) {
		t.Helper()
		var got int
		if err := db.SQL().QueryRow("SELECT count(*) FROM " + table + " WHERE account_id='alpha'").Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d want %d: %v", table, got, want, err)
		}
	}
	count("fills", 1)
	count("trades", 0)
	count("positions", 1)
	count("order_intents", 1)
	d = open("alpha")
	// Process an original-ID exchange report without issuing another order.
	pending, ok := d.s.Pending["bt-"+closeTicket.RequestID]
	if !ok {
		t.Fatal("missing pending close")
	}
	if _, err = d.apply(pending, "FILLED", opened.FilledQty, 101, ""); err != nil {
		t.Fatal(err)
	}
	count("fills", 2)
	count("trades", 1)
	count("positions", 0)
	count("order_intents", 0)
	count("ledger_entries", 3)
	d = open("alpha")
	if d.Cash() <= prior || len(d.Positions()) > 0 {
		t.Fatal("incorrect restored cash")
	}
	d.s.Recent = nil
	if !d.known(opened.ClientID) {
		t.Fatal("evicted ID not reserved")
	}
	if other := open("beta"); other.known(opened.ClientID) || other.Cash() != c.Risk.CapitalUSDT {
		t.Fatal("cross-account ledger")
	}
}

func TestProfileProbeOnlySignsRead(t *testing.T) {
	for _, mode := range []string{Live, Demo} {
		c := tradingConfig(t, mode)
		x, err := exchangeWithKeys(c, "isolated-key", "isolated-secret")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
			n++
			if r.Method != "GET" || r.URL.Path != "/api/v3/account" || !r.URL.Query().Has("signature") || r.Header.Get("X-MBX-APIKEY") != "isolated-key" || strings.HasPrefix(r.URL.Host, "demo-") != (mode == Demo) {
				t.Fatal("unexpected account probe")
			}
			if n == 1 {
				return reply(200, `{"canTrade":true,"balances":[]}`)
			}
			if n == 2 {
				return reply(200, `{"canTrade":false,"balances":[]}`)
			}
			return reply(400, `{"code":-2015,"msg":"isolated-secret"}`)
		})
		if _, err = x.probe(t.Context(), "spot"); err != nil {
			t.Fatal(err)
		}
		if _, err = x.probe(t.Context(), "spot"); err == nil {
			t.Fatal("trading restriction ignored")
		}
		if _, err = x.probe(t.Context(), "spot"); err == nil || strings.Contains(err.Error(), "isolated-secret") || n != 3 {
			t.Fatal("unsafe exchange error")
		}
	}
}
