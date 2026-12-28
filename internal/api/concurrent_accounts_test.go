package api

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/trading"
)

func TestSwitchRequiresCurrentLiveBackgroundConsent(t *testing.T) {
	// No market, signed requests, workers or real credentials in this fixture.
	s := accountServer(t, t.TempDir(), true)
	paper := s.accounts.Active()
	accountCall(t, s, "/api/accounts", `{"name":"signed","mode":"live","apiKey":"fixture-public-1","apiSecret":"fixture-private-1","confirm":"live-create"}`, paper.Revision, 200)
	live := accountByName(t, s, "signed")
	rev := activateAccount(t, s, live.ID, "live", paper.Revision, 200)
	keep := fmt.Sprintf(`{"revision":%q,"confirm":"activate-paper","keepLive":true}`, rev)
	switchURL := "/api/accounts/" + paper.ID + "/activate"
	accountCall(t, s, switchURL, keep, rev, 409)
	accountCall(t, s, "/api/accounts/"+live.ID+"/background", fmt.Sprintf(`{"revision":%q,"confirm":"background-on-live","enabled":true}`, rev), rev, 200)
	activateAccount(t, s, paper.ID, "paper", rev, 409)
	if s.accounts.Active().ID != live.ID {
		t.Fatal("switched without consent to leave the live account running")
	}
	accountCall(t, s, switchURL, keep, rev, 200)
	if s.accounts.Active().ID != paper.ID || len(s.accounts.Running()) != 2 || !accountByName(t, s, "signed").Running {
		t.Fatal("confirmed switch did not retain the live worker")
	}
}

