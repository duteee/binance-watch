package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/notify"
)

func TestRiskNotificationIgnoresTransientSubmissionOnly(t *testing.T) {
	locks := map[string]string{"pending:1": "pending"}
	if riskCause(locks) != "" {
		t.Fatal("ordinary submission triggered a halt")
	}
	locks["stale:BTC"] = "private details"
	if cause := riskCause(locks); cause == "" || strings.Contains(cause, "private") {
		t.Fatal("a second risk lock was ignored or leaked", cause)
	}
	locks["manual"] = "details"
	if riskCause(locks) != "人工暂停开仓" {
		t.Fatal("named risk lock lost priority")
	}
}

func TestNotificationRoutesRequireOwnerAndVersion(t *testing.T) {
	srv := accountServer(t, t.TempDir(), false)
	id := "aa060000-7871-4061-81a3-000000000001"
	token := "cf_" + strings.Repeat("T", 43)
	t.Setenv("BT_CAIFENG_CHANNELS", fmt.Sprintf(`[{"id":%q,"name":"paper-only","accounts":["default-paper"],"tokenEnv":"BT_CAIFENG_TOKEN_A"}]`, id))
	t.Setenv("BT_CAIFENG_TOKEN_A", token)
	t.Setenv("BT_CAIFENG_URL", "https://localhost:18444")
	t.Setenv("BT_CAIFENG_CA_FILE", "")
	c, err := notify.Open(srv.accounts.SQL(), &http.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv.SetNotifications(c)
	const path = "/api/notifications"
	rev := srv.accounts.Active().Revision
	accountCall(t, srv, path, "", "unauthorized", 403)
	if text := accountCall(t, srv, path, "", rev, 200).Body.String(); !strings.Contains(text, "paper-only") || strings.Contains(text, token) || strings.Contains(text, "TOKEN_A") || strings.Contains(text, "18444") {
		t.Fatal("channel metadata missing or secrets exposed")
	}
	put := func(body, version string, want int) {
		req := httptest.NewRequest("PUT", path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:9001"
		req.Header.Set("Authorization", "Bearer test-controller")
		req.Header.Set(revisionHeader, version)
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("got %d want %d", rec.Code, want)
		}
	}
	valid := fmt.Sprintf(`{"version":0,"rules":[{"name":"sell","enabled":true,"events":["order.submitting"],"channels":[%q],"sides":["SELL"]}]}`, id)
	put(valid, "stale", 409)
	put(`{"rules":[]}`, rev, 400)
	put(`{"rules":[],"version":0,"account":"default-live"}`, rev, 400)
	put(valid, rev, 200)
	put(valid, rev, 412)
	if other, err := c.View("default-live"); err != nil || len(other.Channels)+len(other.Rules)+len(other.Recent) != 0 {
		t.Fatal("leak across accounts")
	}
	accountCall(t, srv, path+"/test", fmt.Sprintf(`{"channel":%q}`, id), rev, 400)
	accountCall(t, srv, path+"/test", `{"channel":"missing","confirm":"missing"}`, rev, 400)
	accountCall(t, srv, path+"/test", fmt.Sprintf(`{"channel":%q,"confirm":%q,"text":"arbitrary"}`, id, id), rev, 400)
	if v, _ := c.View("default-paper"); v.Version != 1 || len(v.Rules) != 1 || len(v.Recent) != 0 {
		t.Fatal("unexpected side effects")
	}

	// Same execution mode, different owner. A tab with the previous revision
	// cannot overwrite subscriptions or trigger a test on either account.
	accountCall(t, srv, "/api/accounts", `{"name":"other-paper","mode":"paper","capital":1200}`, rev, 200)
	other := accountByName(t, srv, "other-paper")
	next := activateAccount(t, srv, other.ID, "paper", rev, 200)
	put(valid, rev, 409)
	put(valid, next, 400)
	test := fmt.Sprintf(`{"channel":%q,"confirm":%q}`, id, id)
	accountCall(t, srv, path+"/test", test, rev, 409)
	accountCall(t, srv, path+"/test", test, next, 400)
	var view notify.View
	if err := json.Unmarshal(accountCall(t, srv, path, "", next, 200).Body.Bytes(), &view); err != nil ||
		view.Account != other.ID || len(view.Rules)+len(view.Channels)+len(view.Recent) != 0 {
		t.Fatal("late request exposed the previous account", err)
	}
	back := activateAccount(t, srv, "default-paper", "paper", next, 200)
	accountCall(t, srv, path+"/test", test, rev, 409)
	if back == rev || !strings.Contains(accountCall(t, srv, path, "", back, 200).Body.String(), "paper-only") {
		t.Fatal("original account lost its notifications or accepted the old revision")
	}
}
