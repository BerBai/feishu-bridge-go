package feishu

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// 读追踪连接：每次成功读到字节必须刷新 lastRead，这是帧静默判活的信号源。
func TestReadTrackingConnUpdatesOnRead(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	var last atomic.Int64
	tracked := &readTrackingConn{Conn: client, lastRead: &last}
	defer tracked.Close()

	go func() { _, _ = server.Write([]byte("pong")) }()
	buf := make([]byte, 4)
	if _, err := tracked.Read(buf); err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	if got := last.Load(); got == 0 {
		t.Fatal("读到字节后 lastRead 应被打点")
	} else if age := time.Since(time.Unix(0, got)); age > 5*time.Second {
		t.Fatalf("lastRead 应为刚刚，age=%v", age)
	}
}

// WSDialer 的 NetDialContext 必须返回读追踪连接且拨通即打点，
// 否则 listen 的帧静默自退拿不到信号、或在握手期误判。
func TestWSDialerTracksReads(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_, _ = conn.Write([]byte("hi"))
			_ = conn.Close()
		}
	}()

	c := &Client{}
	d := c.WSDialer()
	if d.NetDialContext == nil {
		t.Fatal("WSDialer 应设置 NetDialContext")
	}
	conn, err := d.NetDialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	defer conn.Close()
	if _, ok := conn.(*readTrackingConn); !ok {
		t.Fatalf("拨号应返回 readTrackingConn，got %T", conn)
	}
	if c.WSLastReadAt().IsZero() {
		t.Fatal("拨通即应打点 WSLastReadAt")
	}
	buf := make([]byte, 2)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	if age := time.Since(c.WSLastReadAt()); age > 5*time.Second {
		t.Fatalf("读后 WSLastReadAt 应刷新，age=%v", age)
	}
}
