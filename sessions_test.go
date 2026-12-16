package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDuplicateBatch 验证重复编号不会先删除有效会话再返回错误。
func TestDuplicateBatch(t *testing.T) {
	s := &chatSession{ID: 1, Status: "已归档"}
	store := &chatStore{items: []*chatSession{s}}
	if err := store.handle(chatCommand{Action: "deleteMany", IDs: []int{1, 1}}, nil); err == nil || store.find(1) != s {
		t.Fatal("重复编号应在删除前拒绝", err)
	}
}

// TestStandaloneChat 使用临时目录验证独立执行、历史恢复和关联项目。
func TestStandaloneChat(t *testing.T) {
	base := t.TempDir()
	dirs := map[string]string{standaloneChat: filepath.Join(base, "chat-workspaces")}
	store := &chatStore{file: filepath.Join(base, "agent-sessions.json"), jobs: agentSessions{}, limit: 2}
	for id := 1; id <= 2; id++ {
		if err := store.handle(chatCommand{Action: "send", ID: id, Request: agentRequest{Project: standaloneChat, Lead: "Codex", Prompt: "你好"}}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	started := 0
	store.schedule(dirs, func(q agentRequest, dir string) error {
		if dir != chatDir(dirs[standaloneChat], q.ID) || !validDir(dir) {
			t.Fatal(dir)
		}
		started++
		return nil
	})
	if started != 2 || store.find(1).Dir == store.find(2).Dir {
		t.Fatal("独立工作目录无效")
	}
	for _, s := range store.items {
		s.Status = "已完成"
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := loaded.workspaceChats(dirs, 1)
	if err != nil || len(rows) != 2 || rows[0].Detached || rows[1].Detached {
		t.Fatal(rows, err)
	}
	dirs["p"] = t.TempDir()
	if err := loaded.handle(chatCommand{Action: "relink", ID: 1, Request: agentRequest{Project: "p"}}, dirs); err != nil {
		t.Fatal(err)
	}
	if s := loaded.find(1); s.Dir != dirs["p"] || s.Project != "p" || len(s.Messages) == 0 || s.Messages[0].Context || s.Write {
		t.Fatal(s)
	}
}

// TestArchivedSend 验证续聊受活跃上限约束，入队后沿用原线程。
func TestArchivedSend(t *testing.T) {
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Privacy.MaxSessions = 20
	storeSettings(settings)
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 1, Project: "p", Dir: dir, Lead: "Codex", Thread: "old", Status: "已归档", Previous: "已完成"}
	store := &chatStore{items: []*chatSession{s}}
	for i := 0; i < settings.Privacy.MaxSessions; i++ {
		store.items = append(store.items, &chatSession{Project: "p", Dir: dir, Status: "已完成"})
	}
	cmd := chatCommand{Action: "send", ID: 1, SendID: 2, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "继续"}}
	if err := store.handle(cmd, dirs); err == nil || s.Status != "已归档" || s.Previous != "已完成" || len(store.queue) != 0 {
		t.Fatal("超出上限时应保留归档")
	}
	store.items = store.items[:settings.Privacy.MaxSessions]
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if s.Status != "等待中" || s.Previous != "" || len(store.queue) != 1 || store.queue[0].Thread != "old" {
		t.Fatal("续聊未恢复原会话")
	}
}

// TestTurnHelpers 验证同一会话可按消息切换协作者，且不会续接过期线程。
func TestTurnHelpers(t *testing.T) {
	dir := t.TempDir()
	s := &chatSession{ID: 1, Lead: "Codex", Thread: "old", Project: "p", Dir: dir, Messages: []chatMessage{{Body: "第一轮", Context: true}}}
	store := &chatStore{items: []*chatSession{s}}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Project: "p", Lead: "Codex", Helper: "Claude Code", Prompt: "@Claude 检查接口"}}
	for _, helper := range []string{"Claude Code", ""} {
		cmd.Request.Helper = helper
		if err := store.handle(cmd, map[string]string{"p": dir}); err != nil {
			t.Fatal(err)
		}
		q := store.queue[0]
		if s.Helper != helper || q.Helper != helper || s.Thread != "" || q.Thread != "" || !strings.Contains(q.Prompt, "第一轮") {
			t.Fatal("协作切换后会话或历史异常")
		}
		store.queue = nil
		s.Status = "已完成"
		cmd.Request.Prompt = "继续"
	}
}

