package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/strategyx"
)

type grantResponse struct {
	Grant modelsignal.Grant `json:"grant"`
	Token string            `json:"token"`
}

func modelFixture(t *testing.T) (*Server, *strategyx.Strategy, grantResponse) {
	t.Helper()
	s := accountServer(t, t.TempDir(), false)
	ms, err := modelsignal.New(s.accounts.SQL())
	if err != nil {
		t.Fatal(err)
	}
	s.SetModelSignals(ms)
	raw, err := os.ReadFile("../../python/strategy.json")
	if err != nil {
		t.Fatal(err)
	}
	var def strategyx.Strategy
	if err = json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	if def.Enabled {
		t.Fatal("example should be disabled")
	}
	if err = s.strategies().Create(&def); err != nil {
		t.Fatal(err)
	}
	eng := s.engine.(*market.Engine)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT"}, {Symbol: "ETHUSDT"}})
	now := time.Now().Unix() / 60 * 60
	for i := int64(-8); i <= 1; i++ {
		eng.SeedCandle("BTCUSDT", model.Candle{TS: now + i*60, Close: float64(100 + i)})
	}
	q := fmt.Sprintf(`{"strategyId":%q,"version":%d,"model":"momentum","symbol":"BTCUSDT","universe":%q}`, def.ID, def.Version, s.cfg.Get().Market.Universe)
	rev := s.accounts.Active().Revision
	accountCall(t, s, "/api/models", q, "", 409)
	accountCall(t, s, "/api/models", strings.Replace(q, "momentum", "other", 1), rev, 409)
	accountCall(t, s, "/api/models", strings.Replace(q, "BTCUSDT", "ETHUSDT", 1), rev, 409)
	accountCall(t, s, "/api/models", strings.Replace(q, s.cfg.Get().Market.Universe, "invalid", 1), rev, 409)
	rec := accountCall(t, s, "/api/models", q, rev, 201)
	var response grantResponse
	if err = json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Token == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid credential response", err)
	}
	return s, &def, response
}

func modelRequest(t *testing.T, s *Server, method, path, token, body string, want int) string {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:4567"
	r.Host = "127.0.0.1:8080"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	if method == "DELETE" {
		r.Header.Set(revisionHeader, s.accounts.Active().Revision)
	}
	rec := httptest.NewRecorder()
	s.Echo().ServeHTTP(rec, r)
	if rec.Code != want || token != "" && strings.Contains(rec.Body.String(), token) {
		t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	return rec.Body.String()
}

func TestModelAPIIsolationAndDelivery(t *testing.T) {
	s, def, response := modelFixture(t)
	g, token := response.Grant, response.Token
	owner := s.accounts.Active()
	var got []modelsignal.Signal
	s.models.OnSignal(func(sig modelsignal.Signal) error { got = append(got, sig); return nil })
	for _, path := range []string{"/api/models", "/api/accounts", "/api/config", "/api/positions", "/api/strategies"} {
		modelRequest(t, s, "GET", path, token, "", 403)
	}
	modelRequest(t, s, "POST", "/api/orders/manual", token, "{}", 403)
	modelRequest(t, s, "GET", "/api/models", "", "", 403)
	modelRequest(t, s, "GET", "/api/model/input", "test-controller", "", 403)
	modelRequest(t, s, "GET", "/api/model/input?symbol=ETHUSDT", token, "", 400)
	for _, addr := range []string{"192.0.2.1:1234", "127.0.0.1:1234"} {
		r := httptest.NewRequest("GET", "/api/model/input", nil)
		r.Host, r.RemoteAddr = "localhost", addr
		r.Header.Set("Authorization", "Bearer "+token)
		if strings.HasPrefix(addr, "127.") {
			r.Header.Set("X-Forwarded-For", "192.0.2.1")
		}
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, r)
		if rec.Code != 403 {
			t.Fatal(addr, rec.Code)
		}
	}
	data := modelRequest(t, s, "GET", "/api/model/input", token, "", 200)
	var input struct {
		Timestamp int64
		Candles   []model.Candle
		Symbol    string
	}
	if err := json.Unmarshal([]byte(data), &input); err != nil || input.Symbol != "BTCUSDT" || len(input.Candles) < 6 ||
		input.Candles[len(input.Candles)-1].TS+60 > input.Timestamp || strings.Contains(data, owner.ID) || strings.Contains(data, def.ID) {
		t.Fatal(data, err)
	}
	body := fmt.Sprintf(`{"timestamp":%d,"values":{"score":0.75}}`, input.Timestamp)
	modelRequest(t, s, "POST", "/api/model/output", token, body, 409)
	def.Enabled = true
	if err := s.strategies().Save(def); err != nil {
		t.Fatal(err)
	}
	result := modelRequest(t, s, "POST", "/api/model/output", token, body, 200)
	modelRequest(t, s, "POST", "/api/model/output", token, body, 409)
	if len(got) != 1 || got[0].AccountID != owner.ID || got[0].SwitchRevision != def.SwitchRevision || got[0].Values["score"] != 0.75 || !strings.Contains(result, got[0].ID) {
		t.Fatal(got)
	}
	list := accountCall(t, s, "/api/models", "", "", 200).Body.String()
	if strings.Contains(list, token) || !strings.Contains(list, "0.75") {
		t.Fatal("bad grant summary")
	}
	modelRequest(t, s, "DELETE", "/api/models/"+g.ID, "test-controller", "", 200)
	modelRequest(t, s, "GET", "/api/model/input", token, "", 403)
}

