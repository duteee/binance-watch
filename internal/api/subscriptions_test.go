package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/config"
)

func TestSharedBookSettingsDoNotRestartFeedOrTouchRisk(t *testing.T) {
	dir := t.TempDir()
	s := accountServer(t, dir, false)
	updates := 0
	s.OnSubscriptionsUpdate = func() { updates++ }
	s.OnUniverseRefresh = func() { t.Fatal("unexpected rediscovery") }
	s.OnRadarUpdate = func() { t.Fatal("unexpected radar reset") }
	s.OnExecutionSwitch = func() { t.Fatal("unexpected routing change") }
	active := s.accounts.Active()
	before := active.Config(s.cfg.Get())
	revision := active.Revision
	version := s.cfg.Version()
	get := accountCall(t, s, "/api/config", "", "", 200)
	var body map[string]any
	if err := json.Unmarshal(get.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	sc := body["scanner"].(map[string]any)
	if before.Scanner.Subscriptions != config.DefaultBookSubscriptions() {
		t.Fatal(before.Scanner.Subscriptions)
	}
	put := func(want int) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(revisionHeader, revision)
		req.Header.Set("Authorization", "Bearer test-controller")
		w := httptest.NewRecorder()
		s.Echo().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	for _, bad := range []any{nil, map[string]any{"mode": "economy", "intervalSec": 5},
		config.BookSubscriptions{Mode: "balanced", IntervalSec: 1}, config.BookSubscriptions{Mode: "unsafe", IntervalSec: 5}} {
		sc["subscriptions"] = bad
		put(400)
	}
	if s.cfg.Version() != version || updates != 0 {
		t.Fatal("saved invalid policy")
	}
	policy := config.BookSubscriptions{Mode: "balanced", IntervalSec: 10, FollowSelection: false}
	sc["subscriptions"] = policy
	put(200)
	delete(sc, "subscriptions")
	put(200)
	reloaded, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	after := active.Config(s.cfg.Get())
	if updates != 1 || reloaded.Get().Scanner.Subscriptions != policy || after.Scanner.Subscriptions != policy || s.limitsVersion.Load() != 0 ||
		after.Execution != before.Execution || after.Risk != before.Risk || after.FeedSettingsChanged(before) {
		t.Fatal("legacy edit dropped policy or affected execution")
	}
	s.MarketSubscriptions = func(id string) any {
		if id != active.ID {
			t.Fatal("subscription report viewer mismatch", id)
		}
		return map[string]any{"total": 2}
	}
	report := accountCall(t, s, "/api/market/subscriptions", "", "", 200)
	if report.Header().Get(revisionHeader) != revision || report.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing revision or no-store")
	}
}

func TestViewedSymbolsAreBoundToEachSocket(t *testing.T) {
	s, _, _ := newTestServer(t)
	server := httptest.NewServer(s.Echo())
	defer server.Close()
	connect := func() *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	send := func(c *websocket.Conn, sym string) {
		if err := c.WriteJSON(map[string]string{"type": "view", "symbol": sym}); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(symbols ...string) {
		t.Helper()
		until := time.Now().Add(3 * time.Second)
		for {
			got := s.ViewedSymbols()
			ok := len(symbols) == len(got)
			for _, sym := range symbols {
				ok = ok && got[sym]
			}
			if ok {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("got %v want %v", got, symbols)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	a, b := connect(), connect()
	send(a, "BTCUSDT")
	send(b, "ETHUSDT")
	wait("BTCUSDT", "ETHUSDT")
	send(b, "BTCUSDT")
	wait("BTCUSDT")
	send(a, "")
	send(b, "SOLUSDT")
	wait("SOLUSDT")
	b.Close()
	wait()
}
