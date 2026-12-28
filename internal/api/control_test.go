package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/control"
	"binance-trader/internal/notify"
)

// All requests run in-process with no feeds or execution workers.
func TestControlFromFreshTerminal(t *testing.T) {
	for _, key := range []string{"BT_PROXY_SCOPE", "BT_CAIFENG_CHANNELS", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "SOCKS5_PROXY", "NO_PROXY"} {
		t.Setenv(key, "")
		t.Setenv(strings.ToLower(key), "")
	}
	dir := t.TempDir()
	srv := accountServerWithToken(t, dir, false, "")
	auth, cfg, accounts := srv.access, srv.cfg, srv.accounts
	center, err := notify.OpenManaged(accounts.SQL(), nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	srv.SetNotifications(center)
	rev := accounts.Active().Revision
	host, origin, addr := "127.0.0.1:8080", "http://127.0.0.1:8080", "127.0.0.1:4200"
	session := ""
	const password = "控制口令-strong-local"
	const channelToken = "cf_0123456789012345678901234567890123456789012"
	call := func(method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = addr
		r.Host = host
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(revisionHeader, rev)
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		w := httptest.NewRecorder()
		srv.Echo().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: want %d, got %d %s", method, path, want, w.Code, w.Body)
		}
		data := w.Body.String()
		if strings.Contains(data, password) || strings.Contains(data, channelToken) {
			t.Fatal("credentials exposed")
		}
		return data
	}
	const setup = `{"password":"控制口令-strong-local","version":0}`
	const live = `{"enabled":true,"confirm":"live-access","version":1}`
	const initPath = "/api/control/password"
	origin = "http://untrusted.invalid"
	call("POST", initPath, setup, 403)
	host = "untrusted.invalid"
	call("POST", initPath, setup, 403)
	host, origin, addr = "127.0.0.1:8080", "http://127.0.0.1:8080", "192.0.2.4:4200"
	call("POST", initPath, setup, 403)
	addr = "127.0.0.1:4200"
	call("GET", "/api/control", "", 200)
	call("PUT", "/api/control/live", live, 403)
	reply := call("POST", initPath, setup, 200)
	call("POST", initPath, setup, 403)
	call("POST", "/api/control/unlock", `{"password":"wrong"}`, 400)
	call("POST", "/api/accounts", `{}`, 403)
	var unlocked struct{ Session string }
	if json.Unmarshal([]byte(reply), &unlocked) != nil || unlocked.Session == "" {
		t.Fatal("missing session")
	}
	session = unlocked.Session
	if q := call("GET", "/api/control", "", 200); !strings.Contains(q, `"authorized":true`) || strings.Contains(q, session) {
		t.Fatal("invalid session view")
	}
	prior := rev
	rev = "stale"
	call("PUT", "/api/control/live", live, 409)
	rev = prior
	call("PUT", "/api/control/live", live, 200)
	call("PUT", "/api/control/live", live, 412)
	if !cfg.Get().Binance.LiveTrading || accounts.Active().Mode != "paper" {
		t.Fatal("live gate did not preserve paper")
	}
	channel := fmt.Sprintf(`{"remoteId":"aa060000-7871-4061-81a3-000000000001","name":"渠道","token":%q}`, channelToken)
	call("PUT", "/api/notifications/channel", strings.Replace(channel, "{", `{"account":"other",`, 1), 400)
	call("PUT", "/api/notifications/channel", channel, 200)
	if !strings.Contains(call("GET", "/api/notifications", "", 200), `"managed"`) {
		t.Fatal("new channel missing")
	}
	call("POST", "/api/accounts", `{"name":"sim","mode":"demo","apiKey":"fixture-public-sim","apiSecret":"fixture-private-sim"}`, 200)
	dirView, err := accounts.List()
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, a := range dirView.Accounts {
		if a.Name == "sim" {
			id = a.ID
		}
	}
	if id == "" {
		t.Fatal("missing demo")
	}
	call("POST", "/api/accounts/"+id+"/activate", fmt.Sprintf(`{"confirm":"activate-demo","revision":%q}`, rev), 200)
	rev = accounts.Active().Revision
	if strings.Contains(call("GET", "/api/notifications", "", 200), `"managed"`) {
		t.Fatal("channel crossed accounts")
	}
	grant := fmt.Sprintf(`{"name":"autoTrade","enabled":true,"confirm":"demo:%s:autoTrade","version":2}`, id)
	call("PUT", "/api/control/permission", strings.Replace(grant, "demo:", "live:", 1), 400)
	call("PUT", "/api/control/permission", grant, 200)
	if !auth.Permissions(id).AutoTrade || auth.Permissions("default-live").AutoTrade {
		t.Fatal("cross-account grant")
	}
	call("PUT", "/api/control/permission", grant, 412)
	call("POST", initPath, `{"version":3,"password":"next-password-456"}`, 200)
	call("PUT", "/api/control/permission", grant, 403)
	call("POST", "/api/control/unlock", `{"password":"控制口令-strong-local"}`, 400)
	call("POST", "/api/control/unlock", `{"password":"next-password-456"}`, 200)
	restored, err := control.Open(accounts.SQL())
	if err != nil {
		t.Fatal(err)
	}
	if !restored.Configured() || !restored.Permissions(id).AutoTrade || restored.Valid(session) {
		t.Fatal("invalid state after restart")
	}
	if _, err = restored.Unlock("next-password-456"); err != nil {
		t.Fatal(err)
	}
}
