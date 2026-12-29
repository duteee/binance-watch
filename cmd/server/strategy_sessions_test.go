package main

import (
	"strings"
	"testing"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestStrategySnapshotAbsenceAndActualZero(t *testing.T) {
	eng := market.NewEngine()
	const sym = "BTCUSDT"
	now := time.Now()
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now})
	read := func() map[string]float64 {
		t.Helper()
		snap, ok := eng.Snapshot(sym, now, 1, nil, 0, nil)
		if !ok {
			t.Fatal("missing series")
		}
		return strategyExtras(snap)
	}
	if vals := read(); len(vals) != 0 {
		t.Fatalf("made up snapshot values: %v", vals)
	}
	eng.OnBook(sym, 100, 100)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, HasQuoteVolume24h: true, HasChange24h: true}})
	vals := read()
	for _, key := range []string{"spreadPct", "change24hPct", "quoteVolume24h"} {
		if n, ok := vals[key]; !ok || n != 0 {
			t.Fatalf("lost actual zero for %s: %v", key, vals)
		}
	}
}

func TestLivePrimaryGapRetainsElapsedTimeButNotIndicatorHistory(t *testing.T) {
	const sym = "BTCUSDT"
	st := strategyx.NewState(sym)
	st.ConfirmEntry(strategyx.SideLong, "entry", 0, 120, 100)
	st.Armed = &strategyx.ArmedState{RuleID: "reverse"}
	st.RuleLastIdx["entry"] = 0
	sess := &liveSession{state: st, def: &strategyx.Strategy{Timeframe: "1m"},
		candles: []model.Candle{{TS: 60, Close: 100}, {TS: 120, Close: 100}}}
	r := &liveRunner{}
	r.pollNewBarsBefore(sess, sym, 300, map[strategyx.SeriesKey][]model.Candle{
		{Symbol: sym, Timeframe: "1m"}: {{TS: 240, Close: 120}},
	})
	if len(sess.candles) != 1 || sess.candles[0].TS != 240 || st.Armed != nil || st.Position.EntryIdx != -3 || st.RuleLastIdx["entry"] != -3 {
		t.Fatalf("gap retained stale data or changed position age: %+v %+v", sess.candles, st)
	}
}

func TestFundingExitRestrictsEntriesToVerifiedPerpetuals(t *testing.T) {
	r, eng, _, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	eng.SetUniverse([]model.SymbolMeta{
		{Symbol: "A", ContractType: "PERPETUAL"},
		{Symbol: "B", ContractType: "CURRENT_QUARTER"},
		{Symbol: "C"},
		{Symbol: "D", ContractType: "PERPETUAL", ExitOnly: true},
	})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.Exits.Trigger = &strategyx.Trigger{Type: strategyx.TriggerFunding}
	for _, scope := range []strategyx.Scope{{Type: "pool"}, {Type: "symbol", Symbols: []string{"A", "B", "C", "D"}}} {
		def.Scope = scope
		if got := r.scopeSymbols(def); len(got) != 1 || got[0] != "A" {
			t.Fatalf("funding exit unavailable: %v", got)
		}
	}
	if snap, ok := eng.EventSnapshot("A"); !ok || !def.SupportsContract(snap.ContractType) {
		t.Fatalf("lost contract type in event snapshot: %+v", snap)
	}
	def.Exits.Trigger = nil
	if got := r.scopeSymbols(def); len(got) != 3 {
		t.Fatalf("non-funding rules unexpectedly filtered: %v", got)
	}
}

func TestWaitingRulesStayWithOriginalSession(t *testing.T) {
	r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.Enabled = true
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"btcusdt"}}
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	r.reload()
	key := def.ID + "|" + sym
	st := r.sessions[key].state
	st.Armed = &strategyx.ArmedState{RuleID: def.EntryRules[0].ID, StageName: "回踩", StageIdx: 1, StageCount: 3, ExpireIdx: 6}
	st.LastEvalIdx = 3
	if targets := r.ActiveTargets(); len(targets) != 1 || !strings.Contains(targets[0].Reason, "确认 2/3 · 回踩 · 余 3 根") {
		t.Fatalf("unexpected observation: %+v", targets)
	}
	other := strategyx.NewState(sym)
	other.ConfirmEntry(strategyx.SideLong, "entry", 1, 20, 100)
	r.sessions["other"] = &liveSession{universe: "spot", state: other, def: def}
	r.OnPositionClosed(sym)
	if st.Armed == nil || other.Position == nil {
		t.Fatal("unrelated close cleared another session")
	}
	r.reload()
	if r.sessions[key].state.Armed == nil {
		t.Fatal("reload lost observation for unchanged rule")
	}
	def.EntryRules[0].CooldownMin++
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if r.sessions[key].state.Armed != nil {
		t.Fatal("reused old observation after rule edit")
	}
	if symbols := r.scopeSymbols(&strategyx.Strategy{Scope: strategyx.Scope{Type: "symbol"}}); len(symbols) > 0 {
		t.Fatalf("empty scope leaked: %v", symbols)
	}
}
