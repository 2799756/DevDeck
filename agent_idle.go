package main

import (
	"context"
	"strings"
	"sync"
	"time"
)

const defaultIdleMinutes = 3

// agentIdle 为整轮任务计时，命令与审批可以交叠。
type agentIdle struct {
	mu       sync.Mutex
	timer    *time.Timer
	limit    time.Duration
	deadline time.Time
	holds    map[string]bool
}

// newAgentIdle 用截止时间复核已触发的旧回调，避免重置与超时竞争。
func newAgentIdle(limit time.Duration, cancel context.CancelCauseFunc) *agentIdle {
	a := &agentIdle{limit: limit, deadline: time.Now().Add(limit), holds: make(map[string]bool)}
	a.timer = time.AfterFunc(limit, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.deadline.IsZero() && !time.Now().Before(a.deadline) {
			cancel(context.DeadlineExceeded)
		}
	})
	return a
}

// stop 结束本次调用的计时。
func (a *agentIdle) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.deadline = time.Time{}
	a.timer.Stop()
}

// activity 更新活动时间，最后一项阻塞操作结束后重新计满整个空闲期。
func (a *agentIdle) activity(key string, busy bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if key != "" {
		if busy {
			a.holds[key] = true
		} else {
			delete(a.holds, key)
		}
	}
	a.resetLocked()
}

// resetLocked 按当前暂停状态启停计时，调用方持锁。
func (a *agentIdle) resetLocked() {
	if len(a.holds) > 0 {
		a.deadline = time.Time{}
		a.timer.Stop()
		return
	}
	a.deadline = time.Now().Add(a.limit)
	a.timer.Reset(a.limit)
}

// Write 在 API 响应体持续到达时续期，不保存响应内容。
func (a *agentIdle) Write(p []byte) (int, error) {
	if len(p) > 0 {
		a.activity("", false)
	}
	return len(p), nil
}

// observe 只根据实际工作进度续期，忽略额度推送和连接重试。
func (a *agentIdle) observe(e agentEvent) {
	if e.Stat != nil {
		// 模型进程异常结束时可能缺少命令完成事件，只清除该模型的暂停项。
		a.mu.Lock()
		defer a.mu.Unlock()
		for key := range a.holds {
			if strings.HasPrefix(key, e.Agent+":") {
				delete(a.holds, key)
			}
		}
		a.resetLocked()
		return
	}
	if item := e.ActivityItem; item != nil && (item.Kind == "command" || item.Kind == "approval") {
		a.activity(e.Agent+":"+item.Kind+":"+item.ID, item.Status == "running" || item.Status == "waiting")
	} else if e.Delta != "" || e.Meter != nil || e.tasks != nil || e.ActivityItem != nil || e.Model != "" || e.steering != nil || e.Activity == "正在工作中" {
		a.activity("", false)
	}
}
