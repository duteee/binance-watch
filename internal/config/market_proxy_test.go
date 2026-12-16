package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarketProxyValidation(t *testing.T) {
	cfg := Default()
	for raw, want := range map[string]string{
		"":                      "",
		" localhost:8080 ":      "http://localhost:8080",
		"http://[::1]:1234/":    "http://[::1]:1234",
		"http://127.0.0.1:7890": "http://127.0.0.1:7890",
	} {
		cfg.Market.ProxyURL = raw
		got, err := cfg.MarketProxy()
		if err != nil || (got == nil) != (want == "") || (got != nil && got.String() != want) {
			t.Fatalf("proxy %q produced %v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"localhost", "http://:8080", "localhost:0", "localhost:65536",
		"http://a:secret@localhost:7880", "https://example:80", "host:999/path", "host:999?x", "host:999#x"} {
		cfg.Market.ProxyURL = raw
		if _, err := cfg.MarketProxy(); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid proxy accepted or echoed")
		}
	}
	t.Setenv("BT_MARKET_PROXY", "invalid")
	if _, err := Load(""); err == nil {
		t.Fatal("invalid proxy did not stop startup")
	}
}

func TestMarketProxyEnvironmentDoesNotOverwriteFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"market":{"proxyUrl":"localhost:8111"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BT_MARKET_PROXY", "http://localhost:8222")
	mgr, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	patch := mgr.Get()
	patch.Market.ProxyURL = "localhost:8333"
	if _, err := mgr.Update(patch); err != nil {
		t.Fatal(err)
	}
	proxy, err := mgr.Get().MarketProxy()
	if err != nil || proxy == nil || proxy.Host != "localhost:8222" {
		t.Fatalf("runtime proxy: %v, %v", proxy, err)
	}
	t.Setenv("BT_MARKET_PROXY", "")
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err = reloaded.Get().MarketProxy()
	if err != nil || proxy == nil || proxy.Host != "localhost:8111" {
		t.Fatalf("file proxy: %v, %v", proxy, err)
	}
}