func TestModelAPIStrictDataAndVersions(t *testing.T) {
	s, def, response := modelFixture(t)
	token := response.Token
	for _, body := range []string{
		`{"timestamp":1,"values":{"score":1},"accountId":"other"}`,
		`{"timestamp":1,"values":{"score":1},"side":"LONG"}`,
		`{"timestamp":1,"values":{"score":null}}`,
	} {
		modelRequest(t, s, "POST", "/api/model/output", token, body, 400)
	}
	def.Name += " updated"
	if err := s.strategies().Save(def); err != nil {
		t.Fatal(err)
	}
	modelRequest(t, s, "GET", "/api/model/input", token, "", 409)
}

func TestModelAmbiguousPayloads(t *testing.T) {
	s, def, response := modelFixture(t)
	def.Enabled = true
	if err := s.strategies().Save(def); err != nil {
		t.Fatal(err)
	}
	s.models.OnSignal(func(modelsignal.Signal) error { t.Fatal("ambiguous signal dispatched"); return nil })
	for _, body := range []string{
		`{"timestamp":%d,"values":{"score":0,"score":1}}`,
		`{"timestamp":%d,"values":{"score":0},"values":{"x":1}}`,
		`{"timestamp":0,"timestamp":%d,"values":{"score":1}}`,
		`{"Timestamp":%d,"values":{"score":1}}`,
	} {
		modelRequest(t, s, "POST", "/api/model/output", response.Token, fmt.Sprintf(body, time.Now().Unix()), 400)
	}
	for _, key := range []string{`"version":0,"version"`, `"Version"`, `"version":null,"version"`} {
		q := fmt.Sprintf(`{"strategyId":%q,%s:%d,"model":"momentum","symbol":"BTCUSDT","universe":%q}`,
			def.ID, key, def.Version, response.Grant.Universe)
		accountCall(t, s, "/api/models", q, s.accounts.Active().Revision, 400)
	}
}

func TestModelExitOnlyRequiresMatchingPosition(t *testing.T) {
	s, def, response := modelFixture(t)
	scope := response.Grant.Scope
	s.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: scope.Symbol, ExitOnly: true}})
	modelRequest(t, s, "GET", "/api/model/input", response.Token, "", 409)
	modelRequest(t, s, "DELETE", "/api/models/"+response.Grant.ID, "test-controller", "", 200)
	q, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	accountCall(t, s, "/api/models", string(q), s.accounts.Active().Revision, 409)

	def.Enabled = true
	st := s.strategies()
	if err := st.Save(def); err != nil {
		t.Fatal(err)
	}
	frozen, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	p := model.Position{Universe: scope.Universe, Symbol: scope.Symbol, StrategyID: def.ID, StrategyVersion: def.Version, EntryClientID: "owned", Side: "LONG", ExitPolicy: frozen}
	scope.AccountID = "legacy"
	s.accounts, s.stratStore, s.mgr = nil, st, modelHolding{positions: []model.Position{p}}
	for _, submit := range []bool{false, true} {
		target, err := s.modelTarget(scope, submit)
		if err != nil || target.exitEntryID != p.EntryClientID {
			t.Fatal(target, err)
		}
	}
}

