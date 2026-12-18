package main

import (
	"context"
	"io"
	"testing"
	"time"
)

// TestHelperReuse 验证查询共用连接、异常重连、空闲回收和退出。
func TestHelperReuse(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	closed := make(chan struct{}, 4)
	starts := 0
	h := newCodexHelper(ctx, 100*time.Millisecond, func(ctx context.Context, serve func(*codexRPC) error) error {
		starts++
		defer func() { closed <- struct{}{} }()
		return serve(&codexRPC{})
	})
	var first *codexRPC
	for i := 0; i < 3; i++ {
		err := h.query(ctx, func(c *codexRPC) error {
			if i == 0 {
				first = c
			}
			if i == 1 && first != c {
				return io.ErrUnexpectedEOF
			}
			if i == 2 && first == c {
				return io.EOF
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if starts != 2 {
		t.Fatal(starts)
	}
	for range 2 {
		select {
		case <-closed:
		case <-ctx.Done():
			t.Fatal("未回收连接")
		}
	}
	if err := h.query(ctx, func(*codexRPC) error { return nil }); err != nil || starts != 3 {
		t.Fatal(err, starts)
	}
	cancel()
	<-h.done
	if h.query(context.Background(), nil) != context.Canceled {
		t.Fatal("退出后仍接收请求")
	}
}

// TestHelperCancel 确认取消正在执行的请求能打断阻塞读取。
func TestHelperCancel(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ctx, stop := context.WithCancel(parent)
	defer stop()
	h := newCodexHelper(parent, time.Minute, func(server context.Context, serve func(*codexRPC) error) error {
		stop()
		<-server.Done()
		return server.Err()
	})
	if err := h.query(ctx, nil); err != context.Canceled || parent.Err() != nil {
		t.Fatal(err)
	}
	cancel()
	<-h.done
}
