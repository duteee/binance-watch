package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

func TestRadarHistoryAfterFrontendAbsence(t *testing.T) {
	s, manager, _ := newTestServer(t)
	get := func(path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Fatalf("%s got %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}
	get("/api/radar", 503)
	u := manager.Get().Market.Universe
	other := "spot"
	if u == other {
		other = "futures"
	}
	log := store.NewRadarLog(t.TempDir())
	defer log.Close()
	s.SetRadarLog(log)
	log.Record(model.RadarEvent{Universe: other, Symbol: "OTHERUSDT"})
	e := s.engine.(*market.Engine)
	symbol := "TESTUSDT"
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: symbol}}, u, config.ScannerConfig{AlertChange1mPct: 3, AlertDrop5mPct: 4}, log.Record)
	now := time.Now()
	e.SeedPoint(symbol, model.Point{TS: now.Add(-6 * time.Minute), Price: 100})
	for i, p := range []float64{104, 95, 100} {
		e.OnTick(model.Tick{Symbol: symbol, TS: now.Add(time.Duration(i) * time.Millisecond), Price: p})
	}

	// First client arrives after both alerts have cleared.
	get("/api/radar?universe="+other, 409)
	for _, n := range []int{1, 2, 2} {
		path := "/api/radar?universe=" + u
		if n == 1 {
			path += "&limit=1"
		}
		rec := get(path, 200)
		var got struct {
			Universe     string             `json:"universe"`
			Events       []model.RadarEvent `json:"events"`
			StorageError bool               `json:"storageError"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if rec.Header().Get("Cache-Control") != "no-store" || got.Universe != u || got.StorageError ||
			len(got.Events) != n || got.Events[0].Price != 95 || got.Events[0].Tags[0] != "5m急跌" {
			t.Fatal(rec.Body.String())
		}
		get("/api/symbols", 200)
	}
}
