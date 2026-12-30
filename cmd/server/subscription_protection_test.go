package main

import (
	"reflect"
	"slices"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/profiles"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
)

func TestBookProtectionRechecksAccountHandover(t *testing.T) {
	symbols := []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"}
	route := strategyRoute{universe: "futures"}
	var sessions []*portfolios.Session
	f := &feedRunner{clocks: &accountRunners{}, running: func() []*portfolios.Session { return slices.Clone(sessions) }}
	cfg := config.Default()
	cfg.Execution.Mode = trading.Paper
	reads := 0
	var duringRead func()
	desk := func(id string) *portfolios.Session {
		t.Helper()
		d, err := trading.New(func() config.Config {
			reads++
			if id == "b" && duringRead != nil {
				duringRead()
			}
			return cfg
		}, t.TempDir(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &portfolios.Session{Profile: profiles.Profile{ID: id}, Desk: d}
	}
	sessions = []*portfolios.Session{desk("a"), desk("b")}
	replacement := desk("a")
	a, b := &liveRunner{}, &liveRunner{}
	f.clocks.byID.Store("a", a)
	f.clocks.byID.Store("b", b)
	a.clocks.plan.Store(&eventPlan{route: route, books: map[string]bool{"BTCUSDT": true}})
	for _, plan := range []*eventPlan{nil, {route: route, allBooks: true}, {route: strategyRoute{universe: "spot"}}} {
		b.clocks.plan.Store(plan)
		reads = 0
		if got := f.protectedBookSymbols("futures", symbols); len(got) != len(symbols) || reads != 0 {
			t.Fatalf("full coverage waited on ledger: reads=%d books=%v", reads, got)
		}
	}

	// Interleave a plan publication with the second desk's ledger read.
	b.clocks.plan.Store(&eventPlan{route: route})
	duringRead = func() {
		a.clocks.plan.Store(&eventPlan{route: route, books: map[string]bool{"ETHUSDT": true}})
	}
	if got := f.protectedBookSymbols("futures", symbols); len(got["ETHUSDT"]) == 0 {
		t.Fatal("missed the newly protected strategy during a ledger read", got)
	}
	// Restarting the same account can still replace its underlying ledger.
	duringRead = func() { sessions[0] = replacement }
	if got := f.protectedBookSymbols("futures", symbols); len(got) != len(symbols) {
		t.Fatal("a retired ledger authorized dropping live books", got)
	}
	duringRead = nil
	if got := f.protectedBookSymbols("futures", symbols); len(got) != 1 || len(got["ETHUSDT"]) == 0 {
		t.Fatal("protection did not converge after handover", got)
	}
}

func TestLegacyBookDemandSkipsLedger(t *testing.T) {
	reads := 0
	m := execution.NewManager(func() config.Config {
		reads++
		return config.Default()
	}, nil, nil, nil, nil, nil)
	f := &feedRunner{mgr: m}
	reads = 0
	symbols := []string{"BTCUSDT", "ETHUSDT"}
	if got := f.protectedBookSymbols("futures", symbols); len(got) != len(symbols) || reads != 0 {
		t.Fatalf("legacy subscription polled the ledger: reads=%d books=%v", reads, got)
	}
	// An explicit report may still obtain the account's reason labels.
	f.visibleBookProtection("futures", symbols, "legacy")
	if reads == 0 {
		t.Fatal("report lost the ledger details")
	}
}

func TestBookProtectionAcrossAccounts(t *testing.T) {
	symbols := []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"}
	var sessions []*portfolios.Session
	r := &feedRunner{clocks: &accountRunners{}, running: func() []*portfolios.Session { return sessions }}
	add := func(id string, scope ...string) *liveRunner {
		t.Helper()
		worker, _, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
		c := config.Default()
		c.Execution.Mode = trading.Paper
		desk, err := trading.New(func() config.Config { return c }, t.TempDir(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		worker.accountID, worker.mgr = id, desk
		sessions = append(sessions, &portfolios.Session{Profile: profiles.Profile{ID: id}, Desk: desk})
		r.clocks.byID.Store(id, worker)
		d := strategyx.DefaultStrategy(worker.cfgMgr.Get())
		d.Enabled = true
		d.Scope = strategyx.Scope{Type: "symbol", Symbols: scope}
		if err := defs.Save(d); err != nil {
			t.Fatal(err)
		}
		worker.reload() // 先于首次发现，尚未创建币种会话
		return worker
	}
	a := add("foreground", "btcusdt")
	b := add("background", "BTCUSDT", "ETHUSDT", "OUTUSDT")
	if got := r.protectedBookSymbols("futures", symbols); !reflect.DeepEqual(got,
		map[string][]string{"BTCUSDT": {"strategy"}, "ETHUSDT": {"strategy"}}) {
		t.Fatal("incomplete or duplicated union", got)
	}
	if got := r.visibleBookProtection("futures", symbols, a.accountID); !reflect.DeepEqual(got,
		map[string][]string{"BTCUSDT": {"strategy"}, "ETHUSDT": {"guard"}}) {
		t.Fatal("background account information leaked", got)
	}
	if err := a.stratStore.Delete(strategyx.DefaultStrategyID); err != nil {
		t.Fatal(err)
	}
	a.reload()
	if got := r.protectedBookSymbols("futures", symbols); len(got) != 2 {
		t.Fatal("one account unsubscribed another's strategy", got)
	}
	if err := b.stratStore.Delete(strategyx.DefaultStrategyID); err != nil {
		t.Fatal(err)
	}
	b.reload()
	if got := r.protectedBookSymbols("futures", symbols); len(got) != 0 {
		t.Fatal("last user did not release subscription", got)
	}
	r.epoch++ // 市场 A → B → A，名称相同但策略计划已过期
	if got := r.protectedBookSymbols("futures", symbols); len(got) != len(symbols) {
		t.Fatal("stale plan must not authorize reducing coverage", got)
	}
}

func TestBookProtectionSeparateFromTradeTriggers(t *testing.T) {
	r, engine, legacy, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	symbols := []string{"BTCUSDT", "ETHUSDT"}
	d := strategyx.DefaultStrategy(r.cfgMgr.Get())
	d.Enabled = true
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if p := r.clocks.plan.Load(); p == nil || !p.allBooks || len(p.subscriptions) != 0 {
		t.Fatal("universe-wide bar close spread rules must request books before discovery")
	}
	engine.SetUniverse([]model.SymbolMeta{{Symbol: symbols[0]}, {Symbol: symbols[1]}})
	d.EntryRules = []strategyx.EntryRule{{ID: "buy", Side: strategyx.SideLong,
		Trigger: &strategyx.Trigger{Type: strategyx.TriggerTrade}, WhenExpr: `changePct("1h") >= 20`}}
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	r.reload()
	p := r.clocks.plan.Load()
	if p.allBooks || len(p.books) != 0 || len(p.subscriptions) != len(symbols) {
		t.Fatalf("trade clock affected by book planning: %+v", p)
	}
	for _, sub := range p.subscriptions {
		if sub.Kind != strategyx.TriggerTrade {
			t.Fatal(sub)
		}
	}
	f := &feedRunner{mgr: legacy, clocks: &accountRunners{}}
	f.clocks.byID.Store("legacy", r)
	if got := f.protectedBookSymbols("futures", symbols); len(got) != len(symbols) {
		t.Fatal("legacy entry guard needs a book even without spread rules", got)
	}
}

func TestBookProtectionForFrozenExitOutsideEntryScope(t *testing.T) {
	const sym = "BTCUSDT"
	def := &strategyx.Strategy{ID: "retired", Timeframe: "1m", Name: "frozen",
		Exits: strategyx.ExitRules{OnSignalExpr: "spreadPct > 1"}}
	cs, err := strategyx.CompileFrozen(def)
	if err != nil {
		t.Fatal(err)
	}
	s := &liveSession{state: strategyx.NewState(sym), exitOnly: true, outsidePool: true,
		engine: strategyx.NewEngine(cs), def: cs.Def}
	r := &liveRunner{sessions: map[string]*liveSession{"retired|BTCUSDT": s}}
	r.installClocks(strategyRoute{universe: "futures"}, nil, nil)
	p := r.clocks.plan.Load()
	if !p.books[sym] || p.allBooks || len(p.subscriptions) != 0 {
		t.Fatalf("lost frozen exit book: %+v", p)
	}
	if _, ok := strategyExtras(model.Snapshot{})["spreadPct"]; ok {
		t.Fatal("missing real book became an executable zero")
	}
}
