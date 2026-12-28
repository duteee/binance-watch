package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"github.com/gorilla/websocket"
)

// The production paper adapters clone the default HTTP transport. Route every
// dial to this fixture, including unexpected requests; never contact Binance.
func localOrderBook(t *testing.T) *atomic.Int64 {
	t.Helper()
	var ask atomic.Int64
	ask.Store(100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-MBX-APIKEY") != "" || r.URL.Query().Has("signature") {
			t.Error("unexpected private request")
			http.Error(w, "forbidden", 403)
			return
		}
		switch r.URL.Path {
		case "/api/v3/exchangeInfo":
			fmt.Fprint(w, `{"symbols":[{"symbol":"BTCUSDT","status":"TRADING","baseAsset":"BTC","quoteAsset":"USDT","filters":[{"filterType":"PRICE_FILTER","tickSize":"0.1"},{"filterType":"LOT_SIZE","stepSize":"0.01","minQty":"0.01"},{"filterType":"MIN_NOTIONAL","minNotional":"1"}]}]}`)
		case "/api/v3/depth":
			price := ask.Load()
			fmt.Fprintf(w, `{"bids":[["%.1f","100"]],"asks":[["%d","100"]]}`, float64(price)-0.1, price)
		case "/api/v3/ticker/price":
			fmt.Fprintf(w, `{"price":"%d"}`, ask.Load())
		default:
			t.Errorf("unexpected market endpoint %s", r.URL.Path)
			http.Error(w, "unexpected endpoint", 400)
		}
	}))
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	original := http.DefaultTransport
	http.DefaultTransport = &http.Transport{DialContext: dial, DialTLSContext: dial, DisableKeepAlives: true}
	t.Cleanup(func() { http.DefaultTransport = original; server.Close() })
	return &ask
}

