package main

import (
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func settledWorkflow(onExit string) *strategyx.Strategy {
	d := marketDefinition("true")
	d.Sources = nil
	d.Activation = &strategyx.ActivationConfig{Permanent: true, FirstSide: strategyx.SideLong, WhenExpr: "close > open"}
	d.Workflow = &strategyx.Workflow{
		Initial: "waiting", States: []string{"waiting", "bought", "flat"}, OnExit: onExit,
		Routes: []strategyx.WorkflowRoute{{RuleID: "long", From: []string{"waiting"}, To: "bought"}},
	}
	return d
}

func TestSettledMemoryRapidRoundTripDoesNotLoseFirstFill(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	r, eng, _, lib := setupTestRunner(t, br)
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, StepSize: .001, TickSize: .01}})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: time.Now()})
	d := settledWorkflow("flat")
	if err := lib.Save(d); err != nil {
		t.Fatal(err)
	}
	g := &accountRunners{hub: r.hub}
	g.byID.Store("legacy", r)
	var closes []model.StrategyClose
	mgr := execution.NewManager(r.cfgMgr.Get, eng, br, r.st, nil, func(kind string, data any) {
		if kind == "strategyPositionClosed" {
			closes = append(closes, data.(model.StrategyClose))
		}
		g.emit("legacy", kind, data)
	})
	r.mgr = mgr
	r.reload()
	s := r.sessions[d.ID+"|"+sym]
	policy, err := strategyx.FreezePolicy(s.def, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{StrategyID: d.ID, StrategyVersion: s.def.Version, RuleID: "long", Symbol: sym,
		Universe: s.universe, Side: "LONG", Price: 100, ExitPolicy: policy}
	open := func() {
		t.Helper()
		if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
			t.Fatal(err)
		}
	}
	open()
	if _, _, err := mgr.ExitPosition(t.Context(), execution.ExitRequest{Symbol: sym, Fraction: .5}); err != nil {
		t.Fatal(err)
	}
	if len(closes) != 0 {
		t.Fatal("partial reduction advanced the workflow")
	}
	if _, _, err := mgr.ClosePosition(t.Context(), sym, "manual"); err != nil {
		t.Fatal(err)
	}
	if len(closes) != 1 || s.state.Memory.FirstFilled || len(mgr.Positions()) != 0 {
		t.Fatal("wanted both fills to settle before the runner first sees the position")
	}
	r.attachRecentFills()
	m := s.state.Memory
	if !m.FirstFilled || !m.PermanentActive || m.Current != "flat" || m.ChangedAtMS != closes[0].At.UnixMilli() ||
		s.state.Position != nil || s.memory.saved.Memory != m || s.memory.saved.EntryID != "" {
		t.Fatalf("lost completed round trip: %+v", s.memory.saved)
	}

	open()
	r.attachRecentFills()
	if s.state.Position == nil || s.state.Memory.Current != "bought" {
		t.Fatal("missing replacement entry")
	}
	r.queueStrategyClose(closes[0])
	r.flushSettledMemory()
	if s.state.Position == nil || s.state.Memory.Current != "bought" {
		t.Fatal("late close erased the replacement")
	}
	if _, _, err := mgr.ClosePosition(t.Context(), sym, "manual"); err != nil {
		t.Fatal(err)
	}
	s.state.Armed = &strategyx.ArmedState{RuleID: "long"}
	r.attachRecentFills()
	if s.state.Armed == nil || s.state.Memory.Current != "flat" {
		t.Fatal("normal positionClosed callback was replayed")
	}
}

func TestSettledMemoryBackgroundRoundTripIsScoped(t *testing.T) {
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	base, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	dir := t.TempDir()
	g := &accountRunners{}
	build := func(account string) (*liveRunner, *strategyx.SQLiteStore) {
		t.Helper()
		lib, err := strategyx.NewSQLiteStore(db.SQL(), dir, account)
		if err != nil {
			t.Fatal(err)
		}
		r := newLiveRunner(eng, mgr, nil, nil, nil, base.cfgMgr, lib)
		r.accountID = account
		g.byID.Store(account, r)
		return r, lib
	}
	a, lib := build("a")
	d := settledWorkflow("")
	if err := lib.Create(d); err != nil {
		t.Fatal(err)
	}
	b, other := build("b")
	copy, err := other.Get(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	copy.Enabled = true
	if err := other.Save(copy); err != nil {
		t.Fatal(err)
	}
	key := strategyx.MemoryKey{StrategyID: d.ID, Universe: "spot", Symbol: sym, Version: d.Version, Revision: d.SwitchRevision}
	before := strategyx.MemoryCheckpoint{
		Memory:  strategyx.WorkflowMemory{PermanentActive: true, ActivatedPrice: 120, ActivatedAt: 60},
		LastBar: 60, LastClose: 120, Cooldowns: map[string]int64{"long": 120000},
	}
	if err := lib.SaveStrategyMemory(t.Context(), map[strategyx.MemoryKey]strategyx.MemoryCheckpoint{key: before}); err != nil {
		t.Fatal(err)
	}
	policy, err := strategyx.FreezePolicy(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := model.Position{StrategyID: d.ID, StrategyVersion: d.Version, Universe: "spot", Symbol: sym, RuleID: "long",
		Side: "LONG", EntryClientID: "late", EntryPrice: 120, EntryTS: time.Unix(122, 0), ExitPolicy: policy}
	// The desk can finish an original-ID lookup before the runner starts,
	// or after its market subscription and journal writer have stopped.
	g.emit("a", "strategyPositionClosed", model.StrategyClose{Position: p, At: time.Unix(130, 0)})
	a.flushSettledMemory()
	a.reload()
	b.reload()
	a.drainSettledMemory()
	b.drainSettledMemory()
	if got, err := other.LoadStrategyMemory(); err != nil || len(got) != 0 {
		t.Fatalf("account B observed A's close: %+v, %v", got, err)
	}
	if a.sessions[d.ID+"|"+sym].state.Memory.FirstFilled {
		t.Fatal("spot close advanced the futures workflow")
	}
	want := before
	want.Memory.FirstFilled, want.Memory.Current, want.Memory.ChangedAtMS = true, "bought", 130000
	got, err := lib.LoadStrategyMemory()
	if err != nil || len(got) != 1 || !got[key].Equal(want) {
		t.Fatalf("lost original route, cooldown or clock: %+v, %v", got, err)
	}
	if err := base.cfgMgr.SetUniverseRuntime("spot"); err != nil {
		t.Fatal(err)
	}
	restarted, _ := build("a")
	restarted.reload()
	s := restarted.sessions[d.ID+"|"+sym]
	if s.state.Position != nil || s.state.Memory != want.Memory {
		t.Fatalf("restart changed the closed position: %+v", s.state.Memory)
	}
	for _, enabled := range []bool{false, true} {
		d.Enabled = enabled
		if err := lib.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	restarted.reload()
	g.emit("a", "strategyPositionClosed", model.StrategyClose{Position: p, At: time.Unix(140, 0)})
	restarted.drainSettledMemory()
	if got, err := lib.LoadStrategyMemory(); err != nil || len(got) != 0 || restarted.sessions[d.ID+"|"+sym].state.Memory.FirstFilled {
		t.Fatalf("previous switch advanced the new run: %+v, %v", got, err)
	}
}
