package network

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestProxyDestinationAndLiveGuard(t *testing.T) {
	p := Environment{scope: "all", exclusions: "Env.Example.,edge.example:443,198.51.100.0/24,[2001:db8::1]:443"}.
		Resolve("socks5h://127.0.0.1:1080", []string{"*.file.example", "api.binance.com:8443"})
	public, private := p.Transport(false), p.Transport(true)
	for target, direct := range map[string]bool{
		"wss://api.binance.com": false, "https://api.binance.com:8443": true,
		"ws://edge.example": false, "wss://edge.example": true, "https://edge.example:8443": false,
		"https://FILE.example.": true, "http://foo.file.example": true, "https://otherfile.example": false,
		"https://sub.env.example": true, "https://198.51.100.25": true, "https://198.51.101.25": false,
		"https://[2001:db8:0::1]": true, "http://[2001:db8::1]": false, "https://[::ffff:10.1.2.3]": true,
		"https://127.0.0.1": true, "https://redis": true, "https://hook.lan": true,
	} {
		req, err := http.NewRequest("GET", target, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := public.Proxy(req)
		if err != nil || (u == nil) != direct || (u != nil && u.String() != "socks5://127.0.0.1:1080") {
			t.Errorf("public %s: proxy=%v err=%v", target, u, err)
		}
		u, err = private.Proxy(req)
		if (err != nil) != direct || (u == nil) != direct {
			t.Errorf("private %s: proxy=%v err=%v", target, u, err)
		}
	}
}

func TestSOCKSHandshakeHonorsCancellation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	p := Environment{}.Resolve("socks5://"+ln.Addr().String(), nil)
	d, err := p.TCPDialer("cache.invalid:6379")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		conn, err := d.DialContext(ctx, "tcp", "cache.invalid:6379")
		if conn != nil {
			conn.Close()
		}
		done <- err
	}()
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(conn, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled dial returned a connection")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled SOCKS handshake blocked")
	}
}

func TestInvalidPoliciesNeverDial(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://public.invalid", nil)
	for _, p := range []Policy{
		Environment{scope: "all"}.Resolve("", nil),
		Environment{scope: "typo"}.Resolve("localhost:1000", nil),
		Environment{}.Resolve("socks5://a:secret@localhost:1000", nil),
		Environment{source: "socks5_proxy", address: "http://localhost:1000"}.Resolve("", nil),
	} {
		if err := p.Validate(false); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid proxy accepted or leaked")
		}
		if _, err := p.Transport(false).Proxy(req); err == nil {
			t.Fatal("invalid HTTP proxy would connect")
		}
		if _, err := p.TCPDialer("redis.example:6379"); err == nil {
			t.Fatal("invalid TCP proxy would connect")
		}
	}
}
