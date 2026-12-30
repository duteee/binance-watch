package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
)

func TestConfigRejectsIncompleteFormsWithoutWriting(t *testing.T) {
	s, _, _ := newTestServer(t)
	path := filepath.Join(t.TempDir(), "config.json")
	m, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg = m
	cfg := m.Get()
	cfg.Market.ExcludeSymbols = []string{"BTC"}
	cfg.Risk.MaxGrossPct = 75
	if _, err := m.Update(cfg); err != nil {
		t.Fatal(err)
	}
	version := m.Version()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	get := httptest.NewRecorder()
	s.Echo().ServeHTTP(get, httptest.NewRequest("GET", "/api/config", nil))
	put := func(raw []byte) int {
		req := httptest.NewRequest("PUT", "/api/config", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, req)
		return rec.Code
	}
	for _, tc := range []struct {
		section, field string
		null           bool
	}{
		{"market", "", false}, {"scanner", "", true}, {"risk", "dailyLossLimitUsdt", false},
		{"risk", "maxGrossPct", true}, {"risk", "stopLossPct", false}, {"market", "excludeSymbols", false},
		{"market", "includeSymbols", true}, {"scanner", "alertVolumeRatio", false}, {"execution", "maxSlippageBps", false},
	} {
		var body map[string]any
		if err := json.Unmarshal(get.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if tc.field == "" {
			if tc.null {
				body[tc.section] = nil
			} else {
				delete(body, tc.section)
			}
		} else if tc.null {
			body[tc.section].(map[string]any)[tc.field] = nil
		} else {
			delete(body[tc.section].(map[string]any), tc.field)
		}
		b, _ := json.Marshal(body)
		if code := put(b); code != http.StatusBadRequest {
			t.Errorf("accepted %+v code=%d", tc, code)
		}
	}
	for _, key := range []string{"minQuoteVolume24h", "maxQuoteVolume24h", "maxSymbols"} {
		var body map[string]any
		if err := json.Unmarshal(get.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		body["market"].(map[string]any)[key] = -1
		b, _ := json.Marshal(body)
		if code := put(b); code != http.StatusBadRequest {
			t.Errorf("accepted negative %s code=%d", key, code)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || m.Version() != version {
		t.Fatal("invalid request wrote settings")
	}
	if code := put(get.Body.Bytes()); code != 200 || m.Version() != version+1 {
		t.Fatalf("GET/PUT failed: %d", code)
	}
}

func TestRadarSettingsRequireCompleteRulesAndCurrentEditor(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	revision := s.accounts.Active().Revision
	get := accountCall(t, s, "/api/config", "", "", 200)
	tag := get.Header().Get("ETag")
	version := s.cfg.Version()
	var body map[string]any
	if err := json.Unmarshal(get.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	sc := body["scanner"].(map[string]any)
	r := sc["radar"].(map[string]any)
	if len(r) != len(radarFields) {
		t.Fatal("required radar fields differ from GET", r)
	}
	updates, refreshes := 0, 0
	s.OnRadarUpdate = func() { updates++ }
	s.OnUniverseRefresh = func() { refreshes++ }
	put := func(authorized bool, want int) string {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(revisionHeader, revision)
		req.Header.Set("If-Match", tag)
		if authorized {
			req.Header.Set("Authorization", "Bearer test-controller")
		}
		w := httptest.NewRecorder()
		s.Echo().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("got %d want %d: %s", w.Code, want, w.Body)
		}
		return w.Header().Get("ETag")
	}
	put(false, http.StatusForbidden)
	for _, key := range radarFields {
		value := r[key]
		delete(r, key)
		put(true, http.StatusBadRequest)
		r[key] = nil
		put(true, http.StatusBadRequest)
		r[key] = value
	}
	sc["radar"] = nil
	put(true, http.StatusBadRequest)
	sc["radar"] = r
	r["volumeWindowSec"] = 9
	put(true, http.StatusBadRequest)
	r["volumeWindowSec"] = 120
	sc["alertVolumeRatio"] = 0
	put(true, http.StatusBadRequest)
	if updates != 0 || refreshes != 0 || s.cfg.Version() != version {
		t.Fatal("invalid changes took effect")
	}
	r["volumeEnabled"], r["spreadEnabled"], r["enabled"] = false, false, false
	r["dropCooldownSec"] = 45
	next := put(true, http.StatusOK)
	if next == "" || tag == next || updates != 1 || refreshes != 0 || s.limitsVersion.Load() != 0 {
		t.Fatal("radar change affected market/desk or did not update tag and rules")
	}
	delete(sc, "radar")
	sc["alertDrop5mPct"] = 0
	sc["alertVolumeRatio"] = 5
	put(true, http.StatusPreconditionFailed)
	tag = next
	put(true, http.StatusOK)
	got := s.cfg.Get().Scanner.Radar
	if got.Enabled || got.VolumeEnabled || got.SpreadEnabled || got.DropEnabled || !got.RiseEnabled ||
		got.VolumeWindowSec != 120 || got.DropCooldownSec != 45 || updates != 2 || refreshes != 0 {
		t.Fatalf("legacy client lost switches or settings: %+v updates=%d refreshes=%d", got, updates, refreshes)
	}
}

func TestRadarEditsSkipBrokerAndDoNotPublishFailedSave(t *testing.T) {
	s, cfg, _ := newTestServer(t)
	cfg.BindPermissions(func(c *config.Config) { c.Binance.LiveTrading = true })
	s.SetBroker(&snapshotBroker{balance: func() float64 {
		t.Fatal("radar change fetched account balance")
		return 0
	}})
	updates := 0
	s.OnRadarUpdate = func() { updates++ }
	s.OnUniverseRefresh = func() { t.Fatal("radar change requested discovery") }
	s.OnExecutionSwitch = func() { t.Fatal("radar change reset execution") }
	patch := publicConfig(cfg.Get())
	patch.Scanner.AlertChange1mPct += 1
	raw, _ := json.Marshal(patch)
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Echo().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || updates != 1 || rec.Header().Get("ETag") != settingsTag(cfg.Get()) {
		t.Fatal(rec.Code, rec.Body, updates)
	}
	m, err := config.Load(filepath.Join(t.TempDir(), "missing", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.cfg = m
	if _, err := s.applySettings(patch); err == nil || updates != 1 || m.Version() != 0 {
		t.Fatal("failed save was published", err, updates)
	}
}

type snapshotBroker struct {
	execution.DisabledBroker
	balance func() float64
}

func (b *snapshotBroker) Mode() string                                 { return "live" }
func (b *snapshotBroker) BalanceUSDT(context.Context) (float64, error) { return b.balance(), nil }

func TestSnapshotCannotStartInMiddleOfRoutingChange(t *testing.T) {
	s, _, _ := newTestServer(t)
	reads := 0
	s.SetBroker(&snapshotBroker{balance: func() float64 { reads++; return 11 }})
	s.changeMu.Lock()
	_, ok := s.terminalSnapshot(context.Background())
	s.changeMu.Unlock()
	if ok || reads != 0 {
		t.Fatalf("read old broker during switch: reads=%d", reads)
	}
}

func TestSnapshotDiscardsBalanceFromPreviousChannel(t *testing.T) {
	s, _, _ := newTestServer(t)
	started, release := make(chan struct{}), make(chan struct{})
	s.SetBroker(&snapshotBroker{balance: func() float64 { close(started); <-release; return 11 }})
	done := make(chan bool, 1)
	go func() { _, ok := s.terminalSnapshot(context.Background()); done <- ok }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("balance not requested")
	}
	if !s.changeMu.TryLock() {
		close(release)
		t.Fatal("network read held routing lock")
	}
	s.SetBroker(&snapshotBroker{balance: func() float64 { return 22 }})
	s.changeMu.Unlock()
	close(release)
	if <-done {
		t.Fatal("balance survived a broker replacement")
	}
	if frame, ok := s.terminalSnapshot(context.Background()); !ok || frame.Status.BalanceUSDT != 22 {
		t.Fatal("new channel not reflected")
	}
}
