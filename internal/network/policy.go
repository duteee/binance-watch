package network

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

type rule struct {
	name, port, source string
	prefix             netip.Prefix
}

func (p *Policy) addRules(raw, source string) {
	for token := range strings.SplitSeq(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(token))
		if name == "" {
			continue
		}
		r := rule{source: source}
		if prefix, err := netip.ParsePrefix(name); err == nil {
			r.prefix = prefix
		} else {
			if host, port, err := net.SplitHostPort(name); err == nil {
				name, r.port = host, port
			}
			name = strings.TrimSuffix(strings.Trim(name, "[]"), ".")
			if ip, err := netip.ParseAddr(name); err == nil {
				ip = ip.WithZone("").Unmap()
				r.prefix = netip.PrefixFrom(ip, ip.BitLen())
			} else {
				r.name = strings.TrimLeft(strings.TrimPrefix(name, "*."), ".")
				if r.name == "" {
					continue
				}
			}
		}
		p.rules = append(p.rules, r)
	}
}

// bypass returns the source of a direct route. CIDRs only apply to literal IPs.
func (p Policy) bypass(host, port string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	addr, err := netip.ParseAddr(host)
	if err == nil {
		addr = addr.WithZone("").Unmap()
		if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() {
			return "内网规则"
		}
	} else {
		if !strings.Contains(host, ".") {
			return "内网规则"
		}
		for _, suffix := range []string{".localhost", ".local", ".lan", ".internal", ".localdomain", ".home.arpa"} {
			if strings.HasSuffix(host, suffix) {
				return "内网规则"
			}
		}
	}
	for _, r := range p.rules {
		if r.port != "" && r.port != port {
			continue
		}
		if r.name == "*" || r.prefix.Contains(addr) ||
			(!addr.IsValid() && r.name != "" && (host == r.name || strings.HasSuffix(host, "."+r.name))) {
			return r.source
		}
	}
	return ""
}

func (p Policy) route(host, port string, livePrivate bool) (*url.URL, error) {
	if err := p.Validate(livePrivate); err != nil || p.proxy == nil {
		return nil, err
	}
	if source := p.bypass(host, port); source != "" {
		if livePrivate {
			return nil, fmt.Errorf("%s 与实盘私有连接 %s 冲突，请移除相应直连规则", source, net.JoinHostPort(host, port))
		}
		return nil, nil
	}
	return p.URL(), nil
}

// CheckPrivate checks the same route at startup and when opening an account.
// All supported production REST and private WebSocket origins use TLS on 443.
func (p Policy) CheckPrivate(hosts ...string) error {
	for _, host := range hosts {
		if _, err := p.route(host, "443", true); err != nil {
			return err
		}
	}
	return nil
}
