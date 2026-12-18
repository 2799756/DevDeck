package main

import (
	"context"
	"os"
	"time"
)

type codexProbe struct {
	ctx    context.Context
	run    func(*codexRPC) error
	result chan error
}

type codexHelper struct {
	requests chan codexProbe
	done     chan struct{}
}

type probeServer func(context.Context, func(*codexRPC) error) error

// startCodexProbe 启动独立于聊天的只读查询服务，桌面句柄与进程同寿命。
func startCodexProbe(dir string) probeServer {
	return func(ctx context.Context, serve func(*codexRPC) error) error {
		ctx, release := queryDesktop(ctx)
		defer release()
		_, err := agentTransport(ctx, agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
			c, err := connectCodex(r, w)
			if err != nil {
				return "", err
			}
			return "", serve(c)
		})
		return err
	}
}

// newCodexHelper 串行复用一个工作台的查询连接，空闲时释放整个作业。
func newCodexHelper(ctx context.Context, idle time.Duration, start probeServer) *codexHelper {
	h := &codexHelper{make(chan codexProbe), make(chan struct{})}
	go func() {
		defer close(h.done)
		for {
			select {
			case <-ctx.Done():
				return
			case q := <-h.requests:
				h.serve(ctx, idle, start, q)
			}
		}
	}()
	return h
}

// serve 查询超时会中断管道。复用失效时仅对只读请求重连一次。
func (h *codexHelper) serve(parent context.Context, idle time.Duration, start probeServer, q codexProbe) {
	for {
		if err := q.ctx.Err(); err != nil {
			q.result <- err
			return
		}
		ctx, cancel := context.WithCancel(parent)
		stop := context.AfterFunc(q.ctx, cancel)
		retry := false
		err := start(ctx, func(c *codexRPC) error {
			reused := false
			for {
				err := q.run(c)
				if !stop() || q.ctx.Err() != nil {
					return q.ctx.Err()
				}
				if err != nil {
					retry = reused
					return err
				}
				q.result <- nil
				q = codexProbe{}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(idle):
					return nil
				case q = <-h.requests:
					reused = true
					stop = context.AfterFunc(q.ctx, cancel)
				}
			}
		})
		stop()
		cancel()
		if q.result == nil {
			return
		}
		if !retry || parent.Err() != nil {
			q.result <- err
			return
		}
	}
}

// query 已提交的回调结束后才返回，避免调用方并发读取结果。
func (h *codexHelper) query(ctx context.Context, run func(*codexRPC) error) error {
	q := codexProbe{ctx, run, make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.done:
		return context.Canceled
	case h.requests <- q:
		return <-q.result
	}
}
