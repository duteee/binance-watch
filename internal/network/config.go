// Package network selects the service's outbound routes. It never changes
// process-wide transports or performs DNS lookups to classify destinations.
package network

import (
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Environment is captured by config.Load. A zero value reads no process settings.
type Environment struct {
	address, source, exclusions, scope string
}

func (e Environment) WithPrivateTraffic() Environment { e.scope = "all"; return e }

func envValue(key string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(strings.ToUpper(key)))
}

func ReadEnvironment() Environment {
	e := Environment{exclusions: envValue("no_proxy"), scope: strings.TrimSpace(os.Getenv("BT_PROXY_SCOPE"))}
	for _, key := range []string{"socks5_proxy", "https_proxy", "http_proxy", "all_proxy"} {
		if key == "http_proxy" && os.Getenv("REQUEST_METHOD") != "" {
			continue
		}
		if v := envValue(key); v != "" {
			e.address, e.source = v, key
			break
		}
	}
	return e
}

// Policy is immutable. Invalid settings remain errors on every transport,
// including constructors which cannot return a configuration error.
type Policy struct {
	proxy         *url.URL
	source, scope string
	rules         []rule
	err           error
}

func (e Environment) Resolve(address string, noProxy []string) Policy {
	p := Policy{source: "market.proxyUrl", scope: e.scope}
	if p.scope != "" && p.scope != "all" {
		p.err = errors.New("BT_PROXY_SCOPE 仅支持 all 或留空")
		return p
	}
	address = strings.TrimSpace(address)
	if address == "" {
		address, p.source = e.address, e.source
	}
	if address == "" {
		if p.scope == "all" {
			p.err = errors.New("BT_PROXY_SCOPE=all 要求提供有效的代理地址")
		}
		return p
	}
	p.proxy, p.err = parseProxy(address, p.source)
	for _, entry := range noProxy {
		p.addRules(entry, "market.noProxy")
	}
	p.addRules(e.exclusions, "no_proxy")
	return p
}

func parseProxy(raw, source string) (*url.URL, error) {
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

func (p Policy) Validate(live bool) error {
	if p.err != nil {
		return p.err
	}
	if live && p.proxy != nil && p.scope != "all" {
		return errors.New("实盘或存量配对退出使用代理需显式设置 BT_PROXY_SCOPE=all")
	}
	return nil
}

func (p Policy) URL() *url.URL {
	if p.proxy == nil {
		return nil
	}
	u := *p.proxy
	return &u
}

func (p Policy) Source() string { return p.source }

func (p Policy) Scope() string {
	if p.scope == "" {
		return "default"
	}
	return p.scope
}

func (p Policy) RuleCount() int { return len(p.rules) }