func TestModelAPIStoppedOwner(t *testing.T) {
	s, _, response := modelFixture(t)
	rev := s.accounts.Active().Revision
	accountCall(t, s, "/api/accounts", `{"name":"second","mode":"paper","capital":1234}`, rev, 200)
	other := accountByName(t, s, "second")
	activateAccount(t, s, other.ID, "paper", rev, 200)
	if list := accountCall(t, s, "/api/models", "", "", 200).Body.String(); strings.TrimSpace(list) != "[]" {
		t.Fatal("cross-account grant list")
	}
	modelRequest(t, s, "DELETE", "/api/models/"+response.Grant.ID, "test-controller", "", 403)
	modelRequest(t, s, "GET", "/api/model/input", response.Token, "", 409)
}

func TestModelBackgroundOwnerAndVersion(t *testing.T) {
	s, def, response := modelFixture(t)
	owner := s.accounts.Active()
	def.Enabled = true
	if err := owner.Strategies.Save(def); err != nil {
		t.Fatal(err)
	}
	accountCall(t, s, "/api/accounts", `{"name":"other","mode":"paper","capital":1234}`, owner.Revision, 200)
	accountCall(t, s, "/api/accounts/"+owner.ID+"/background", fmt.Sprintf(`{"revision":%q,"enabled":true,"confirm":"background-on-paper"}`, owner.Revision), owner.Revision, 200)
	activateAccount(t, s, accountByName(t, s, "other").ID, "paper", owner.Revision, 200)
	var got []modelsignal.Signal
	s.models.OnSignal(func(sig modelsignal.Signal) error { got = append(got, sig); return nil })
	modelRequest(t, s, "GET", "/api/model/input", response.Token, "", 200)
	body := fmt.Sprintf(`{"timestamp":%d,"values":{"score":1}}`, time.Now().Unix())
	modelRequest(t, s, "POST", "/api/model/output", response.Token, body, 200)
	if len(got) != 1 || got[0].AccountID != owner.ID || got[0].Version != def.Version || got[0].SwitchRevision != def.SwitchRevision {
		t.Fatal(got)
	}
	def.Name += " updated"
	if err := owner.Strategies.Save(def); err != nil {
		t.Fatal(err)
	}
	modelRequest(t, s, "GET", "/api/model/input", response.Token, "", 409)
}

func TestModelFundingGrantRequiresPerpetual(t *testing.T) {
	s, def, response := modelFixture(t)
	if err := s.cfg.SetUniverseRuntime("futures"); err != nil {
		t.Fatal(err)
	}
	def.Exits.Trigger = &strategyx.Trigger{Type: strategyx.TriggerFunding}
	def.Exits.OnSignalExpr = "close > 0"
	if err := s.strategies().Save(def); err != nil {
		t.Fatal(err)
	}
	scope := response.Grant.Scope
	scope.Universe, scope.Version = "futures", def.Version
	q, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		contract string
		want     int
	}{{"", 409}, {"CURRENT_QUARTER", 409}, {"PERPETUAL", 201}} {
		s.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: scope.Symbol, ContractType: tc.contract}})
		accountCall(t, s, "/api/models", string(q), s.accounts.Active().Revision, tc.want)
	}
}

