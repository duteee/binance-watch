package market

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func streamTrafficSource(url string) trafficSource {
	switch {
	case strings.Contains(url, "@bookTicker"):
		return trafficBook
	case strings.Contains(url, "@miniTicker"):
		return trafficMini
	case strings.Contains(url, "@ticker"), strings.Contains(url, "!ticker@arr"):
		return trafficTicker
	default:
		return trafficOther
	}
}

// 策略连接通过 SUBSCRIBE 动态更新。同一连接有多类流时整体计入混合项，
// 不按消息数猜测压缩后的字节占比，也不为统计额外拆分连接。
func quoteTrafficSource(plan quotePlan) trafficSource {
	source := trafficOther
	for name := range plan {
		var kind trafficSource
		switch {
		case strings.HasSuffix(name, "@trade"), strings.HasSuffix(name, "@aggTrade"):
			kind = trafficTrade
		case strings.HasSuffix(name, "@optionTrade"):
			kind = trafficOptionTrade
		case strings.HasSuffix(name, "@markPrice@1s"), strings.HasSuffix(name, "@optionMarkPrice"):
			kind = trafficMark
		default:
			return trafficStrategy
		}
		if source != trafficOther && kind != source {
			return trafficStrategy
		}
		source = kind
	}
	return source
}

// 只包装最底层 TCP，保留原拨号器、代理、超时、TLS 校验、HTTP/2 复用及 WS
// 压缩。握手与 TLS 记录按传输字节统计，不重复累计解压后的帧或响应体。
type trafficDial func(context.Context, string, string) (net.Conn, error)

func (m *TrafficMeter) dial(source trafficSource, dial trafficDial) trafficDial {
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		c := &trafficConn{Conn: conn, meter: m}
		c.setSource(source)
		return c, nil
	}
}

type trafficConn struct {
	net.Conn
	meter  *TrafficMeter
	source atomic.Pointer[trafficCounters]
	mu     sync.Mutex // 仅在连接分类变化与关闭时持有；不包围任何网络读写。
	closed bool
}

func reclassifyQuoteTraffic(c net.Conn, plan quotePlan) {
	if secure, ok := c.(*tls.Conn); ok {
		c = secure.NetConn()
	}
	if measured, ok := c.(*trafficConn); ok {
		measured.setSource(quoteTrafficSource(plan))
	}
}

func (c *trafficConn) setSource(src trafficSource) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	dst := &c.meter.sources[src]
	if old := c.source.Swap(dst); old != nil {
		if old == dst {
			return
		}
		old.connections.Add(-1)
	}
	dst.connections.Add(1)
}

func (c *trafficConn) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.source.Load().connections.Add(-1)
	}
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *trafficConn) Read(buf []byte) (int, error) {
	n, err := c.Conn.Read(buf)
	if n > 0 {
		c.source.Load().record(time.Now(), int64(n), 0)
	}
	return n, err
}

func (c *trafficConn) Write(buf []byte) (int, error) {
	n, err := c.Conn.Write(buf)
	if n > 0 {
		c.source.Load().record(time.Now(), 0, int64(n))
	}
	return n, err
}