// TestHistoryMigration 验证旧文件迁移、按需读取和删除后不重复导入。
func TestHistoryMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	data, _ := json.Marshal([]chatSession{{ID: 1, Project: "a", Dir: dir, Status: "失败", Messages: []chatMessage{{Body: "历史"}}}, {ID: 2, Project: "a", Dir: dir, Status: "等待中", Messages: []chatMessage{{Body: "未完成", User: true, Context: true}}}})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	if store.find(2).Status != "失败" || store.find(2).Messages[0].Context {
		t.Fatal("未清理中断上下文")
	}
	old, _ := os.ReadFile(path)
	if string(old) != string(data) {
		t.Fatal("原历史被修改")
	}
	store, err = loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	if !store.find(1).lazy || store.find(1).Messages != nil {
		t.Fatal("启动时加载了正文")
	}
	chats, err := store.workspaceChats(nil, 1)
	if err != nil || len(chats) != 2 || !chats[1].Detached || chats[1].Messages[0].Body != "历史" {
		t.Fatal(chats, err)
	}
	for _, op := range []string{"archiveMany", "deleteMany"} {
		if err = store.handle(chatCommand{Action: op, IDs: []int{1, 2}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	after, err := loadChats(path)
	if err != nil || len(after.items) != 0 {
		t.Fatal("旧会话被重新导入", err)
	}
}

// TestDetachedAndRestore 验证脱离项目的会话不占名额，恢复状态和重新关联互相独立。
func TestDetachedAndRestore(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	store := &chatStore{jobs: agentSessions{}}
	for i := 1; i <= 100; i++ {
		store.items = append(store.items, &chatSession{ID: i, Project: "old", Dir: "old", Status: "超时", Thread: "private", Write: true, Messages: []chatMessage{{Context: true}}})
	}
	if err := store.handle(chatCommand{Action: "send", ID: 101, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "测试"}}, dirs); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"archive", "relink", "restore"} {
		if err := store.handle(chatCommand{Action: action, ID: 1, Request: agentRequest{Project: "p"}}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	s := store.find(1)
	if s.Write || s.Thread != "" || s.Status != "超时" || s.Messages[0].Context || s.Dir != dir {
		t.Fatal(s)
	}
}

// TestQueueIsolation 验证同目录并行、并发限制、目录变化与停止。
func TestQueueIsolation(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir, "q": dir}
	store := &chatStore{jobs: agentSessions{}, limit: 2}
	for i := 1; i <= 4; i++ {
		project := "p"
		if i == 3 {
			project = "q"
		}
		err := store.handle(chatCommand{Action: "send", ID: i, Request: agentRequest{Project: project, Lead: "Codex", Prompt: "任务", Write: i <= 2}}, dirs)
		if err != nil {
			t.Fatal(err)
		}
	}
	start := func(q agentRequest, dir string) error {
		store.jobs[q.ID] = &agentJob{dir: dir, cancel: func() {}}
		return nil
	}
	store.schedule(dirs, start)
	if len(store.jobs) != 2 || store.jobs[1] == nil || store.jobs[2] == nil || len(store.queue) != 2 {
		t.Fatal(store.queue)
	}
	delete(store.jobs, 1)
	store.update(agentEvent{ID: 1, Stage: "已停止", Done: true})
	if store.find(1).Status != "已停止" || store.find(1).Messages[0].Context {
		t.Fatal("停止状态错误")
	}
	dirs["q"] = "changed"
	store.schedule(dirs, start)
	if store.find(3).Status != "已停止" || store.jobs[4] == nil {
		t.Fatal("排队项目变化后启动错误")
	}
}

// TestDiagnosticPrivacy 诊断仅保留分类，不暴露标准错误原文。
func TestDiagnosticPrivacy(t *testing.T) {
	var d diagnosticTail
	d.Write([]byte(strings.Repeat("a", 40000)))
	d.Write([]byte("unauthorized token=secret"))
	if len(d) > 16<<10 || strings.Contains(d.summary(), "secret") || !strings.Contains(d.summary(), "登录") {
		t.Fatal(d.summary())
	}
}

// TestSaveOnlyChanged 验证并发偏好持久化，更新其他会话不会改写未加载的正文。
func TestSaveOnlyChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.json")
	store, _ := loadChats(path)
	store.items = []*chatSession{{ID: 1, Status: "已完成", Messages: []chatMessage{{Body: "旧消息"}}}, {ID: 2, Status: "失败"}}
	store.limit = 5
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store, err := loadChats(path)
	if err != nil || store.capacity() != 5 {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("CREATE TRIGGER guard BEFORE UPDATE ON sessions WHEN OLD.id=1 BEGIN SELECT RAISE(ABORT,'重写了无关会话'); END"); err != nil {
		t.Fatal(err)
	}
	if err := store.ensureBody(store.find(2)); err != nil {
		t.Fatal(err)
	}
	store.update(agentEvent{ID: 2, Done: true, Body: "新消息"})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	if !store.find(1).lazy {
		t.Fatal("加载了无关会话")
	}
}

// TestNestedWriteRoots 验证父子双向互斥和同名前缀的兄弟目录并行。
func TestNestedWriteRoots(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "app")
	sub := filepath.Join(app, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	s := &chatStore{jobs: agentSessions{1: &agentJob{dir: app}}, items: []*chatSession{{ID: 1, Write: true}}}
	if !s.writeConflict(root) || !s.writeConflict(sub) || s.writeConflict(filepath.Join(root, "app2")) {
		t.Fatal("目录边界错误")
	}
	s.items[0].Write = false
	if s.writeConflict(root) {
		t.Fatal("只读任务不应互斥")
	}
}

// TestBrokenIndexIsolation 验证坏记录保留，健康会话可以发送并重新加载。
func TestBrokenIndexIsolation(t *testing.T) {
	dir := t.TempDir()
	store := &chatStore{file: filepath.Join(dir, "history")}
	for i := 1; i <= 3; i++ {
		store.items = append(store.items, &chatSession{ID: i, Lead: "Codex", Project: "p", Dir: dir})
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE sessions SET header='broken' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	s, err := loadChats(store.file)
	if err != nil || s.skippedSessions != 1 || len(s.items) != 2 {
		t.Fatal(s, err)
	}
	for _, id := range []int{2, 1, 3, 4} {
		err = s.handle(chatCommand{Action: "send", ID: id, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "hello"}}, map[string]string{"p": dir})
		if (err != nil) != (id == 2) {
			t.Fatal(id, err)
		}
	}
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	again, err := loadChats(store.file)
	if err != nil || len(again.items) != 3 || again.skippedSessions != 1 {
		t.Fatal(again, err)
	}
	var raw string
	if e := again.db.QueryRow("SELECT header FROM sessions WHERE id=2").Scan(&raw); e != nil || raw != "broken" {
		t.Fatal("坏记录被覆盖")
	}
}

// TestCompactQueue 验证压缩沿用原模型、原生线程，且不能申请项目写权限。
func TestCompactQueue(t *testing.T) {
	dir := t.TempDir()
	s := &chatSession{ID: 1, Lead: "Codex", Model: "m", Thread: "t", Project: "p", Dir: dir, Messages: []chatMessage{{Body: "历史问题", User: true, Context: true}}}
	store := &chatStore{items: []*chatSession{s}}
	dirs := map[string]string{"p": dir}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Compact: true, Project: "p", Lead: "Codex", Model: "other", Write: true}}
	if store.handle(cmd, dirs) == nil {
		t.Fatal("允许写入压缩")
	}
	cmd.Request.Write = false
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	q := store.queue[0]
	if q.Thread != "t" || q.Model != "m" || q.Write || !q.Compact {
		t.Fatal("压缩身份异常")
	}
	store.stop(s)
	if !s.Messages[0].Context {
		t.Fatal("取消压缩误删历史问题")
	}
	snapshot := store.snapshot(dirs, 1)[0]
	if snapshot.Thread != "" || !snapshot.Native {
		t.Fatal("原生会话状态异常")
	}
}

