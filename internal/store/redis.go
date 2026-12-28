package store

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/network"
)

// RedisPublisher 可选 Redis 快照发布：REDIS_ADDR 非空时启用。
// 存储最新快照到 bt:latest，并 PUBLISH 到频道 bt:snapshots。
// 使用最小 RESP 客户端（无第三方依赖），断线自动重连。
type RedisPublisher struct {
	addr string
	dial func(context.Context, string, string) (net.Conn, error)
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

// Validate the selected route before any account is restored. No I/O here.
func NewRedisPublisher(addr string, policy network.Policy) (*RedisPublisher, error) {
	if addr == "" {
		return nil, nil
	}
	dialer, err := policy.TCPDialer(addr)
	if err != nil {
		return nil, err
	}
	return &RedisPublisher{addr: addr, dial: dialer.DialContext}, nil
}

func (p *RedisPublisher) resetLocked() {
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn, p.r = nil, nil
	}
}

func (p *RedisPublisher) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetLocked()
}

// Both supported commands have one short, single-line RESP reply.
func (p *RedisPublisher) callLocked(ctx context.Context, cmd, key, payload string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("*3\r\n")
	for _, arg := range []string{cmd, key, payload} {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(arg), arg)
	}
	if _, err := io.WriteString(p.conn, b.String()); err != nil {
		return err
	}
	reply, err := p.r.ReadSlice('\n')
	if err != nil {
		return err
	}
	line := string(reply)
	if cmd == "SET" && line == "+OK\r\n" {
		return nil
	}
	if cmd == "PUBLISH" && strings.HasPrefix(line, ":") && strings.HasSuffix(line, "\r\n") {
		if _, err := strconv.ParseUint(line[1:len(line)-2], 10, 64); err == nil {
			return nil
		}
	}
	return fmt.Errorf("unexpected Redis %s reply", cmd)
}

func (p *RedisPublisher) publishLocked(ctx context.Context, payload string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if p.conn == nil {
		conn, err := p.dial(ctx, "tcp", p.addr)
		if err != nil {
			return err
		}
		p.conn, p.r = conn, bufio.NewReader(conn)
	}
	deadline, _ := ctx.Deadline()
	if err := p.conn.SetDeadline(deadline); err != nil {
		return err
	}
	if err := p.callLocked(ctx, "SET", "bt:latest", payload); err != nil {
		return err
	}
	return p.callLocked(ctx, "PUBLISH", "bt:snapshots", payload)
}

// Publish runs in the snapshot worker, independently of the trading ledger.
func (p *RedisPublisher) Publish(ctx context.Context, payload []byte) {
	if p == nil || ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.publishLocked(ctx, string(payload)); err != nil {
		p.resetLocked()
		slog.Debug("Redis 快照发布失败，下次发布时重新连接")
	}
}
