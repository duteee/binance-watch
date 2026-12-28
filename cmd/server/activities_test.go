package main

import (
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/strategyx"
)

func TestActivityWatchTracksBackgroundTransitions(t *testing.T) {
	var events []string
	w := activityWatch{publish: func(id string, a model.Activity) { events = append(events, id+"/"+a.Kind) }}
	a := model.Status{AccountID: "a", ExecMode: "paper"}
	b := model.Status{AccountID: "b", ExecMode: "live", Halted: true, EmergencyHalted: true, RiskCause: "紧急退出", Health: model.HealthLevels{DailyLoss: "critical"}}
	w.observe([]model.Status{a, b})
	w.observe([]model.Status{b, a})
	a.Halted = true
	b.EmergencyHalted, b.RiskCause = false, ""
	w.observe([]model.Status{a, b})
	if len(events) != 2 {
		t.Fatal("ordinary submission caused a spurious halt or recovery", events)
	}
	a.Halted, b.Halted, b.Health.DailyLoss = false, false, ""
	w.observe([]model.Status{a, b})
	if !slices.Equal(events, []string{"b/risk.emergency", "b/risk.warning", "b/risk.resumed", "b/risk.recovered"}) {
		t.Fatal(events)
	}
}
func TestMarketSwitchDoesNotRecoverThePreviousFeed(t *testing.T) {
	var events []string
	w := activityWatch{publish: func(id string, a model.Activity) { events = append(events, a.Universe+"/"+a.Kind) }}
	s := model.Status{AccountID: "a", Universe: "spot", Health: model.HealthLevels{Tick: "critical", Positions: "warn"}}
	w.observe([]model.Status{s})
	s.Universe = "futures"
	w.observe([]model.Status{s})
	s.Universe, s.Health.Tick = "spot", ""
	w.observe([]model.Status{s})
	if !slices.Equal(events, []string{"spot/risk.warning", "spot/market.warning", "futures/market.warning"}) {
		t.Fatal("unexpected cross-market recovery or repeated account warning", events)
	}
}

func TestObservationIdentityIgnoresNewAuditSequence(t *testing.T) {
	for _, kind := range []string{"ACTIVATED", "ARMED", "STRATEGY_WARNING"} {
		ev := model.AuditEvent{Kind: kind, ID: 1, TS: time.Unix(100, 0), ObservationKey: "1/60/0"}
		first, ok := projectActivity("audit", ev)
		ev.ID, ev.TS = 2, time.Unix(105, 0)
		again, _ := projectActivity("audit", ev)
		ev.ObservationKey = "1/120/0"
		next, _ := projectActivity("audit", ev)
		if !ok || first.Key != again.Key || first.Key == next.Key {
			t.Fatal("same bar must remain a single observation", kind)
		}
	}
}

func TestExitActivityAndFeedRecovery(t *testing.T) {
	var events []string
	w := activityWatch{publish: func(id string, a model.Activity) { events = append(events, a.Kind) }}
	for _, feed := range []string{"connecting", "connected", "reconnecting", "reconnecting", "connecting", "connected"} {
		w.observe([]model.Status{{AccountID: "a", FeedStatus: feed}})
	}
	r := liveRunner{publish: func(kind string, data any) {
		a, ok := projectActivity(kind, data)
		if !ok || a.StrategyID != "trend" || a.RuleID != "sell" {
			t.Fatal(a)
		}
		events = append(events, a.Kind)
	}}
	for _, failed := range []bool{false, true} {
		r.exitActivity(model.Position{StrategyID: "trend"}, strategyx.Event{RuleID: "sell", Kind: "scaleOut"}, failed)
	}
	if _, ok := projectActivity("audit", model.AuditEvent{Kind: "EXIT_FAILED"}); ok {
		t.Fatal("raw exit audit would duplicate the strategy event")
	}
	if !slices.Equal(events, []string{"market.warning", "market.recovered", "strategy.scale_out", "strategy.exit_failed"}) {
		t.Fatal(events)
	}
}

