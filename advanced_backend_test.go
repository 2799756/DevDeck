package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWeekTokens 验证跨年、空白日、多 Agent 与全历史总量汇总。
func TestWeekTokens(t *testing.T) {
	store := &chatStore{}
	store.initUsage()
	store.usage.rows = []dailyBucket{
		{Date: "2025-12-25", Agent: "Codex", Total: 88}, {Date: "2025-12-26", Agent: "Claude Code", Total: 10},
		{Date: "2026-01-01", Agent: "Codex", Total: 3}, {Date: "2026-01-01", Agent: "Antigravity", Total: 4},
		{Date: "2026-01-02", Agent: "API", Total: 99},
	}
	if got := store.weekTokens(time.Date(2026, 1, 1, 0, 1, 0, 0, time.Local)); got != [7]int64{10, 0, 0, 0, 0, 0, 7} {
		t.Fatalf("七日用量异常 %v", got)
	}
	if got := store.totalTokens(); got != 204 {
		t.Fatalf("全历史总量异常 got=%d want=204", got)
	}
}

// TestBoundWorktree 验证工作树登记、调度、固定上下文与持久化。
func TestBoundWorktree(t *testing.T) {
	root := worktreeFixture(t)
	tree, err := createGitWorktree(t.Context(), root, filepath.Join(t.TempDir(), "linked"), "bound", true)
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"p": root}
	store := &chatStore{file: filepath.Join(t.TempDir(), "agent-sessions.json"), jobs: agentSessions{}, fixed: map[string]string{"p": strings.Repeat("字", 4001)}}
	cmd := chatCommand{ID: 1, Action: "send", Request: agentRequest{Project: "p", Lead: "Codex", Write: true, Prompt: "hello", WorktreeDir: t.TempDir()}}
	if store.handle(cmd, dirs) == nil {
		t.Fatal("未登记目录获准")
	}
	cmd.Request.WorktreeDir = strings.ToUpper(tree.Path)
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	var started bool
	store.schedule(dirs, func(q agentRequest, dir string) error {
		started = true
		if dir != tree.Path || q.Prompt != "[项目固定上下文]\n"+strings.Repeat("字", 4000)+"\n\nhello" {
			t.Fatal("目录或固定上下文不符")
		}
		return nil
	})
	s := store.find(1)
	if !started || s.Dir != tree.Path || s.Messages[0].Body != "hello" || s.belongsTo(map[string]string{"p": tree.Path}) {
		t.Fatal("会话绑定错误")
	}
	store.update(agentEvent{ID: 1, Done: true, Body: "ok"})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	chats, err := loaded.workspaceChats(dirs, 1)
	if err != nil || len(chats) != 1 || chats[0].Detached || chats[0].WorktreeDir != tree.Path {
		t.Fatal(chats, err)
	}
	cmd.Request.WorktreeDir = ""
	if err := loaded.handle(cmd, dirs); err != nil || strings.Count(loaded.queue[0].Prompt, "[项目固定上下文]") != 0 {
		t.Fatal("历史消息重复注入", err)
	}
}

// TestDelayedCompact 验证跨日、跨模型回填仍归属原压缩调用且只累计一次。
func TestDelayedCompact(t *testing.T) {
	s := &chatSession{ID: 1, Project: "p", Lead: "Codex"}
	store := &chatStore{file: filepath.Join(t.TempDir(), "agent-sessions.json"), items: []*chatSession{s}}
	now := time.Now()
	for i, used := range []int64{900, 0, 300, 200} {
		v := callStat{At: now.UnixMilli() + int64(i), Agent: "Codex", Model: "first", Stage: "回答", ContextUsed: used}
		if i == 1 {
			v.Stage = "压缩上下文"
		}
		if i > 1 {
			v.Model = "second"
			v.At = now.AddDate(0, 0, 1).UnixMilli()
		}
		store.update(agentEvent{ID: 1, Stat: &v})
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	records := loaded.find(1).Compactions
	rows := loaded.dailyBuckets()
	if len(records) != 1 || records[0].Before != 900 || records[0].After != 300 || records[0].Saved != 600 || len(rows) != 2 || rows[0].CompactSaved != 600 || rows[1].CompactSaved != 0 {
		t.Fatal(records, rows)
	}
}

// TestLocalCommitSuggest 验证暂存区为空、项目越权以及本地标题生成。
func TestLocalCommitSuggest(t *testing.T) {
	d := testDashboard(t)
	dir := worktreeFixture(t)
	d.app.projects = []Project{{ID: "p", Dir: dir}}
	path := "/api/git/commit-suggest"
	callDashboard(t, d, path, object{"project": "missing"}, 400)
	if !strings.Contains(string(callDashboard(t, d, path, object{"project": "p"}, 400)), "暂存区为空") {
		t.Fatal("未提示暂存")
	}
	writePreviewFixture(t, dir, "private_test.go", "secret")
	if _, err := runGit(t.Context(), dir, "add", "private_test.go"); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Subject, Source string
		Files           int
	}
	if json.Unmarshal(callDashboard(t, d, path, object{"project": "p"}, 200), &result) != nil || result.Files != 1 || result.Source != "local" || !strings.Contains(result.Subject, "测试") || strings.Contains(result.Subject, "private") {
		t.Fatal(result)
	}
}

// TestPrivacyCleanup 验证归档清理不会删除运行任务。
func TestPrivacyCleanup(t *testing.T) {
	d := testDashboard(t)
	d.window = &workbenchWindow{commands: make(chan chatCommand, 1)}
	path := "/api/privacy/cleanup"
	callDashboard(t, d, path, object{"target": "all"}, 400)
	callDashboard(t, d, path, object{"target": "archived"}, 200)
	store := &chatStore{file: filepath.Join(t.TempDir(), "agent-sessions.json"), items: []*chatSession{{ID: 1, Status: "已归档"}, {ID: 2, Status: "已完成"}, {ID: 3, Status: "已归档"}}, jobs: agentSessions{3: {}}}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	if err := store.handle(<-d.window.commands, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(store.file)
	if err != nil || loaded.find(1) != nil || loaded.find(2) == nil || loaded.find(3) == nil {
		t.Fatal("清理范围错误", err)
	}
}