func TestParallelPaperStrategiesHeadless(t *testing.T) {
	t.Setenv("BT_PROXY_SCOPE", "")
	for _, k := range []string{"BT_EXEC_MODE", "BT_CONTROL_TOKEN", "BT_MASTER_KEY", "BT_AUTO_TRADE", "BT_UNIVERSE", "BT_WEBHOOK_URL", "BINANCE_API_KEY", "BINANCE_API_SECRET", "BINANCE_DEMO_API_KEY", "BINANCE_DEMO_API_SECRET", "http_proxy", "https_proxy", "all_proxy", "socks5_proxy", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "SOCKS5_PROXY"} {
		t.Setenv(k, "")
	}
	ask := localOrderBook(t)
	root := t.TempDir()
	cfg := config.Default()
	cfg.Execution.Mode = "paper"
	cfg.Binance.MultiMarket = true
	path := filepath.Join(root, "config.json")
	if err := store.SaveJSON(path, cfg); err != nil {
		t.Fatal(err)
	}
	cm, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	eng := market.NewEngine()
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: 0.1, StepSize: 0.01}})
	m, err := portfolios.Open(db, root, filepath.Join(root, "strategies"), cm.Get, nil, func(sym string) bool { v, ok := eng.Meta(sym); return ok && !v.ExitOnly })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	group := &accountRunners{accounts: m, hub: api.NewHub()}
	m.SetEmitter(group.emit)
	a := m.Active()
	if err := m.Create("second", "paper", 5000, "", ""); err != nil {
		t.Fatal(err)
	}
	dir, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	var other string
	for _, p := range dir.Accounts {
		if p.Name == "second" {
			other = p.ID
		}
	}
	for _, id := range []string{a.ID, other} {
		if err := m.SetBackground(t.Context(), id, a.Revision, "background-on-paper", true); err != nil {
			t.Fatal(err)
		}
	}
	var b *portfolios.Session
	for _, session := range m.Running() {
		if session.ID == other {
			b = session
		}
	}
	if b == nil {
		t.Fatal("second account not scheduled")
	}
	group.notifications = headlessNotifications(t, db.SQL(), a.ID, b.ID)
	defer group.notifications.Close()
	db.SetJournalAnnotator(group.journalAnnotation)
	defer db.SetJournalAnnotator(nil)
	// Keep the notification table unwritable through both entries, account
	// switching, a manual close and the unattended strategy stop.
	if _, err = db.SQL().Exec(`CREATE TRIGGER block_notify BEFORE INSERT ON notification_outbox
 BEGIN SELECT RAISE(ABORT,'notification outage'); END`); err != nil {
		t.Fatal(err)
	}
	def := marketDefinition("close > 0")
	def.Sources = nil
	def.EntryRules[0].CooldownMin = 5
	def.Exits = strategyx.ExitRules{StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 3}}
	if err := a.Strategies.Create(def); err != nil {
		t.Fatal(err)
	}
	next, err := b.Strategies.Get(def.ID)
	if err != nil || next.Enabled {
		t.Fatal("new account opted in implicitly", err)
	}
	next.Enabled = true
	if err = b.Strategies.Save(next); err != nil {
		t.Fatal(err)
	}
	// Limit just B's allocation. Both receive exactly the same signal.
	risk := cfg.Risk
	risk.MaxOrderUSDT = 200
	if err = b.Limits.Update(risk, cfg.Execution, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	var clock atomic.Int64
	clock.Store(now.Unix())
	for i := 3; i > 0; i-- {
		eng.SeedCandle(sym, model.Candle{TS: now.Unix() - int64(i*60), Open: 100, High: 100, Low: 100, Close: 100, Vol: 8})
	}
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now})
	m.Start(func(s *portfolios.Session) func() {
		r := newLiveRunner(eng, s.Desk, s.Journal, group.hub, nil, cm, s.Strategies)
		r.now = func() time.Time { return time.Unix(clock.Load(), 0) }
		return group.start(t.Context(), s, r)
	})
	// No UI, snapshot publisher or WS connection exists during execution.
	deadline := time.Now().Add(6 * time.Second)
	for len(a.Desk.Positions())+len(b.Desk.Positions()) != 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for _, s := range []*portfolios.Session{a, b} {
		if len(s.Desk.Positions()) != 1 || len(s.Journal.LoadRecentSignals(0)) != 1 || len(s.Journal.LoadRecentOrders(0)) != 1 {
			t.Fatalf("account %s positions=%d signals=%d orders=%d", s.ID, len(s.Desk.Positions()), len(s.Journal.LoadRecentSignals(0)), len(s.Journal.LoadRecentOrders(0)))
		}
	}
	first, second := a.Desk.Positions()[0], b.Desk.Positions()[0]
	if marked, _ := eng.InCooldown(sym, now); marked {
		t.Fatal("a private cooldown leaked to the shared market engine")
	}
	marked := []model.Snapshot{{Symbol: sym}}
	a.Signals.Apply(marked, cfg.Market.Universe, now)
	if !marked[0].InCooldown || marked[0].SignalType != "开多" {
		t.Fatal("missing account-scoped signal mark")
	}
	if first.EntryClientID == second.EntryClientID || first.Qty <= second.Qty || second.Qty > 2 {
		t.Fatalf("wrong allocations or shared client identifier %v %v", first.Qty, second.Qty)
	}
	// Switch without restarting the runner or clearing its frozen position.
	old, _ := group.byID.Load(b.ID)
	if err := m.Activate(t.Context(), b.ID, a.Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	if current, _ := group.byID.Load(b.ID); current != old || m.Active().Desk != b.Desk {
		t.Fatal("switch restarted background account")
	}
	if err = m.SetBackground(t.Context(), a.ID, m.Active().Revision, "background-off-paper", false); err == nil {
		t.Fatal("unmanaged open position")
	}
	if closed := b.Desk.CloseAll(t.Context(), "fixture"); closed != 1 {
		t.Fatal("expected one close", closed)
	}
	if len(a.Desk.Positions()) != 1 || len(b.Desk.Positions()) != 0 || len(a.Journal.LoadRecentTrades(0)) != 0 || len(b.Journal.LoadRecentTrades(0)) != 1 {
		t.Fatal("close leaked into another account")
	}
	// Only the background account still holds BTC. It must stay subscribed
	// even after it leaves the shared entry pool.
	f := newFeedRunner(cm, eng, nil, nil)
	f.running = m.Running
	if pool := f.installPool(nil, cm.Get(), false); len(pool) != 1 || !pool[0].ExitOnly || pool[0].Symbol != sym {
		t.Fatal("lost background exit feed", pool)
	}

	// Verify that background receipts are never forwarded as foreground events.
	srv := api.NewServer(cm, eng, nil, nil, group.hub, &execution.DisabledBroker{})
	if err = srv.SetAccounts(m); err != nil {
		t.Fatal(err)
	}
	defer srv.StopCommands()
	srv.SetActiveTargetsFunc(group.currentTargets)
	host := httptest.NewServer(srv.Echo())
	defer host.Close()
	ws, _, err := (&websocket.Dialer{}).Dial("ws"+strings.TrimPrefix(host.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	type event struct {
		Type            string
		AccountRevision string
		Data            any
	}
	for {
		var ev event
		if err = ws.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == "activeTargets" {
			break
		}
	}
	group.emit(a.ID, "signal", "other")
	group.emit(b.ID, "signal", "selected")
	for {
		var ev event
		if err = ws.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type != "signal" {
			continue
		}
		if ev.Data != "selected" || ev.AccountRevision != m.Active().Revision {
			t.Fatal("incorrect event owner", ev)
		}
		break
	}
	_ = ws.Close()
	host.Close()
	// A remains pinned but cannot open new orders. Advance the shared market
	// across the first closed minute after entry. Only the real strategy loop
	// can close A's position, even with the terminal shut down.
	if err = a.Desk.PauseEntries("fixture"); err != nil {
		t.Fatal(err)
	}
	// Disabling an instance must block new exposure without disabling the
	// exit policy that was frozen when its existing position opened.
	def.Enabled = false
	if err = a.Strategies.UpdateVersion(def); err != nil {
		t.Fatal(err)
	}
	ask.Store(95)
	end := first.EntryTS.Truncate(time.Minute).Add(time.Minute)
	eng.OnTick(model.Tick{Symbol: sym, Price: 95, TS: end.Add(-time.Second)})
	eng.OnTick(model.Tick{Symbol: sym, Price: 95, TS: end})
	clock.Store(end.Unix())
	deadline = time.Now().Add(5 * time.Second)
	for len(a.Journal.LoadRecentTrades(1)) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	trades := a.Journal.LoadRecentTrades(0)
	if len(a.Desk.Positions()) != 0 || len(trades) != 1 || !strings.Contains(trades[0].ExitReason, "止损") {
		t.Fatalf("no automatic stop on paused background account: %+v", trades)
	}
	if len(b.Journal.LoadRecentTrades(0)) != 1 || len(b.Journal.LoadRecentOrders(0)) != 2 {
		t.Fatal("background exit touched the selected account")
	}
	if err = m.SetBackground(t.Context(), a.ID, m.Active().Revision, "background-off-paper", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := group.byID.Load(a.ID); ok {
		t.Fatal("stopped worker still registered")
	}
	if _, ok := group.byID.Load(b.ID); !ok {
		t.Fatal("foreground stopped too")
	}
	for _, id := range []string{a.ID, b.ID} {
		var count int
		if err := db.SQL().QueryRow(`SELECT
 (SELECT coalesce(sum(json_array_length(body,'$._notice')),0) FROM signals WHERE account_id=?) +
 (SELECT coalesce(sum(json_array_length(body,'$._notice')),0) FROM orders WHERE account_id=?)`, id, id).Scan(&count); err != nil || count != 3 {
			t.Fatalf("account %s missing journal bindings: events=%d err=%v", id, count, err)
		}
	}
	if _, err = db.SQL().Exec("DROP TRIGGER block_notify"); err != nil {
		t.Fatal(err)
	}
	verifyHeadlessMessages(t, group.notifications, a.ID, b.ID)
}
