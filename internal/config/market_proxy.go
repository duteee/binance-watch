package config

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

func proxyEnvValue(key string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv(strings.ToUpper(key)))
}

// 进程启动时固定来源。公开行情走 HTTPS/WSS，两种连接选择同一代理。
func (m *MarketConfig) loadProxyEnv() {
	m.proxyEnv, m.proxySource, m.noProxy = "", "", ""
	for _, name := range []string{"socks5_proxy", "https_proxy", "http_proxy", "all_proxy"} {
		if name == "http_proxy" && os.Getenv("REQUEST_METHOD") != "" {
			continue
		}
		if value := proxyEnvValue(name); value != "" {
			m.proxyEnv, m.proxySource, m.noProxy = value, name, proxyEnvValue("no_proxy")
			return
		}
	}
}

// 不为判断内外网而在本机解析外部域名。代理服务器自己的地址不参与判断。
func (m MarketConfig) bypassProxy(target *url.URL) bool {
	host := strings.TrimSuffix(strings.ToLower(target.Hostname()), ".")
	ip := net.ParseIP(strings.SplitN(host, "%", 2)[0])
	if ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return true
		}
	} else if !strings.Contains(host, ".") {
		return true
	} else {
		for _, suffix := range []string{".localhost", ".local", ".lan", ".internal", ".localdomain", ".home.arpa"} {
			if strings.HasSuffix(host, suffix) {
				return true
			}
		}
	}
	if strings.TrimSpace(m.ProxyURL) != "" || m.noProxy == "" {
		return false
	}
	port := target.Port()
	if port == "" {
		port = "443"
		if target.Scheme == "http" || target.Scheme == "ws" {
			port = "80"
		}
	}
	for _, entry := range strings.Split(m.noProxy, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "*" {
			return true
		}
		if ip != nil && strings.Contains(entry, "/") {
			if _, subnet, err := net.ParseCIDR(entry); err == nil && subnet.Contains(ip) {
				return true
			}
			continue
		}
		if name, p, err := net.SplitHostPort(entry); err == nil {
			if p != port {
				continue
			}
			entry = name
		}
		entry = strings.TrimLeft(strings.TrimPrefix(strings.Trim(entry, "[]"), "*."), ".")
		if entry != "" && (host == entry || strings.HasSuffix(host, "."+entry)) {
			return true
		}
	}
	return false
}

// PublicTransport 仅供只读服务的公开行情和外部通知使用，不改写全局 Transport。
func (c Config) PublicTransport() *http.Transport {
	proxy, err := c.MarketProxy()
	if proxy == nil && err == nil {
		return nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		if err == nil && c.Market.bypassProxy(req.URL) {
			return nil, nil
		}
		return proxy, err
	}
	return transport
}

// MarketProxy 仅供只读服务使用。配置错误时不将原始输入写入日志。
func (c Config) MarketProxy() (*url.URL, error) {
	raw, source := strings.TrimSpace(c.Market.ProxyURL), "market.proxyUrl"
	if raw == "" {
		raw, source = c.Market.proxyEnv, c.Market.proxySource
	}
	if raw == "" {
		return nil, nil
	}
	if c.Binance.LiveTrading {
		return nil, errors.New("行情代理仅支持只读监控模式")
	}
	if !strings.Contains(raw, "://") {
		if source == "socks5_proxy" {
			raw = "socks5://" + raw
		} else {
			raw = "http://" + raw
		}
	}
	invalid := errors.New(source + " 需要 HTTP 或 SOCKS5 地址及端口，不含账号、密码或路径")
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "?#%") {
		return nil, invalid
	}
	// net/http 和 gorilla/websocket 都通过 SOCKS5 将目标域名交给代理解析。
	if u.Scheme == "socks5h" {
		u.Scheme = "socks5"
	}
	if u.Scheme != "socks5" && (u.Scheme != "http" || source == "socks5_proxy") {
		return nil, invalid
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, invalid
	}
	u.Path = ""
	return u, nil
}
