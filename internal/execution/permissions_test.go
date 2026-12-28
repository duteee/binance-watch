package execution

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestLegacyRuntimePermissionBeforeDispatch(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	perm := config.Permissions{Controlled: true}
	c := m.cfg()
	c.Permissions = func(id string) config.Permissions {
		if id != "legacy" {
			t.Fatal("incorrect legacy account", id)
		}
		return perm
	}
	m.cfg = func() config.Config { return c }
	wire := safetyResponse(m, "futures", `{"symbol":"REVIEWUSDT","orderId":1,"status":"FILLED","executedQty":"10","avgPrice":"100"}`)
	open := func() error {
		_, err := m.OpenFromSignalWithSize(t.Context(), sig, 1000)
		return err
	}
	if err := open(); err == nil || wire.posts != 0 {
		t.Fatal("legacy broker used the startup permission")
	}
	perm.AutoTrade = true
	m.onEvent = func(kind string, value any) {
		if a, ok := value.(model.Activity); ok && a.Status == "SUBMITTING" {
			perm.AutoTrade = false
		}
	}
	if err := open(); err == nil || perm.AutoTrade || wire.posts != 0 || len(m.pending) != 0 || m.Halted() {
		t.Fatal("late revocation left a pending order or reached the exchange", err)
	}
	m.onEvent = nil
	perm.AutoTrade = true
	if err := open(); err != nil || wire.posts != 1 || len(m.Positions()) != 1 {
		t.Fatal("re-enabled broker did not accept the next signal", err)
	}
}
