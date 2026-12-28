package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestLegacyRefusesAccountBoundCommands(t *testing.T) {
	s, _, _ := newTestServer(t)
	defer s.StopCommands()
	for _, path := range []string{"/api/positions/close-all", "/api/orders/manual", "/api/killswitch", "/api/backtests", "/api/accounts/backup"} {
		accountCall(t, s, path, `{"halted":true}`, "old-revision", 409)
	}
	if s.manager().RiskSnapshot().Halted {
		t.Fatal("blocked command affected the legacy ledger")
	}
	accountCall(t, s, "/api/killswitch", `{"halted":true}`, "", 200)
	if !s.manager().RiskSnapshot().Halted {
		t.Fatal("legacy command without a revision should continue to work")
	}
}

func TestLegacyControlsReportStorageFailure(t *testing.T) {
	s, cfg, _ := newTestServer(t)
	defer s.StopCommands()
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s.mgr = execution.NewManager(cfg.Get, market.NewEngine(), &execution.DisabledBroker{}, db.Account("legacy"), nil, nil)
	if _, err = db.SQL().Exec("CREATE TRIGGER fail_pause BEFORE INSERT ON snapshots BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	resp := accountCall(t, s, "/api/killswitch", `{"halted":true}`, "", 409)
	if !strings.Contains(resp.Body.String(), "保存失败") || s.mgr.RiskSnapshot().Locks["manual"] == "" {
		t.Fatal("lost pause or persistence warning", resp.Body)
	}
	resp = accountCall(t, s, "/api/positions/close-all", "{}", "", 409)
	var result struct {
		Closed *int
		Risk   execution.RiskSnapshot
	}
	if json.Unmarshal(resp.Body.Bytes(), &result) != nil || result.Closed == nil || result.Risk.Locks["emergency"] == "" || result.Risk.Locks["storage"] == "" {
		t.Fatal("lost emergency result", resp.Body)
	}
}

func TestAccountControlRejectsForeignFieldsAndNull(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	for path, body := range map[string]string{
		"/api/accounts/backup":                  "null",
		"/api/accounts/" + a.ID + "/test":       `{"enabled":true}`,
		"/api/accounts/" + a.ID + "/background": fmt.Sprintf(`{"enabled":true,"revision":%q,"confirm":"background-on-paper","keepLive":true}`, a.Revision),
		"/api/accounts/" + a.ID + "/pause":      fmt.Sprintf(`{"revision":%q,"confirm":"pause-paper","enabled":false}`, a.Revision),
		"/api/accounts":                         `{"mode":"paper","name":"off","capital":100,"enabled":true}`,
	} {
		accountCall(t, s, path, body, a.Revision, 400)
	}
	if s.accounts.Active().Background || a.Desk.Halted() {
		t.Fatal("malformed account command applied")
	}
}

func TestPauseDistinguishesRiskLocksAndReportsDurability(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	a.Desk.CloseAll(t.Context(), "emergency stop")
	p := accountByName(t, s, a.Name)
	if !p.Halted || p.ManuallyPaused || !p.EmergencyHalted || !s.Status(t.Context()).EmergencyHalted {
		t.Fatal("emergency stop missing or mistaken for manual pause")
	}
	accountCall(t, s, "/api/accounts/"+a.ID+"/pause", fmt.Sprintf(`{"revision":%q,"confirm":"pause-paper"}`, a.Revision), a.Revision, 200)
	if !accountByName(t, s, a.Name).ManuallyPaused || !s.Status(t.Context()).ManuallyPaused {
		t.Fatal("manual pause missing")
	}
	accountCall(t, s, "/api/killswitch", `{"halted":false,"mode":"paper"}`, a.Revision, 200)
	if accountByName(t, s, a.Name).EmergencyHalted || s.Status(t.Context()).EmergencyHalted {
		t.Fatal("emergency stop still displayed after resume")
	}
	if _, err := s.accounts.SQL().Exec(`CREATE TRIGGER reject_pause BEFORE UPDATE ON snapshots
	BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	resp := accountCall(t, s, "/api/killswitch", `{"halted":true}`, a.Revision, 409)
	if !strings.Contains(resp.Body.String(), "保存失败") || !s.Status(t.Context()).ManuallyPaused || !a.Desk.Halted() {
		t.Fatal("failed pause was acknowledged as durable or cleared the in-memory stop", resp.Body)
	}
	resp = accountCall(t, s, "/api/positions/close-all", `{"mode":"paper"}`, a.Revision, 409)
	if !strings.Contains(resp.Body.String(), "已尝试紧急退出") || a.Desk.RiskSnapshot().Locks["emergency"] == "" {
		t.Fatal("expected emergency attempts with a persistence warning", resp.Body)
	}
}

func TestConfigurationCompareAndSwap(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	resp := accountCall(t, s, "/api/config", "", "", 200)
	tag := resp.Header().Get("ETag")
	var cfg config.Config
	if tag == "" || json.Unmarshal(resp.Body.Bytes(), &cfg) != nil {
		t.Fatal("missing tagged config")
	}
	put := func(form config.Config) *httptest.ResponseRecorder {
		body, _ := json.Marshal(form)
		req := httptest.NewRequest("PUT", "/api/config", bytes.NewReader(body))
		req.Header.Set("If-Match", tag)
		req.Header.Set("Authorization", "Bearer test-controller")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(revisionHeader, a.Revision)
		w := httptest.NewRecorder()
		s.Echo().ServeHTTP(w, req)
		return w
	}
	old := cfg
	cfg.Risk.MaxOrderUSDT = 42
	ok := put(cfg)
	if next := ok.Header().Get("ETag"); ok.Code != 200 || next == "" || next == tag {
		t.Fatal(ok.Code, ok.Body, next)
	}
	old.Market.MaxSymbols++
	if stale := put(old); stale.Code != 412 {
		t.Fatal(stale.Code, stale.Body)
	}
	if a.Config(s.cfg.Get()).Risk.MaxOrderUSDT != 42 || s.cfg.Get().Market.MaxSymbols != cfg.Market.MaxSymbols {
		t.Fatal("stale settings changed a local or shared value")
	}
}

func TestStrategyDraftCannotReviveStoppedStrategy(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	def := strategyx.DefaultStrategy(s.cfg.Get())
	def.Enabled = true
	if err := a.Strategies.Create(def); err != nil {
		t.Fatal(err)
	}
	original := *def
	def.Enabled = false
	if err := a.Strategies.UpdateVersion(def); err != nil {
		t.Fatal(err)
	}
	put := func(original strategyx.Strategy, expected *bool, want int) {
		body, err := json.Marshal(struct {
			strategyx.Strategy
			Expected *bool `json:"expectedEnabled,omitempty"`
		}{original, expected})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("PUT", "/api/strategies/"+original.ID, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer test-controller")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(revisionHeader, a.Revision)
		w := httptest.NewRecorder()
		s.Echo().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	put(original, &original.Enabled, 409)
	put(original, nil, 409)
	original.Name += " stale edit"
	put(original, &original.Enabled, 409)
	put(original, nil, 409)
	if got, err := a.Strategies.Get(def.ID); err != nil || got.Enabled || got.Version != def.Version {
		t.Fatal("stale PUT re-enabled a strategy", err)
	}
	put(original, &def.Enabled, 409)
	original.SwitchRevision = def.SwitchRevision
	put(original, &def.Enabled, 200)
}

func TestSignalMarkersBelongToCurrentAccount(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	eng := s.engine.(*market.Engine)
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: 0.1}})
	now := time.Now()
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now})
	a.Signals.Mark(model.Signal{Symbol: sym, Type: "private rule", Universe: s.cfg.Get().Market.Universe}, now.Add(time.Hour))
	check := func(want string) {
		t.Helper()
		for _, path := range []string{"/api/symbols", "/api/snapshot"} {
			res := accountCall(t, s, path, "", "", 200)
			var rows []model.Snapshot
			var err error
			if path == "/api/snapshot" {
				var frame terminalFrame
				err = json.Unmarshal(res.Body.Bytes(), &frame)
				rows = frame.Symbols
			} else {
				err = json.Unmarshal(res.Body.Bytes(), &rows)
			}
			if err != nil || len(rows) != 1 || rows[0].SignalType != want || rows[0].InCooldown != (want != "") {
				t.Fatal(path, res.Body.String(), err)
			}
		}
	}
	check("private rule")
	accountCall(t, s, "/api/accounts", `{"name":"other","mode":"paper","capital":1000}`, a.Revision, 200)
	accountCall(t, s, "/api/accounts/"+a.ID+"/background", fmt.Sprintf(`{"revision":%q,"enabled":true,"confirm":"background-on-paper"}`, a.Revision), a.Revision, 200)
	other := accountByName(t, s, "other")
	rev := activateAccount(t, s, other.ID, "paper", a.Revision, 200)
	check("")
	activateAccount(t, s, a.ID, "paper", rev, 200)
	check("private rule")
}

type slowUpload struct {
	io.Reader
	started chan struct{}
	once    sync.Once
}

type responseLockProbe struct {
	http.ResponseWriter
	ready bool
	s     *Server
}

func (w *responseLockProbe) WriteHeader(code int) {
	w.ready = w.s.accountGate.TryLock()
	if w.ready {
		w.s.accountGate.Unlock()
	}
	w.ResponseWriter.WriteHeader(code)
}

func TestSlowDownloadDoesNotKeepAccountLock(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	req := httptest.NewRequest(http.MethodGet, "/api/backtests/jobs", nil)
	req.Header.Set("Authorization", "Bearer test-controller")
	rec := httptest.NewRecorder()
	probe := &responseLockProbe{ResponseWriter: rec, s: s}
	s.Echo().ServeHTTP(probe, req)
	if rec.Code != 200 || !probe.ready || rec.Header().Get(revisionHeader) != s.accounts.Active().Revision {
		t.Fatal("download locked selector or lost owner", rec.Code, probe.ready)
	}
}

func (b *slowUpload) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	return b.Reader.Read(p)
}

func TestPendingSwitchUploadDoesNotBlockPauseOrKeepItsOldRevision(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	a := s.accounts.Active()
	accountCall(t, s, "/api/accounts", `{"name":"B","mode":"paper","capital":1000}`, a.Revision, 200)
	b := accountByName(t, s, "B")
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	input := &slowUpload{Reader: reader, started: make(chan struct{})}
	r := httptest.NewRequest("POST", "/api/accounts/"+a.ID+"/background", input)
	r.Header.Set("Authorization", "Bearer test-controller")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(revisionHeader, a.Revision)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); s.Echo().ServeHTTP(rec, r) }()
	select {
	case <-input.started:
	case <-time.After(3 * time.Second):
		t.Fatal("upload did not start")
	}
	if !s.accountGate.TryLock() {
		t.Fatal("incomplete command locked every account")
	}
	s.accountGate.Unlock()
	accountCall(t, s, "/api/killswitch", `{"halted":true}`, a.Revision, 200)
	activateAccount(t, s, b.ID, "paper", a.Revision, 200)
	_, _ = fmt.Fprintf(writer, `{"revision":%q,"enabled":true,"confirm":"background-on-paper"}`, a.Revision)
	_ = writer.Close()
	<-done
	if rec.Code != 409 || s.accounts.Active().ID != b.ID || len(s.accounts.Running()) != 1 || s.accounts.Active().Desk.Halted() {
		t.Fatal("slow upload crossed the switch", rec.Code)
	}
}
