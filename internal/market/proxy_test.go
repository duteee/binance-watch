package market

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"binance-trader/internal/config"
)

func TestPublicFeedProxy(t *testing.T) {
	requests := make(chan string, 5)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.RequestURI
		if r.Method == http.MethodConnect {
			// 到此已确认代理收到隧道请求，拒绝后不得尝试直连。
			http.Error(w, "test proxy", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer proxy.Close()
	cfg := config.Default()
	cfg.Binance.APIBase = "http://public.invalid"
	cfg.Market.ProxyURL = proxy.URL
	f := NewBinanceFeed(cfg)
	defer f.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var result struct{ OK bool }
	if err := f.getJSON(ctx, "/example", 1, false, &result); err != nil || !result.OK {
		t.Fatalf("HTTP via proxy: %+v, %v", result, err)
	}
	cfg.Binance.APIBase = "https://public.invalid"
	f.SetConfig(cfg)
	if err := f.getJSON(ctx, "/example", 1, false, &result); err == nil {
		t.Fatal("unexpected success after proxy refused HTTPS")
	}
	if conn, err := f.dialWS(ctx, "wss://stream.invalid/ws"); err == nil {
		conn.Close()
		t.Fatal("unexpected success after proxy refused WebSocket")
	}
	for _, want := range []string{"GET http://public.invalid/example", "CONNECT public.invalid:443", "CONNECT stream.invalid:443"} {
		select {
		case got := <-requests:
			if got != want {
				t.Errorf("proxy received %q, want %q", got, want)
			}
		default:
			t.Fatalf("proxy did not receive %q", want)
		}
	}
	if len(requests) != 0 {
		t.Fatal("unexpected additional proxy requests")
	}
}

func TestNoMarketProxyKeepsOriginalClients(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	if f.http.Transport != nil || f.proxy != nil {
		t.Fatal("empty proxy changed default routing")
	}
}