// TestNoReplay 同一发送编号和重复的原生线程都不能重新调用。
func TestNoReplay(t *testing.T) {
	dir := t.TempDir()
	s := &chatSession{ID: 1, Thread: "t", Project: "p", Lead: "Codex", Dir: dir, SendID: 7}
	st := &chatStore{items: []*chatSession{s}}
	cmd := chatCommand{ID: 1, Action: "send", SendID: 7, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "x"}}
	dirs := map[string]string{"p": dir}
	if st.handle(cmd, dirs) == nil {
		t.Fatal("重复调用")
	}
	cmd.SendID++
	st.items = append(st.items, &chatSession{ID: 2, Thread: "t", Lead: "Codex"})
	if st.handle(cmd, dirs) == nil || len(st.queue) > 0 {
		t.Fatal("重复线程")
	}
}

// TestPlanReadOnly 规划提示只能进入只读调用，禁止同时申请写入。
func TestPlanReadOnly(t *testing.T) {
	dir := t.TempDir()
	store := &chatStore{}
	dirs := map[string]string{"p": dir}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Lead: "Codex", Project: "p", Prompt: "重构", Plan: true, Write: true}}
	if store.handle(cmd, dirs) == nil {
		t.Fatal("规划模式允许写入")
	}
	cmd.Request.Write = false
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(store.queue[0].Prompt, "只读") || store.queue[0].Write {
		t.Fatal("未应用只读计划")
	}
}