func TestActivityProjectionExcludesRawReports(t *testing.T) {
	for _, kind := range []string{"P2P_RESULT", "P2P_REQUEST", "P2P_REVIEW", "P2P_PAPER", "CONVERT", "ORDER_RECONCILED"} {
		if _, ok := projectActivity("audit", model.AuditEvent{Kind: kind, Reason: "private", Detail: "private"}); ok {
			t.Fatal("raw audit duplicates a structured event", kind)
		}
	}
	if _, ok := projectActivity("order", model.Order{Status: "FILLED"}); ok {
		t.Fatal("raw terminal packets duplicate order transitions")
	}
	if _, ok := projectActivity("audit", model.AuditEvent{Kind: "ENTRY_FILLED"}); ok {
		t.Fatal("audit duplicates order transitions")
	}
}

// An actual TLS round trip with independent allowlists and channel credentials.
// The fixture owns the only trusted CA, and never uses the fixture Binance dialer.
func headlessNotifications(t *testing.T, db *sql.DB, first, second string) *notify.Center {
	t.Helper()
	const one = "aa060000-7871-4061-81a3-000000000001"
	const two = "aa060000-7871-4061-81a3-000000000002"
	ids := map[string]string{one: first, two: second}
	token := func(id string) string { return "cf_" + strings.Repeat(id[len(id)-1:], 43) }
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/notify/channels/"), "/messages")
		var body struct {
			Text string `json:"text"`
		}
		if ids[id] == "" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+token(id) || r.Header.Get("Idempotency-Key") == "" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || !strings.HasPrefix(body.Text, ids[id]+" paper BTCUSDT ") {
			t.Error("invalid channel, account or payload")
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(202)
		fmt.Fprintf(w, `{"id":"cb91a44e-525a-48b5-809c-fb0f02c48191","channel_id":%q,"status":"sent","attempts":1,"created_at":%q,"expires_at":%q}`, id, time.Now().UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "fixture.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BT_CAIFENG_CA_FILE", file)
	t.Setenv("BT_CAIFENG_URL", srv.URL)
	t.Setenv("BT_CAIFENG_TOKEN_ONE", token(one))
	t.Setenv("BT_CAIFENG_TOKEN_TWO", token(two))
	t.Setenv("BT_CAIFENG_CHANNELS", fmt.Sprintf(`[{"id":%q,"name":"A","accounts":[%q],"tokenEnv":"BT_CAIFENG_TOKEN_ONE"},{"id":%q,"name":"B","accounts":[%q],"tokenEnv":"BT_CAIFENG_TOKEN_TWO"}]`, one, first, two, second))
	c, err := notify.Open(db, &http.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	for channel, account := range ids {
		const format = "{account} {mode} {symbol} {event} {side}"
		if err = c.Save(account, notify.Settings{Rules: []notify.Rule{
			{Name: "signal", Channels: []string{channel}, Enabled: true, Events: []string{"strategy.entry"}, Template: format},
			{Name: "sell", Channels: []string{channel}, Enabled: true, Events: []string{"order.submitting", "order.filled"}, Sides: []string{"SELL"}, Actions: []string{"CLOSE"}, Template: format},
		}}); err != nil {
			c.Close()
			t.Fatal(err)
		}
	}
	return c
}
func verifyHeadlessMessages(t *testing.T, c *notify.Center, accounts ...string) {
	t.Helper()
	for _, id := range accounts {
		deadline := time.Now().Add(4 * time.Second)
		for {
			v, err := c.View(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Recent) == 3 && v.Recent[0].State == "sent" {
				for i, suffix := range []string{"order.filled SELL", "order.submitting SELL", "strategy.entry LONG"} {
					if row := v.Recent[i]; row.State != "sent" || row.Message != id+" paper BTCUSDT "+suffix {
						t.Fatalf("wrong event %+v", row)
					}
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("missing events for %s: %+v", id, v.Recent)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
}
