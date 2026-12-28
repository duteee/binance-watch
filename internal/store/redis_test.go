package store

import (
	"bufio"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"binance-trader/internal/network"
)

func TestRedisFramesAndConnectionReset(t *testing.T) {
	const set = "*3\r\n$3\r\nSET\r\n$9\r\nbt:latest\r\n$3\r\n币\r\n"
	const publish = "*3\r\n$7\r\nPUBLISH\r\n$12\r\nbt:snapshots\r\n$3\r\n币\r\n"
	for _, tc := range []struct {
		setReply, publishReply string
		success                bool
	}{
		{"+OK\r\n", ":0\r\n", true}, {"-ERR denied\r\n", "", false}, {"+OK\r\n", ":oops\r\n", false},
	} {
		client, server := net.Pipe()
		p := &RedisPublisher{conn: client, r: bufio.NewReader(client)}
		_ = server.SetDeadline(time.Now().Add(3 * time.Second))
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.Publish(context.Background(), []byte("币"))
		}()
		exchange := func(frame, reply string) {
			t.Helper()
			b := make([]byte, len(frame))
			if _, err := io.ReadFull(server, b); err != nil || string(b) != frame {
				t.Fatalf("RESP frame %q, %v", b, err)
			}
			if _, err := io.WriteString(server, reply); err != nil {
				t.Fatal(err)
			}
		}
		exchange(set, tc.setReply)
		if tc.publishReply != "" {
			exchange(publish, tc.publishReply)
		}
		<-done
		if (p.conn != nil) != tc.success {
			t.Fatalf("bad connection state for %+v", tc)
		}
		p.Close()
		if _, err := server.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("connection not closed: %v", err)
		}
		server.Close()
	}
}

func TestRedisSOCKS5ProxyAndReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	policy := network.Environment{}.Resolve("socks5h://"+ln.Addr().String(), nil)
	p, err := NewRedisPublisher("cache.invalid:6379", policy)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Two connections. Reuse the first one, force a failed SET, then reconnect.
	done := make(chan struct{})
	again := make(chan struct{})
	go func() {
		defer close(done)
		p.Publish(ctx, []byte("x"))
		p.Publish(ctx, []byte("x"))
		close(again)
		p.Publish(ctx, []byte("x"))
	}()
	for i := 0; i < 2; i++ {
		ln.(*net.TCPListener).SetDeadline(time.Now().Add(4 * time.Second))
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		exchange := func(want, reply string) {
			t.Helper()
			b := make([]byte, len(want))
			if _, err := io.ReadFull(conn, b); err != nil || string(b) != want {
				t.Fatalf("frame %q: %v", b, err)
			}
			if _, err := io.WriteString(conn, reply); err != nil {
				t.Fatal(err)
			}
		}
		exchange("\x05\x01\x00", "\x05\x00")
		// Domain-name ATYP and port 6379. No local resolution of cache.invalid.
		exchange("\x05\x01\x00\x03\x0dcache.invalid\x18\xeb", "\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x50")
		const set = "*3\r\n$3\r\nSET\r\n$9\r\nbt:latest\r\n$1\r\nx\r\n"
		exchange(set, "+OK\r\n")
		exchange("*3\r\n$7\r\nPUBLISH\r\n$12\r\nbt:snapshots\r\n$1\r\nx\r\n", ":1\r\n")
		if i == 0 {
			exchange(set, "-ERR reset\r\n")
			select {
			case <-again:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	select {
	case <-done:
		if p.conn == nil {
			t.Fatal("failed to restore Redis connection")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
