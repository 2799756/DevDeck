package main

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// TestAgentIdle 用虚拟时间覆盖持续输出、重叠命令、审批与恢复后的超时。
func TestAgentIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		idle := newAgentIdle(3*time.Minute, cancel)
		defer idle.stop()
		for range 20 {
			time.Sleep(2 * time.Minute)
			idle.observe(agentEvent{Delta: "x"})
		}
		cmd := beginActivity("1", "command", "")
		other := beginActivity("2", "command", "")
		approval := beginActivity("3", "approval", "")
		approval.Status = "waiting"
		idle.observe(agentEvent{ActivityItem: &cmd})
		time.Sleep(time.Hour)
		idle.observe(agentEvent{ActivityItem: &other})
		idle.observe(agentEvent{ActivityItem: cmd.finish(nil)})
		time.Sleep(time.Hour)
		idle.observe(agentEvent{ActivityItem: &approval})
		idle.observe(agentEvent{ActivityItem: other.finish(nil)})
		time.Sleep(time.Hour)
		idle.observe(agentEvent{ActivityItem: approval.finish(nil)})
		time.Sleep(3*time.Minute - time.Second)
		if ctx.Err() != nil {
			t.Fatal("活动或等待中被中断")
		}
		idle.observe(agentEvent{Activity: "连接异常，Codex 正在重试"})
		time.Sleep(time.Second)
		synctest.Wait()
		if context.Cause(ctx) != context.DeadlineExceeded {
			t.Fatal("空闲未超时")
		}
	})
}

// TestAgentIdleHelpers 验证协作者退出只清理自己的暂停项。
func TestAgentIdleHelpers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		idle := newAgentIdle(time.Minute, cancel)
		defer idle.stop()
		cmd := beginActivity("1", "command", "")
		idle.observe(agentEvent{Agent: "Codex", ActivityItem: &cmd})
		idle.observe(agentEvent{Agent: "Antigravity", ActivityItem: &cmd})
		idle.observe(agentEvent{Agent: "Codex", Stat: &callStat{}})
		time.Sleep(time.Hour)
		if ctx.Err() != nil {
			t.Fatal("另一个命令仍在执行")
		}
		idle.observe(agentEvent{Agent: "Antigravity", Stat: &callStat{}})
		time.Sleep(2 * time.Minute)
		if context.Cause(ctx) != context.DeadlineExceeded {
			t.Fatal("协作结束后未恢复计时")
		}
	})
}

// TestAgentIdleMigration 验证旧默认值迁移和新版自定义设置。
func TestAgentIdleMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "profiles.json")
	profiles := agentProfiles{{Name: "a", Home: t.TempDir(), Timeout: 30}, {Name: "b", Home: t.TempDir(), Timeout: 30, IdleTimeoutMode: true}, {Name: "c", Home: t.TempDir(), Timeout: 10}}
	if err := writeProfileJSON(file, profiles); err != nil {
		t.Fatal(err)
	}
	got, err := loadProfiles(file)
	if err != nil || got[0].Timeout != 3 || got[1].Timeout != 30 || got[2].Timeout != 10 {
		t.Fatal(got, err)
	}
}
