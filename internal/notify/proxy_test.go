package notify

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/config"
)

func TestNotificationProxyOnlyExternal(t *testing.T) {
	hits := make(chan string, 3)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- "proxy " + r.Host
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- "local"
		w.WriteHeader(http.StatusOK)
	}))
	defer local.Close()
	cfg := config.Default()
	cfg.Market.ProxyURL = proxy.URL
	n := New("", cfg.PublicTransport())
	defer close(n.queue)
	defer n.client.CloseIdleConnections()
	for _, endpoint := range []string{"http://status.invalid/test", local.URL} {
		if err := n.postJSON(endpoint, struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(hits) != 2 || <-hits != "proxy status.invalid" || <-hits != "local" {
		t.Fatal("unexpected routing for external and loopback HTTP requests")
	}
}

func TestNotificationErrorHidesEndpoint(t *testing.T) {
	n := New("", nil)
	defer close(n.queue)
	for _, url := range []string{"https://%/secret", "unknown://example.invalid/botsecret/sendMessage"} {
		if err := n.postJSON(url, struct{}{}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe error: %v", err)
		}
	}
}
