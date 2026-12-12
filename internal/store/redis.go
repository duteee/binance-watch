package store

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
)

// RedisPublisher 可选 Redis 快照发布：REDIS_ADDR 非空时启用。
// 存储最新快照到 bt:latest，并 PUBLISH 到频道 bt:snapshots。
// 使用最小 RESP 客户端（无第三方依赖），断线自动重连。
type RedisPublisher struct {
	addr string
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

func NewRedisPublisher(addr string) *RedisPublisher {
	if addr == "" {
		return nil
	}
	return &RedisPublisher{addr: addr}
}

func (p *RedisPublisher) enabled() bool { return p != nil && p.addr != "" }

func (p *RedisPublisher) dialLocked() error {
	conn, err := net.DialTimeout("tcp", p.addr, 3*time.Second)
	if err != nil {
		return err
	}
	p.conn = conn
	p.r = bufio.NewReader(conn)
	return nil
}

// callLocked 以 RESP 数组编码发送并读一行回复；任一步失败即置空连接，下次调用自动重连。
func (p *RedisPublisher) callLocked(args ...string) error {
	if p.conn == nil {
		if err := p.dialLocked(); err != nil {
			return err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "*%d`B`r`B`n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d`B`r`B`n%s`B`r`B`n", len(a), a)
	}
	_ = p.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := p.conn.Write([]byte(b.String())); err != nil {
		p.conn = nil
		return err
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := p.r.ReadString(10)
	if err != nil {
		p.conn = nil
	}
	return err
}

// Publish 发布快照 JSON 到 Redis（失败仅日志，绝不阻塞主链路）。
func (p *RedisPublisher) Publish(ctx context.Context, payload []byte) {
	if !p.enabled() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = ctx
	if err := p.callLocked("SET", "bt:latest", string(payload)); err != nil {
		slog.Debug("redis SET failed", "err", err)
		return
	}
	if err := p.callLocked("PUBLISH", "bt:snapshots", string(payload)); err != nil {
		slog.Debug("redis PUBLISH failed", "err", err)
	}
}