func TestModelFrozenExitBinding(t *testing.T) {
	_, def, response := modelFixture(t)
	scope := response.Grant.Scope
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	p := model.Position{Universe: scope.Universe, Symbol: scope.Symbol, StrategyID: scope.StrategyID, StrategyVersion: scope.Version, EntryClientID: "entry-a", Side: "LONG", ExitPolicy: raw}
	if target, ok := frozenModelEntry(scope, []model.Position{p}); !ok || target.exitEntryID != "entry-a" {
		t.Fatal(target, ok)
	}
	for _, change := range []func(*model.Position){
		func(other *model.Position) { other.Universe = "different" },
		func(other *model.Position) { other.Symbol = "ETHUSDT" },
		func(other *model.Position) { other.StrategyVersion++ },
		func(other *model.Position) { other.StrategyID = "other" },
		func(other *model.Position) { other.ExitPolicy = nil },
	} {
		other := p
		change(&other)
		if _, ok := frozenModelEntry(scope, []model.Position{other}); ok {
			t.Fatal("matched an unrelated holding")
		}
	}
	if _, ok := frozenModelEntry(scope, []model.Position{p, p}); ok {
		t.Fatal("ambiguous entry")
	}
	def.Exits = strategyx.ExitRules{}
	p.ExitPolicy, _ = json.Marshal(def)
	if _, ok := frozenModelEntry(scope, []model.Position{p}); ok {
		t.Fatal("entry-only model gained access to a frozen position")
	}
}

type modelHolding struct {
	TradeManager
	positions []model.Position
}

func (m modelHolding) Positions() []model.Position { return m.positions }

func TestModelFrozenAfterRestartingStrategy(t *testing.T) {
	s, def, response := modelFixture(t)
	st := s.strategies()
	def.Enabled = true
	if err := st.Save(def); err != nil {
		t.Fatal(err)
	}
	frozen, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	scope := response.Grant.Scope
	scope.AccountID = "legacy"
	p := model.Position{Universe: scope.Universe, Symbol: scope.Symbol, StrategyID: def.ID, StrategyVersion: def.Version, EntryClientID: "frozen", Side: "LONG", ExitPolicy: frozen}
	s.accounts, s.stratStore, s.mgr = nil, st, modelHolding{positions: []model.Position{p}}
	target, err := s.modelTarget(scope, true)
	if err != nil || target.exitEntryID != "" || target.revision != def.SwitchRevision {
		t.Fatal(target, err)
	}
	for _, enabled := range []bool{false, true} {
		def.Enabled = enabled
		if err := st.Save(def); err != nil {
			t.Fatal(err)
		}
		target, err = s.modelTarget(scope, true)
		if err != nil || target.exitEntryID != "frozen" || target.revision == def.SwitchRevision {
			t.Fatal(enabled, target, err)
		}
	}
}

// Cross-check the shipped client and replay generator against the actual Go
// handlers. There are no live credentials, market requests or order callbacks.
func TestModelPythonExample(t *testing.T) {
	python, err := exec.LookPath("python")
	if err != nil {
		t.Skip("python unavailable")
	}
	if err := exec.CommandContext(t.Context(), python, "-I", "-c", "import sys; sys.exit(sys.version_info < (3, 10))").Run(); err != nil {
		t.Skip("Python 3.10+ unavailable")
	}
	s, def, response := modelFixture(t)
	def.Enabled = true
	if err := s.strategies().Save(def); err != nil {
		t.Fatal(err)
	}
	got := make(chan modelsignal.Signal, 1)
	s.models.OnSignal(func(sig modelsignal.Signal) error { got <- sig; return nil })
	host := httptest.NewServer(s.Echo())
	defer host.Close()
	run := func(mode string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), python, "-B", "-E", "-s", "../../python/model_example.py", mode)
		cmd.Env = []string{"BT_MODEL_URL=" + host.URL, "BT_MODEL_TOKEN=" + response.Token}
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Python %s: %v %s", mode, err, strings.ReplaceAll(string(raw), response.Token, "<redacted>"))
		}
		return raw
	}
	if raw := run("--submit"); !strings.Contains(string(raw), "\"id\"") || len(got) != 1 {
		t.Fatal("missing receipt")
	}
	if sig := <-got; sig.AccountID != s.accounts.Active().ID || sig.Values["score"] <= 0.7 {
		t.Fatal(sig)
	}
	cs, err := strategyx.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	replay := strategyx.EventReplay{Mode: "events"}
	if err := json.Unmarshal(run("--events"), &replay.Events); err != nil {
		t.Fatal(err)
	}
	if err := strategyx.ValidateEventReplay(cs, &replay); err != nil {
		t.Fatal(err)
	}
}
