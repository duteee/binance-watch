package trading

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
)

func TestProxyForPublicAndSignedRequests(t *testing.T) {
	requests := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("X-MBX-APIKEY") != "" || r.URL.RawQuery != "" {
			t.Error("unexpected proxy request or exposed client credentials")
		}
		requests <- r.Host
		http.Error(w, "tunnel refused", http.StatusForbidden)
	}))
	defer srv.Close()
	for _, mode := range []string{Demo, Live} {
		t.Run(mode, func(t *testing.T) {
			tradingConfig(t, mode) // fake credentials and control token only
			t.Setenv("BT_EXEC_MODE", mode)
			t.Setenv("BT_UNIVERSE", "spot")
			t.Setenv("socks5_proxy", "")
			t.Setenv("SOCKS5_PROXY", "")
			t.Setenv("https_proxy", srv.URL)
			t.Setenv("no_proxy", "corp.example")
			t.Setenv("BT_PROXY_SCOPE", "")
			if mode == Live {
				t.Setenv("BT_PROXY_SCOPE", "all")
			}
			m, err := config.Load("")
			if err != nil {
				t.Fatal(err)
			}
			cfg := m.Get()
			cfg.Binance.MultiMarket = true
			cfg.Binance.LiveTrading = mode == Live
			cfg.Binance.APIBase = "https://other.invalid"
			x, err := newExchange(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if x.public.Transport == x.private.Transport {
				t.Fatal("public and private clients share a transport")
			}
			var direct atomic.Int32
			for _, client := range []*http.Client{x.public, x.private} {
				tr := client.Transport.(*http.Transport)
				tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if addr != srv.Listener.Addr().String() {
						direct.Add(1)
						return nil, errors.New("unexpected direct connection")
					}
					return (&net.Dialer{}).DialContext(ctx, network, addr)
				}
				if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
					t.Fatal("redirects enabled")
				}
			}
			host := "api.binance.com:443"
			if mode == Demo {
				host = "demo-api.binance.com:443"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for _, tc := range []struct {
				method, path string
				signed       bool
			}{
				{"GET", "/api/v3/depth", false},
				{"GET", "/api/v3/account", true},
				{"POST", "/api/v3/order", true},
				{"DELETE", "/api/v3/order", true},
			} {
				err := x.call(ctx, "spot", tc.method, tc.path, nil, tc.signed, nil)
				if err == nil || strings.Contains(err.Error(), "signature") || strings.Contains(err.Error(), srv.Listener.Addr().String()) {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(requests) != 1 || <-requests != host || direct.Load() != 0 {
					t.Fatalf("incorrect route or fallback for %s %s, direct=%d", tc.method, tc.path, direct.Load())
				}
			}
		})
	}
}

// An in-memory SOCKS5 peer refuses CONNECT before any TLS or signed data.
// Even a mistakenly direct dial cannot contact the real exchange.
func TestSignedRequestUsesSOCKS5FromEnvironment(t *testing.T) {
	tradingConfig(t, Live)
	t.Setenv("BT_PROXY_SCOPE", "all")
	t.Setenv("socks5_proxy", "socks5h://proxy.invalid:1080")
	t.Setenv("no_proxy", ".corp.example")
	t.Setenv("BT_UNIVERSE", "spot")
	t.Setenv("BT_EXEC_MODE", Live)
	m, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.Get()
	cfg.Binance.LiveTrading, cfg.Binance.MultiMarket = true, true
	x, err := newExchange(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, peer := net.Pipe()
	defer peer.Close()
	defer client.Close()
	var attempts atomic.Int32
	x.private.Transport.(*http.Transport).DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		if attempts.Add(1) != 1 || addr != "proxy.invalid:1080" {
			return nil, errors.New("unexpected route")
		}
		return client, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- x.call(ctx, "futures", "POST", "/fapi/v1/order", nil, true, nil)
	}()
	peer.SetDeadline(time.Now().Add(3 * time.Second))
	for _, step := range []struct{ want, response string }{
		{"\x05\x01\x00", "\x05\x00"},
		// net/http closes the pipe immediately after reading the refusal header.
		{"\x05\x01\x00\x03\x10fapi.binance.com\x01\xbb", "\x05\x05\x00\x01"},
	} {
		got := make([]byte, len(step.want))
		if _, err := io.ReadFull(peer, got); err != nil || string(got) != step.want {
			t.Fatalf("unexpected SOCKS5 frame: %q %v", got, err)
		}
		if _, err := io.WriteString(peer, step.response); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-done:
		if err == nil || attempts.Load() != 1 || !strings.Contains(err.Error(), "请求未确认") {
			t.Fatalf("unexpected outcome: %v (%d dials)", err, attempts.Load())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
