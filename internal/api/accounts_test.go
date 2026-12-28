package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/control"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/store"
	"binance-trader/internal/trading"
)

// No feeds, runners, or real keys. Exercise the same handlers, middleware,
// SQLite journals, strategy store and account lifecycle used by the server.
func accountServer(t *testing.T, dir string, live bool) *Server {
	t.Helper()
	return accountServerWithToken(t, dir, live, "test-controller")
}

func accountServerWithToken(t *testing.T, dir string, live bool, token string) *Server {
	t.Helper()
	for _, k := range []string{"BT_EXEC_MODE", "BT_AUTO_TRADE", "BT_MASTER_KEY", "BT_UNIVERSE", "BINANCE_API_KEY", "BINANCE_API_SECRET", "BINANCE_DEMO_API_KEY", "BINANCE_DEMO_API_SECRET"} {
		t.Setenv(k, "")
	}
	t.Setenv("BT_CONTROL_TOKEN", token)
	t.Setenv("BT_EXEC_MODE", "paper")
	path := filepath.Join(dir, "config.json")
	body := fmt.Sprintf(`{"execution":{"mode":"paper"},"binance":{"multiMarket":true,"liveTrading":%t}}`, live)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	auth, err := control.Open(db.SQL())
	if err != nil {
		t.Fatal(err)
	}
	cfg.BindPermissions(auth.Apply)
	m, err := portfolios.Open(db, dir, filepath.Join(dir, "strategies"), cfg.Get, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := NewServer(cfg, market.NewEngine(), nil, nil, NewHub(), &execution.DisabledBroker{})
	srv.SetControl(auth, live)
	if err = srv.SetAccounts(m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.StopCommands)
	return srv
}

func accountCall(t *testing.T, s *Server, path, body, rev string, want int) *httptest.ResponseRecorder {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = "127.0.0.1:9001"
	req.Header.Set("Content-Type", "application/json")
	if rev != "unauthorized" {
		req.Header.Set("Authorization", "Bearer test-controller")
	}
	req.Header.Set(revisionHeader, rev)
	rec := httptest.NewRecorder()
	s.Echo().ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s got %d want %d %s", method, path, rec.Code, want, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "fixture-private-") || strings.Contains(rec.Body.String(), "fixture-public-") {
		t.Fatal("credentials leaked")
	}
	return rec
}