// TestForkHistory 分支只带截止点前的有效文本，不带原生会话、权限或用量。
func TestForkHistory(t *testing.T) {
	d := t.TempDir()
	dirs := map[string]string{"p": d}
	parent := &chatSession{ID: 1, SendID: 10, Project: "p", Dir: d, Lead: "Codex", Thread: "old", Write: true, Stats: []callStat{{}}, Messages: []chatMessage{{Context: true, User: true, Body: "first"}, {Body: "private"}, {Context: true, Body: "answer"}, {Context: true, Body: "later"}}}
	st := &chatStore{file: filepath.Join(d, "sessions"), items: []*chatSession{parent}}
	cmd := chatCommand{Action: "fork", ID: 1, ForkID: 2, SendID: 9, Index: 2}
	if st.handle(cmd, dirs) == nil {
		t.Fatal("过期快照")
	}
	cmd.SendID = 10
	if err := st.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	s, err := loadChats(st.file)
	if err != nil {
		t.Fatal(err)
	}
	child := s.find(2)
	if child == nil || s.ensureBody(child) != nil || child.Thread != "" || child.Write || len(child.Stats) > 0 || len(child.Messages) != 2 || child.ForkOf != 1 {
		t.Fatal("分支未隔离")
	}
	if err = s.handle(chatCommand{Action: "send", ID: 2, Request: agentRequest{Lead: "Codex", Project: "p", Prompt: "next"}}, dirs); err != nil {
		t.Fatal(err)
	}
	q := s.queue[0]
	if q.Thread != "" || !strings.Contains(q.Prompt, "first") || !strings.Contains(q.Prompt, "answer") || strings.Contains(q.Prompt, "later") || strings.Contains(q.Prompt, "private") {
		t.Fatal(q.Prompt)
	}
}

// TestPlanProgress 清单过滤代码块，重启保留进度，拒绝旧版本操作。
func TestPlanProgress(t *testing.T) {
	d := t.TempDir()
	s := &chatSession{ID: 1, Project: "p", Dir: d, planning: true}
	st := &chatStore{items: []*chatSession{s}, file: filepath.Join(d, "sessions")}
	st.update(agentEvent{ID: 1, Done: true, Body: "- [ ] 分析\n~~~\n- [ ] 代码\n~~~\n- [x] 构建"})
	if len(s.Steps) != 2 || s.Steps[1].Done {
		t.Fatal(s.Steps)
	}
	cmd := chatCommand{Action: "step", ID: 1, PlanID: "stale"}
	dirs := map[string]string{"p": d}
	if st.handle(cmd, dirs) == nil {
		t.Fatal("过期任务")
	}
	cmd.PlanID = s.PlanID
	if err := st.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	next, err := loadChats(st.file)
	if err != nil || !next.find(1).Steps[0].Done {
		t.Fatal("进度未恢复")
	}
}

// TestLogRedaction 过滤常见凭据及多行私钥，保留有用的错误行。
func TestLogRedaction(t *testing.T) {
	got := redactExcerpt("error\rAuthorization: Bearer hidden\npassword=hidden\nhttps://user:hidden@example.com")
	if strings.Contains(got, "hidden") || !strings.Contains(got, "error") || strings.Contains(redactExcerpt("-----BEGIN PRIVATE KEY-----\nsecretdata"), "secretdata") {
		t.Fatal("日志过滤失败")
	}
}