func TestBackgroundControlsAndScopedLimits(t *testing.T) {
	dir := t.TempDir()
	s := accountServer(t, dir, false)
	a := s.accounts.Active()
	rev := a.Revision
	accountCall(t, s, "/api/accounts", `{"name":"parallel","mode":"paper","capital":8765}`, rev, 200)
	b := accountByName(t, s, "parallel")
	url := func(id, suffix string) string { return "/api/accounts/" + id + "/" + suffix }
	toggle := func(id, revision string, on bool, want int) {
		t.Helper()
		action := "off"
		if on {
			action = "on"
		}
		body := fmt.Sprintf(`{"enabled":%t,"revision":%q,"confirm":"background-%s-paper"}`, on, revision, action)
		accountCall(t, s, url(id, "background"), body, revision, want)
	}
	bad := fmt.Sprintf(`{"enabled":true,"revision":%q,"confirm":"background-on-live"}`, rev)
	accountCall(t, s, url(b.ID, "background"), bad, "unauthorized", 403)
	accountCall(t, s, url(b.ID, "background"), bad, rev, 409)
	accountCall(t, s, url(b.ID, "background"), "{}", rev, 400)
	if len(s.accounts.Running()) != 1 {
		t.Fatal("started before explicit approval")
	}
	toggle(a.ID, rev, true, 200)
	toggle(b.ID, rev, true, 200)
	toggle(b.ID, rev, true, 200)
	got := accountByName(t, s, "parallel")
	if !got.Background || !got.Running || got.Halted || len(s.accounts.Running()) != 2 || s.accounts.Active().ID != a.ID || s.accounts.Active().Revision != rev {
		t.Fatal("foreground or background incorrect", got)
	}
	pause := fmt.Sprintf(`{"revision":%q,"confirm":"pause-paper"}`, rev)
	accountCall(t, s, url(b.ID, "pause"), pause, rev, 200)
	if !accountByName(t, s, "parallel").Halted || a.Desk.Halted() {
		t.Fatal("wrong desk paused")
	}
	accountCall(t, s, url(b.ID, "archive"), `{"confirm":"archive"}`, rev, 409)
	accountCall(t, s, url(a.ID, "pause"), `{"confirm":"pause-live"}`, rev, 409)

	defaults := s.cfg.Get()
	marketVersion, refreshes := s.cfg.Version(), 0
	s.OnUniverseRefresh = func() { refreshes++ }
	patch := publicConfig(defaults)
	patch.Risk.MaxOpenPositions = 3
	patch.Risk.DailyLossLimitUSDT = 77
	patch.Execution.MaxSlippageBps = 42
	if _, err := s.applySettings(patch); err != nil {
		t.Fatal(err)
	}
	if s.cfg.Get().Risk != defaults.Risk || s.cfg.Get().Execution != defaults.Execution {
		t.Fatal("overwrote global policy")
	}
	if s.cfg.Version() != marketVersion || refreshes != 0 {
		t.Fatal("account-only edit triggered shared market reload")
	}
	if st := s.Status(t.Context()); st.MaxOpenPositions != 3 || st.DailyLossLimit != 77 {
		t.Fatal("policy missing from status")
	}
	statuses, ok := s.MonitoringAccounts()
	if !ok || len(statuses) != 2 {
		t.Fatal("incomplete monitoring")
	}
	for _, st := range statuses {
		if st.AccountID == a.ID && st.MaxOpenPositions != 3 || st.AccountID == b.ID && st.MaxOpenPositions != defaults.Risk.MaxOpenPositions {
			t.Fatal("cross-account alert limits")
		}
	}
	badPatch := patch
	badPatch.Risk.MaxOpenPositions = 0
	if _, err := s.applySettings(badPatch); err == nil {
		t.Fatal("invalid limits accepted")
	}
	badPatch = patch
	badPatch.Risk.MaxOpenPositions = 9
	badPatch.Market.MaxSymbols = -1
	if _, err := s.applySettings(badPatch); err == nil {
		t.Fatal("bad shared settings accepted")
	}
	if st := s.Status(t.Context()); st.MaxOpenPositions != 3 {
		t.Fatal("failed update became visible")
	}

	patch.Market.MaxSymbols++
	patch.Risk.MaxOrderUSDT++
	if _, err := s.applySettings(patch); err != nil || refreshes != 1 || s.cfg.Get().Market.MaxSymbols != patch.Market.MaxSymbols {
		t.Fatal("combined market and local edit did not refresh exactly once", err)
	}
	newRev := activateAccount(t, s, b.ID, "paper", rev, 200)
	toggle(a.ID, rev, false, 409)
	accountCall(t, s, url(a.ID, "pause"), pause, rev, 409)
	readConfig := func() config.Config {
		t.Helper()
		var c config.Config
		if err := json.Unmarshal(accountCall(t, s, "/api/config", "", "", 200).Body.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if cur := readConfig(); cur.Risk.MaxOpenPositions != defaults.Risk.MaxOpenPositions || cur.Execution.MaxSlippageBps != defaults.Execution.MaxSlippageBps || cur.Risk.CapitalUSDT != 8765 {
		t.Fatal("B inherited A's settings")
	}
	accountCall(t, s, "/api/backtests/jobs", "", "", 200)
	req := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "background-pending", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	if _, err := a.Desk.P2P(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	toggle(a.ID, newRev, false, 409)
	if len(s.accounts.Running()) != 2 {
		t.Fatal("stranded background escrow")
	}
	// Existing background sessions can be reselected without requiring a flat ledger.
	back := activateAccount(t, s, a.ID, "paper", newRev, 200)
	if s.accounts.Active().Desk != a.Desk || back == rev || s.accounts.Active().Desk.Halted() {
		t.Fatal("session restarted or stale revision reused")
	}
	if _, err := a.Desk.P2P(t.Context(), trading.P2PRequest{Mode: "paper", Action: "CANCEL", ID: req.RequestID}); err != nil {
		t.Fatal(err)
	}
	s.StopCommands()
	s.accounts.Close()
	if err := s.accounts.SQL().Close(); err != nil {
		t.Fatal(err)
	}
	s = accountServer(t, dir, false)
	if len(s.accounts.Running()) != 2 || !accountByName(t, s, "parallel").Halted {
		t.Fatal("restart lost background state or risk lock")
	}
	if got := readConfig(); got.Risk != patch.Risk || got.Execution != patch.Execution {
		t.Fatal("restart lost account limits")
	}
	toggle(b.ID, s.accounts.Active().Revision, false, 200)
	if accountByName(t, s, "parallel").Running || len(s.accounts.Running()) != 1 {
		t.Fatal("background worker left behind")
	}
	if persisted, err := config.Load(filepath.Join(dir, "config.json")); err != nil || persisted.Get().Risk != defaults.Risk {
		t.Fatal("leaked local limits into config file", err)
	}
}
