package config

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"socks5_proxy", "https_proxy", "http_proxy", "all_proxy", "no_proxy", "REQUEST_METHOD", "BT_PROXY_SCOPE"} {
		t.Setenv(key, "")
		t.Setenv(strings.ToUpper(key), "")
	}
}

func TestMarketProxyValidation(t *testing.T) {
	clearProxyEnv(t)
	cfg := Default()
	for raw, want := range map[string]string{
		"":                         "",
		" localhost:8080 ":         "http://localhost:8080",
		"http://[::1]:1234/":       "http://[::1]:1234",
		"http://127.0.0.1:7890":    "http://127.0.0.1:7890",
		"socks5h://localhost:1080": "socks5://localhost:1080",
		"socks5://[::1]:1080":      "socks5://[::1]:1080",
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
	t.Setenv("socks5_proxy", "invalid")
	if _, err := Load(""); err == nil {
		t.Fatal("invalid proxy did not stop startup")
	}
}

func TestMarketProxyEnvironmentDoesNotOverwriteFile(t *testing.T) {
	clearProxyEnv(t)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"market":{"proxyUrl":""}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("http_proxy", "http://localhost:8222")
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
	t.Setenv("http_proxy", "")
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err = reloaded.Get().MarketProxy()
	if err != nil || proxy != nil {
		t.Fatalf("file proxy: %v, %v", proxy, err)
	}
}

func TestMarketProxyPriorityAndBypass(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("no_proxy", "corp.example,edge.example:8443,198.51.100.0/24")
	for _, entry := range []struct{ key, value, want string }{
		{"ALL_PROXY", "socks5h://localhost:1080", "socks5://localhost:1080"},
		{"http_proxy", "localhost:7890", "http://localhost:7890"},
		{"HTTPS_PROXY", "http://localhost:7891", "http://localhost:7891"},
		{"socks5_proxy", "localhost:1081", "socks5://localhost:1081"},
	} {
		t.Setenv(entry.key, entry.value)
		mgr, err := Load("")
		if err != nil {
			t.Fatal(err)
		}
		cfg := mgr.Get()
		checkProxy := func(host, want string) {
			t.Helper()
			req, err := http.NewRequest("GET", "https://"+host+"/test", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := cfg.PublicTransport().Proxy(req)
			if err != nil || (got == nil) != (want == "") || (got != nil && got.String() != want) {
				t.Fatalf("%s for %s got %v, %v, want %s", entry.key, host, got, err, want)
			}
		}
		checkProxy("public.example", entry.want)
		checkProxy("notcorp.example", entry.want)
		checkProxy("edge.example", entry.want)
		for _, local := range []string{"corp.example", "test.corp.example", "edge.example:8443", "198.51.100.4"} {
			checkProxy(local, "")
		}
		cfg.Market.ProxyURL = "socks5://localhost:9999"
		checkProxy("public.example", cfg.Market.ProxyURL)
		checkProxy("test.corp.example", "")
		checkProxy("edge.example:8443", "")
		checkProxy("198.51.100.4", "")
		for _, local := range []string{"localhost:1234", "127.0.0.2", "[::1]", "[fd00::1]", "[::ffff:10.1.1.1]",
			"10.1.2.3", "192.168.4.1", "172.31.1.2", "169.254.1.2", "redis", "status.local", "host.internal"} {
			checkProxy(local, "")
		}
	}
}

func TestManualProxyCombinesFileAndEnvironmentAcrossUpdates(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("NO_PROXY", "env.example")
	t.Setenv("BT_PROXY_SCOPE", "all")
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{"market":{"proxyUrl":"socks5h://127.0.0.1:1080","noProxy":["file.example","edge.example:8443"]}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NO_PROXY", "*")
	t.Setenv("BT_PROXY_SCOPE", "")
	patch := m.Get()
	patch.Market.NoProxy[0] = "forged.example"
	patch.Market.ProxyURL = ""
	if _, err := m.Update(patch); err != nil {
		t.Fatal(err)
	}
	if err := m.SetUniverseRuntime("coinm"); err != nil {
		t.Fatal(err)
	}
	p := m.Get().Network()
	if err := p.CheckPrivate("dapi.binance.com"); err != nil {
		t.Fatal(err)
	}
	tr := p.Transport(false)
	for host, direct := range map[string]bool{"env.example": true, "file.example": true, "edge.example:8443": true, "forged.example": false} {
		req, _ := http.NewRequest("GET", "https://"+host, nil)
		u, err := tr.Proxy(req)
		if err != nil || (u == nil) != direct {
			t.Fatalf("%s routed to %v: %v", host, u, err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "env.example") || strings.Contains(string(raw), "forged.example") ||
		!strings.Contains(string(raw), "file.example") || !strings.Contains(string(raw), "socks5h://127.0.0.1:1080") {
		t.Fatal("persisted proxy configuration changed", err)
	}
}
