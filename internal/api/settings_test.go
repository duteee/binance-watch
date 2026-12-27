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
