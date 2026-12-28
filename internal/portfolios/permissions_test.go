package portfolios

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/trading"
)

func TestRuntimePermissionsFollowAccountAcrossHandover(t *testing.T) {
	c, _, boot := portfolioFixture(t)
	var controlled bool
	auto := make(map[string]bool)
	c.Permissions = func(id string) config.Permissions {
		return config.Permissions{Controlled: controlled, AutoTrade: auto[id]}
	}
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Create("sim", trading.Demo, 0, "demo-key", "demo-secret"); err == nil {
		t.Fatal("accepted signed credentials without control authorization")
	}
	controlled = true
	if err := m.Create("sim", trading.Demo, 0, "demo-key", "demo-secret"); err != nil {
		t.Fatal(err)
	}
	if err := m.Create("real", trading.Live, 0, "live-key", "live-secret"); err == nil {
		t.Fatal("control authorization alone enabled live trading")
	}
	c.Binance.LiveTrading = true
	if err := m.Create("real", trading.Live, 0, "live-key", "live-secret"); err != nil {
		t.Fatal(err)
	}
	dir, err := m.List()
	if err != nil || !dir.Controlled || !dir.LiveAllowed || !dir.AutoTrade || !m.Active().Desk.View().Auto {
		t.Fatal("paper desk or service authorization incorrect", dir, err)
	}
	var demo, live string
	for _, a := range dir.Accounts {
		switch a.Name {
		case "sim":
			demo = a.ID
		case "real":
			live = a.ID
		}
	}
	if err := m.CanDisableLive(); err != nil {
		t.Fatal("inactive profile blocked revocation", err)
	}
	auto[live] = true
	if target := directoryRow(t, m, live); !target.AutoTrade || target.Running || directoryRow(t, m, demo).AutoTrade {
		t.Fatal("wrong permission preview for an inactive account")
	}
	if err := m.SetBackground(t.Context(), live, dir.Revision, "background-on-live", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Activate(t.Context(), demo, dir.Revision, "activate-demo"); err != nil {
		t.Fatal(err)
	}
	check := func(m *Manager) {
		t.Helper()
		dir, err := m.List()
		if err != nil || dir.ActiveID != demo || dir.AutoTrade != auto[demo] ||
			directoryRow(t, m, demo).AutoTrade != auto[demo] || directoryRow(t, m, live).AutoTrade != auto[live] ||
			m.Active().Desk.View().Auto != auto[demo] || runningDesk(t, m, live).Desk.View().Auto != auto[live] {
			t.Fatal("permission crossed accounts", dir, err)
		}
		if m.CanDisableLive() == nil {
			t.Fatal("background supervision lost live authorization")
		}
	}
	check(m)
	auto[demo], auto[live] = true, false
	check(m)
	m.Close()
	m, err = boot()
	if err != nil {
		t.Fatal(err)
	}
	check(m)
	if err := m.Activate(t.Context(), live, m.Active().Revision, "activate-live"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetBackground(t.Context(), live, m.Active().Revision, "background-off-live", false); err != nil {
		t.Fatal(err)
	}
	if m.CanDisableLive() == nil {
		t.Fatal("selected live desk lost authorization")
	}
	if err := m.Activate(t.Context(), demo, m.Active().Revision, "activate-demo"); err != nil {
		t.Fatal(err)
	}
	if err := m.CanDisableLive(); err != nil {
		t.Fatal("stopped live desk blocked revocation", err)
	}
}
