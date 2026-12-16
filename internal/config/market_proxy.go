package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// MarketProxy 仅供只读公开行情使用。配置错误时不将原始输入写入日志。
func (c Config) MarketProxy() (*url.URL, error) {
	raw := strings.TrimSpace(c.Market.proxyOverride)
	if raw == "" {
		raw = strings.TrimSpace(c.Market.ProxyURL)
	}
	if raw == "" {
		return nil, nil
	}
	if c.Binance.LiveTrading {
		return nil, errors.New("行情代理仅支持只读监控模式")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	invalid := errors.New("market.proxyUrl 或 BT_MARKET_PROXY 应为 http://主机:端口，不含账号、密码或路径")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "?#%") {
		return nil, invalid
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, invalid
	}
	u.Path = ""
	return u, nil
}
