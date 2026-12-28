package config

import (
	"net/http"
	"net/url"

	"binance-trader/internal/network"
)

// Network builds the client's immutable routes from the startup snapshot.
// A market switch or a newly restored account uses the same environment.
func (c Config) Network() network.Policy {
	return c.Market.proxyEnv.Resolve(c.Market.ProxyURL, c.Market.NoProxy)
}

func (c *Config) ApproveProxy(address string) {
	if u := c.Network().URL(); u != nil && u.String() == address {
		c.Market.proxyEnv = c.Market.proxyEnv.WithPrivateTraffic()
	}
}

func (c Config) MarketProxy() (*url.URL, error) {
	p := c.Network()
	if err := p.Validate(c.Binance.LiveTrading); err != nil {
		return nil, err
	}
	return p.URL(), nil
}

func (c Config) PublicTransport() *http.Transport {
	return c.Network().Transport(false)
}
