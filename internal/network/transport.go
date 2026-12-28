package network

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"golang.org/x/net/proxy"
)

// Transport gives each client a separate connection pool. The Proxy function
// can also be passed directly to websocket.Dialer (including on reconnect).
func (p Policy) Transport(livePrivate bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	if p.proxy != nil || p.err != nil {
		t.Proxy = func(req *http.Request) (*url.URL, error) {
			port := req.URL.Port()
			if port == "" {
				port = "443"
				if req.URL.Scheme == "http" || req.URL.Scheme == "ws" {
					port = "80"
				}
			}
			return p.route(req.URL.Hostname(), port, livePrivate)
		}
	}
	return t
}

// TCPDialer is selected for a fixed destination before starting any workers.
// SOCKS5 connects to the proxy itself directly and sends it the target name.
func (p Policy) TCPDialer(address string) (proxy.ContextDialer, error) {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || n == 0 {
		return nil, errors.New("REDIS_ADDR 需要主机名或 IP 和有效端口")
	}
	u, err := p.route(host, port, false)
	if err != nil {
		return nil, err
	}
	direct := &net.Dialer{}
	if u == nil {
		return direct, nil
	}
	if u.Scheme != "socks5" {
		return nil, errors.New("公网 Redis 需要 SOCKS5 代理，无法使用 HTTP 代理")
	}
	d, err := proxy.SOCKS5("tcp", u.Host, nil, direct)
	if err != nil {
		return nil, err
	}
	ctxDialer, ok := d.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("SOCKS5 连接不支持超时和取消")
	}
	return ctxDialer, nil
}
