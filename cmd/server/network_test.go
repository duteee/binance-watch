package main

import (
	"os"
	"strings"
	"testing"

	"binance-trader/internal/config"
)

// Failures must be reported before the writer lock or any account recovery.
// An ordinary file at data also prevents the test from starting real workers.
func TestProxyPolicyBlocksStartupBeforeStorage(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("data", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"BT_CONFIG", "BT_EXEC_MODE", "BT_UNIVERSE", "BT_PROXY_SCOPE", "REDIS_ADDR",
		"socks5_proxy", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(k, "")
		t.Setenv(strings.ToUpper(k), "")
	}
	const socks = "socks5://127.0.0.1:1080"
	const paper = `{"execution":{"mode":"paper"}}`
	const live = `{"execution":{"mode":"paper"},"binance":{"multiMarket":true,"liveTrading":true}}`
	for _, tc := range []struct {
		name, settings, proxy, scope, skip, redis, want string
		pair                                            bool
	}{
		{"missing", paper, "", "all", "", "", "BT_PROXY_SCOPE", false},
		{"unknown", paper, socks, "typo", "", "", "BT_PROXY_SCOPE", false},
		{"implicit live", live, socks, "", "", "", "BT_PROXY_SCOPE", false},
		{"background", live, socks, "all", ".binance.com", "", "no_proxy", false},
		{"wildcard", live, socks, "all", "*", "", "no_proxy", false},
		{"private port", live, socks, "all", "dapi.binance.com:443", "", "dapi.binance.com", false},
		{"portfolio", `{"execution":{"mode":"live"},"binance":{"multiMarket":true,"liveTrading":true,"portfolioMargin":true}}`, socks, "all", "papi.binance.com", "", "papi.binance.com", false},
		{"legacy", `{"binance":{"liveTrading":true},"market":{"noProxy":["fstream.binance.com"]}}`, socks, "all", "", "", "market.noProxy", false},
		{"pair implicit", paper, socks, "", "", "", "BT_PROXY_SCOPE", true},
		{"pair stream", paper, socks, "all", "fstream.binance.com", "", "fstream.binance.com", true},
		{"redis HTTP", paper, "http://127.0.0.1:8118", "", "", "cache.example:6379", "Redis", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile("test.json", []byte(tc.settings), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("all_proxy", tc.proxy)
			t.Setenv("BT_PROXY_SCOPE", tc.scope)
			t.Setenv("no_proxy", tc.skip)
			t.Setenv("REDIS_ADDR", tc.redis)
			args := []string{"-config", "test.json"}
			if tc.pair {
				args = append(args, "-pair-live", "-pairs", "unused.json")
			}
			if err := run(args...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s before any I/O, got %v", tc.want, err)
			}
		})
	}
}

func TestNetworkAllowsExplicitLiveAndDirectRedis(t *testing.T) {
	t.Setenv("BT_PROXY_SCOPE", "all")
	t.Setenv("no_proxy", "cache.example:6379,api.binance.com:8443")
	t.Setenv("BT_UNIVERSE", "spot")
	t.Setenv("BT_EXEC_MODE", "paper")
	t.Setenv("socks5_proxy", "127.0.0.1:1080")
	m, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	c := m.Get()
	c.Market.ProxyURL = "http://127.0.0.1:8118"
	for _, addr := range []string{"", "cache.example:6379", "192.168.1.1:6379", "[::1]:6379"} {
		for _, pair := range []bool{false, true} {
			c.Binance.LiveTrading, c.Binance.MultiMarket = !pair, !pair
			pub, err := prepareNetwork(c, pair, addr)
			if err != nil || (pub == nil) != (addr == "") {
				t.Fatalf("%q pair=%t: %v", addr, pair, err)
			}
		}
	}
	if _, err := prepareNetwork(c, true, "cache.example:6380"); err == nil {
		t.Fatal("Redis port bypass too broad")
	}
}
