package api

import (
	"encoding/json"
	"strings"
	"testing"

	"binance-trader/internal/config"
)

func TestMarketProxyHiddenInPublicConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Market.ProxyURL = "http://internal-proxy:7890"
	body, err := json.Marshal(publicConfig(cfg))
	if err != nil || strings.Contains(string(body), "internal-proxy") {
		t.Fatal("public config must omit the proxy address")
	}
}
