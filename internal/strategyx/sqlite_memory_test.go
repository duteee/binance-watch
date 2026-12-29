package strategyx

import (
	"testing"

	"binance-trader/internal/config"
)

func TestMemoryStoreIsolatesActivationAndAccount(t *testing.T) {
	dir := t.TempDir()
	db := openStrategyDB(t, dir)
	a := openLibrary(t, db, dir, "a")
	b := openLibrary(t, db, dir, "b")
	def := DefaultStrategy(config.Default())
	def.Enabled = true
	if err := a.Create(def); err != nil {
		t.Fatal(err)
	}
	other := requireDefinition(t, b, def.ID, def.Version, false)
	other.Enabled = true
	if err := b.Save(other); err != nil {
		t.Fatal(err)
	}
	key := MemoryKey{StrategyID: def.ID, Universe: "futures", Symbol: "BTCUSDT", Version: def.Version, Revision: def.SwitchRevision}
	alternate := key
	alternate.Universe = "spot"
	want := map[MemoryKey]MemoryCheckpoint{
		key:       {Memory: WorkflowMemory{Current: "done", FirstFilled: true}, EntryID: "actual", LastBar: 61},
		alternate: {Memory: WorkflowMemory{Current: "waiting"}, LastBar: 121},
	}
	if err := a.SaveStrategyMemory(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if got, err := b.LoadStrategyMemory(); err != nil || len(got) != 0 {
		t.Fatalf("account b inherited a: %v, %v", got, err)
	}
	if got, err := openLibrary(t, db, dir, "a").LoadStrategyMemory(); err != nil || len(got) != 2 || !got[key].Equal(want[key]) || !got[alternate].Equal(want[alternate]) {
		t.Fatalf("restart changed per-market state: %v, %v", got, err)
	}
	for _, enabled := range []bool{false, true} {
		def.Enabled = enabled
		if err := a.Save(def); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.SaveStrategyMemory(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if got, err := a.LoadStrategyMemory(); err != nil || len(got) != 0 {
		t.Fatalf("stale flush after stop/start: %v, %v", got, err)
	}
	other.Enabled = false
	if err := b.Save(other); err != nil {
		t.Fatal(err)
	}
	key.Revision = def.SwitchRevision
	want[key] = MemoryCheckpoint{Memory: WorkflowMemory{PermanentActive: true}}
	if err := a.SaveStrategyMemory(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(def.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Create(def); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveStrategyMemory(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if got, err := a.LoadStrategyMemory(); err != nil || len(got) != 0 {
		t.Fatalf("recreated strategy inherited state: %v, %v", got, err)
	}
}
