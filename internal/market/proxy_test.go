package market

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"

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

func TestNoMarketProxyUsesExplicitDirectTransport(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	tr, ok := f.http.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || f.proxy != nil {
		t.Fatal("direct traffic must not re-read process proxy variables")
	}
}

func TestPairHistoryUsesServerRoutesWithFixedOrigins(t *testing.T) {
	cfg := config.Default()
	cfg.Market.ProxyURL = "socks5h://127.0.0.1:1080"
	cfg.Market.NoProxy = []string{"data-api.binance.vision"}
	cfg.Binance.APIBase = "https://other.invalid"
	h := NewPairHistory(cfg.Network(), NewTrafficMeter())
	for f, host := range map[*BinanceFeed]string{h.spot: "data-api.binance.vision", h.futures: "fapi.binance.com"} {
		req, _ := http.NewRequest("GET", f.restPath("/test"), nil)
		u, err := f.http.Transport.(*http.Transport).Proxy(req)
		if err != nil || req.URL.Host != host || (u == nil) != (f == h.spot) {
			t.Fatalf("wrong pair history route %q via %v: %v", req.URL.Host, u, err)
		}
	}
}

// 测试代理只记录目标地址，然后直接交给本机测试服务，绝不转发到外部。
type socksProbe struct {
	net.Listener
	seen chan string
}

func (s *socksProbe) Accept() (net.Conn, error) {
	conn, err := s.Listener.Accept()
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	host, err := readSocksTarget(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	s.seen <- host
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func readSocksTarget(conn net.Conn) (string, error) {
	buf := make([]byte, 257)
	if _, err := io.ReadFull(conn, buf[:3]); err != nil || string(buf[:3]) != "\x05\x01\x00" {
		return "", errors.New("expected SOCKS5 greeting")
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(conn, buf[:5]); err != nil || string(buf[:4]) != "\x05\x01\x00\x03" {
		return "", errors.New("expected SOCKS5 domain request")
	}
	n := int(buf[4])
	if _, err := io.ReadFull(conn, buf[:n+2]); err != nil {
		return "", err
	}
	target := fmt.Sprintf("%s:%d", buf[:n], binary.BigEndian.Uint16(buf[n:n+2]))
	_, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
	return target, err
}

func TestPublicFeedSOCKS5ProxyAndLoopback(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			up := websocket.Upgrader{}
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		_, _ = io.WriteString(w, "{}")
	})
	server := httptest.NewUnstartedServer(handler)
	probe := &socksProbe{Listener: server.Listener, seen: make(chan string, 8)}
	server.Listener = probe
	server.Start()
	defer server.Close()

	cfg := config.Default()
	cfg.Market.ProxyURL = "socks5h://" + probe.Addr().String()
	cfg.Binance.APIBase = "http://public.invalid"
	f := NewBinanceFeed(cfg)
	defer f.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.getJSON(ctx, "/example", 1, false, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		conn, err := f.dialWS(ctx, "ws://stream.invalid:9443/ws")
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
	local := httptest.NewServer(handler)
	defer local.Close()
	cfg.Binance.APIBase = local.URL
	f.SetConfig(cfg)
	if err := f.getJSON(ctx, "/local", 1, false, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"public.invalid:80", "stream.invalid:9443", "stream.invalid:9443"} {
		select {
		case got := <-probe.seen:
			if got != want {
				t.Fatalf("SOCKS5 target %s, want %s", got, want)
			}
		default:
			t.Fatalf("missing SOCKS5 target %s", want)
		}
	}
	if len(probe.seen) != 0 {
		t.Fatal("loopback request went through proxy")
	}
}