func accountByName(t *testing.T, s *Server, name string) portfolios.AccountInfo {
	t.Helper()
	r := accountCall(t, s, "/api/accounts", "", "", 200)
	var d portfolios.Directory
	if err := json.Unmarshal(r.Body.Bytes(), &d); err != nil || d.Revision == "" || d.Revision != r.Header().Get(revisionHeader) || d.ActiveID != s.accounts.Active().ID {
		t.Fatal("inconsistent directory", err)
	}
	for _, a := range d.Accounts {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("missing profile %q", name)
	return portfolios.AccountInfo{}
}

func activateAccount(t *testing.T, s *Server, id, mode, rev string, want int) string {
	t.Helper()
	r := accountCall(t, s, "/api/accounts/"+id+"/activate", fmt.Sprintf(`{"confirm":"activate-%s","revision":"%s"}`, mode, rev), rev, want)
	return r.Header().Get(revisionHeader)
}

func TestAccountLifecycleAndStaleCommands(t *testing.T) {
	dir := t.TempDir()
	s := accountServer(t, dir, false)
	first := s.accounts.Active()
	create := `{"name":"test-paper","mode":"paper","capital":1234}`
	accountCall(t, s, "/api/accounts", create, "unauthorized", 403)
	accountCall(t, s, "/api/accounts", create, "", 409)
	accountCall(t, s, "/api/accounts", create, first.Revision, 200)
	acct := accountByName(t, s, "test-paper")
	path := "/api/accounts/" + acct.ID
	accountCall(t, s, path+"/test", "{}", first.Revision, 200)
	if err := first.Journal.AppendSignal(model.Signal{Symbol: "OLDONLY"}); err != nil {
		t.Fatal(err)
	}
	jobs := s.currentBacktests()
	jobID := strings.Repeat("a", 32)
	ctx, job, err := jobs.start(t.Context(), backtestInfo{ID: jobID, Name: "before"})
	if err != nil {
		t.Fatal(err)
	}
	activateAccount(t, s, acct.ID, "demo", first.Revision, 409)
	rev := activateAccount(t, s, acct.ID, "paper", first.Revision, 200)
	if rev == first.Revision || rev == "" || s.accounts.Active().Desk.Cash() != 1234 {
		t.Fatal("wrong active session or capital")
	}
	jobs.finish(ctx, job, []byte(`{"old":true}`), "")
	accountCall(t, s, "/api/backtests/jobs/"+jobID, "", "", 404)
	for _, p := range []string{"/api/accounts/backup", "/api/killswitch", "/api/orders/manual", "/api/backtests", "/api/backtests/jobs/" + jobID + "/cancel"} {
		accountCall(t, s, p, "{}", first.Revision, 409)
	}
	if strings.Contains(accountCall(t, s, "/api/signals", "", "", 200).Body.String(), "OLDONLY") {
		t.Fatal("leaked old journal")
	}
	accountCall(t, s, path+"/rename", `{"name":"renamed"}`, rev, 200)
	accountCall(t, s, path+"/archive", `{"confirm":"archive"}`, rev, 409)
	var status model.Status
	if err := json.Unmarshal(accountCall(t, s, "/api/status", "", "", 200).Body.Bytes(), &status); err != nil || status.AccountName != "renamed" || status.AccountID != acct.ID || status.AccountRevision != rev || status.BalanceUSDT != 1234 {
		t.Fatal("status did not switch", err)
	}
	accountCall(t, s, "/api/accounts/backup", "{}", rev, 200)
	if files, _ := filepath.Glob(filepath.Join(dir, "backups", "trader-*.sqlite3")); len(files) != 1 {
		t.Fatal("missing verified backup")
	}
	s.StopCommands()
	s.accounts.Close()
	if err := s.accounts.SQL().Close(); err != nil {
		t.Fatal(err)
	}
	s = accountServer(t, dir, false)
	now := s.accounts.Active()
	if now.ID != acct.ID || now.Revision == rev || now.Desk.Cash() != 1234 {
		t.Fatal("restart lost selection or accepted old capabilities")
	}
	rev = activateAccount(t, s, first.ID, "paper", now.Revision, 200)
	if !strings.Contains(accountCall(t, s, "/api/signals", "", "", 200).Body.String(), "OLDONLY") {
		t.Fatal("lost old journal")
	}
	accountCall(t, s, "/api/backtests/jobs/"+jobID, "", "", 200)
	accountCall(t, s, path+"/archive", `{"confirm":"archive"}`, rev, 200)
	if a := accountByName(t, s, "renamed"); !a.Archived || a.Available {
		t.Fatal("archive not enforced")
	}
	activateAccount(t, s, acct.ID, "paper", rev, 409)
}

func TestAccountSwitchRechecksAfterDrain(t *testing.T) {
	s := accountServer(t, t.TempDir(), false)
	m := s.accounts
	prev := m.Active()
	if err := m.Create("new", "paper", 100, "", ""); err != nil {
		t.Fatal(err)
	}
	acct := accountByName(t, s, "new")
	req := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "drain-escrow-001", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	starts := 0
	m.Start(func(cur *portfolios.Session) func() {
		starts++
		return func() {
			if starts == 1 {
				if _, err := cur.Desk.P2P(t.Context(), req); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	activateAccount(t, s, acct.ID, "paper", prev.Revision, 409)
	if starts != 2 || m.Active() != prev {
		t.Fatal("old session not resumed after a late order")
	}
	activateAccount(t, s, acct.ID, "paper", prev.Revision, 409)
	if starts != 2 {
		t.Fatal("must refuse before drain while exposure exists")
	}
	if _, err := prev.Desk.P2P(t.Context(), trading.P2PRequest{Mode: "paper", Action: "CANCEL", ID: req.RequestID}); err != nil {
		t.Fatal(err)
	}
	activateAccount(t, s, acct.ID, "paper", prev.Revision, 200)
	if starts != 3 || m.Active().ID != acct.ID {
		t.Fatal("next runner not started")
	}
}

func TestAccountBrowser(t *testing.T) {
	if os.Getenv("BT_ACCOUNT_UI") != "1" {
		t.Skip("optional Playwright test")
	}
	dir := t.TempDir()
	s := accountServerWithToken(t, dir, false, "")
	t.Setenv("BT_CAIFENG_CHANNELS", "")
	center, err := notify.OpenManaged(s.accounts.SQL(), nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	s.SetNotifications(center)
	s.SetKlinesFetcher(stubKlines{})
	mux := http.NewServeMux()
	mux.Handle("/api/", s.Echo())
	mux.Handle("/ws", s.Echo())
	mux.Handle("/", http.FileServer(http.Dir(filepath.Join("..", "..", "frontend", "dist"))))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cmd := exec.CommandContext(t.Context(), "node", "scripts/accounts_ui.cjs", srv.URL)
	cmd.Dir = filepath.Join("..", "..")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s.accounts.Active().Desk.Cash() != 4321 || s.accounts.Active().Name != "测试账本" || !s.accounts.Active().Desk.Halted() || len(s.accounts.Running()) != 2 {
		t.Fatal("browser did not switch the server session")
	}
}

func TestSignedAccountGatesAndSettings(t *testing.T) {
	const live = `{"name":"real","mode":"live","apiKey":"fixture-public-real","apiSecret":"fixture-private-real","confirm":"live-create"}`
	const demo = `{"name":"sim","mode":"demo","apiKey":"fixture-public-sim","apiSecret":"fixture-private-sim"}`
	s := accountServer(t, t.TempDir(), false)
	accountCall(t, s, "/api/accounts", live, s.accounts.Active().Revision, 409)
	dir := t.TempDir()
	s = accountServer(t, dir, true)
	rev := s.accounts.Active().Revision
	accountCall(t, s, "/api/accounts", strings.Replace(live, "live-create", "", 1), rev, 400)
	accountCall(t, s, "/api/accounts", live, rev, 200)
	accountCall(t, s, "/api/accounts", strings.Replace(demo, "fixture-public-sim", "fixture-public-real", 1), rev, 409)
	accountCall(t, s, "/api/accounts", demo, rev, 200)
	for _, p := range []struct{ name, mode string }{{"sim", "demo"}, {"real", "live"}} {
		a := accountByName(t, s, p.name)
		if !a.Available {
			t.Fatalf("cannot select %s: %s", p.mode, a.Reason)
		}
		activateAccount(t, s, a.ID, "paper", rev, 409)
		rev = activateAccount(t, s, a.ID, p.mode, rev, 200)
		if got := s.Status(t.Context()); got.ExecMode != p.mode || got.AccountID != a.ID {
			t.Fatal("mode mismatch")
		}
		if _, err := s.applySettings(s.cfg.Get()); err == nil {
			t.Fatal("settings changed the account mode")
		}
		patch := s.cfg.Get()
		patch.Execution.Mode = p.mode
		patch.Risk.MaxOrderUSDT = 333
		if got, err := s.applySettings(patch); err != nil || got.Execution.Mode != p.mode || s.cfg.Get().Execution.Mode != "paper" {
			t.Fatal("settings overwrote startup mode", err)
		}
	}
	active := s.accounts.Active()
	s.StopCommands()
	s.accounts.Close()
	if err := s.accounts.SQL().Close(); err != nil {
		t.Fatal(err)
	}
	restarted := accountServer(t, dir, true)
	if selected := restarted.accounts.Active(); selected.ID != active.ID || selected.Mode != "live" {
		t.Fatal("unchanged BT_EXEC_MODE lost the operator selection")
	}
}
