package store

import (
	"bufio"
	"context"
	"io"
	"net"
	"testing"
	"time"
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
