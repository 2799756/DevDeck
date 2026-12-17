package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProfileLimitSnapshot 验证逐账号检测、实时通知和移除操作不会污染其他账号或旧快照。
func TestProfileLimitSnapshot(t *testing.T) {
	p := workspacePacket{
		Profiles:      []string{"main", "second"},
		Limits:        []allowance{{Agent: "Codex", Name: "旧窗口"}, {Agent: "Antigravity", Remaining: 45}},
		ProfileLimits: map[string][]allowance{"second": {{Agent: "Codex", Remaining: 63}}},
	}
	before := p
	p.setProfileLimits("main", []accountQuota{{Label: "5 小时", Remaining: 75.5, ResetsAt: 1800000000}, {Label: "7 天", Remaining: 90}})
	if len(p.Limits) != 3 || p.Limits[0].Agent != "Antigravity" || p.Limits[1].Remaining != 75.5 || p.Limits[1].Reset != 1800000000000 {
		t.Fatalf("默认额度不匹配：%+v", p.Limits)
	}
	p.Limits = mergeCodexLimits(p.Limits, []allowance{{Agent: "Codex", Name: "每周", Remaining: 85}})
	p.setProfileLimits("second", []accountQuota{{Label: "5 小时", Remaining: 2}})
	if len(p.Limits) != 3 || p.Limits[2].Remaining != 85 || p.ProfileLimits["second"][0].Remaining != 2 {
		t.Fatal("实时额度周期重复或非默认账号覆盖默认值")
	}
	p.setProfileLimits("second", nil)
	p.setProfileLimits("main", nil)
	if len(p.ProfileLimits) != 0 || len(p.Limits) != 1 || p.Limits[0].Agent != "Antigravity" ||
		before.Limits[0].Name != "旧窗口" || before.ProfileLimits["second"][0].Remaining != 63 {
		t.Fatal("移除后仍有残留额度或历史快照被修改")
	}
}

// TestWorkbenchUpdates 验证项目刷新不会覆盖待处理的打开请求或泄露项目配置。
func TestWorkbenchUpdates(t *testing.T) {
	oldDeck, oldUpdates := deck, workspaceUpdates
	defer func() { deck, workspaceUpdates = oldDeck, oldUpdates }()
	deck = &App{projects: []Project{{ID: "one", Name: "first", Env: "private", Dir: "private"}}}
	workspaceUpdates = make(chan workspaceState, 1)
	deck.mu.Lock()
	updateWorkbenchLocked("one", true)
	deck.projects[0].Name = "updated"
	updateWorkbenchLocked("", false)
	deck.mu.Unlock()

	state := <-workspaceUpdates
	if !state.Activate || state.Select != "one" || len(state.Projects) != 1 || state.Projects[0].Name != "updated" {
		t.Fatalf("unexpected snapshot: %+v", state)
	}
	data, err := json.Marshal(state)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("invalid project payload", err)
	}
	deck.mu.Lock()
	deck.projects = nil
	updateWorkbenchLocked("", false)
	deck.mu.Unlock()
	if empty := <-workspaceUpdates; empty.Projects == nil || len(empty.Projects) != 0 {
		t.Fatal("expected empty project array")
	}
	closeWorkbench()
	if workspaceUpdates != nil {
		t.Fatal("workbench did not detach")
	}
}

// TestWorkspaceDelivery 验证管道积压和页面初始化阶段都能保留指定项目。
func TestWorkspaceDelivery(t *testing.T) {
	win := &workbenchWindow{packets: make(chan workspacePacket, 1)}
	win.enqueue(workspacePacket{State: workspaceState{Activate: true, Select: "a"}})
	win.enqueue(workspacePacket{State: workspaceState{Activate: true, Select: "b"}})
	messages := []chatMessage{{Body: "原始消息"}}
	win.enqueue(workspacePacket{Selected: 2, Chats: []chatSession{{Messages: messages}}})
	messages[0].Body = "后台更新"
	latest := <-win.packets
	if latest.Selected != 2 || latest.Chats[0].Messages[0].Body != "原始消息" {
		t.Fatal("快照未与后台隔离")
	}
	next := workspaceState{}
	next.preserveActivation(latest.State)
	if !next.Activate || next.Select != "b" {
		t.Fatalf("打开请求丢失：%+v", next)
	}
	win.enqueue(workspacePacket{})
	if (<-win.packets).State.Activate {
		t.Fatal("重复激活窗口")
	}
}

// TestWorkspaceReconnect 验证关闭窗口后任务仍在，重开时能恢复待确认操作且只响应一次。
func TestWorkspaceReconnect(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	jobCtx, stop := context.WithCancel(ctx)
	defer stop()
	job := &agentJob{project: "p", dir: dir, cancel: stop, decisions: make(chan string, 1)}
	store := &chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{7: job}, items: []*chatSession{{ID: 7, Project: "p", Dir: dir, Status: "进行中"}}}
	store.update(agentEvent{ID: 7, Approval: "审批请求"})
	updates := make(chan workspaceState, 3)
	windows := make(chan *workbenchWindow, 3)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) {
			w := &workbenchWindow{make(chan chatCommand, 3), make(chan workspacePacket, 1), make(chan struct{})}
			windows <- w
			return w, nil
		}, func(context.Context) ([]codexModel, error) { return []codexModel{{Model: "test"}}, nil })
	}()
	defer func() {
		close(updates)
		select {
		case <-exited:
		case <-ctx.Done():
			t.Error("后台未退出")
		}
	}()
	open := func() *workbenchWindow {
		updates <- workspaceState{Activate: true, Select: "p", dirs: map[string]string{"p": dir}, Projects: []workspaceProject{{ID: "p"}}}
		select {
		case w := <-windows:
			return w
		case <-ctx.Done():
			t.Fatal("窗口未打开")
			return nil
		}
	}
	read := func(w *workbenchWindow) workspacePacket {
		for {
			select {
			case p := <-w.packets:
				if p.Selected == 7 && len(p.Chats) == 1 {
					return p
				}
			case <-ctx.Done():
				t.Fatal("未收到目标会话")
			}
		}
	}
	first := open()
	first.commands <- chatCommand{Action: "select", ID: 7}
	key := read(first).Chats[0].ApprovalID
	close(first.done)
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.ParallelLimit = 6
	storeSettings(settings)
	second := open()
	current := read(second)
	if current.Limit != 6 {
		t.Fatal("工作台未应用新的并行任务上限")
	}
	if jobCtx.Err() != nil || key == "" || current.Chats[0].ApprovalID != key || current.Chats[0].Status != "待确认" {
		t.Fatal("重新打开后审批或任务丢失")
	}
	second.commands <- chatCommand{Action: "usage"}
	if snapshot := read(second); snapshot.Checking || snapshot.Rows == nil {
		t.Fatal("打开用量中心应只汇总本地记录")
	}
	second.commands <- chatCommand{ID: 7, Action: "decline", ApprovalID: key}
	select {
	case d := <-job.decisions:
		if d != "decline" {
			t.Fatal(d)
		}
	case <-ctx.Done():
		t.Fatal("审批未送达")
	}
	updates <- workspaceState{dirs: map[string]string{"p": dir + "-other"}}
	select {
	case <-jobCtx.Done():
		if ctx.Err() != nil {
			t.Fatal("更改目录后原任务仍在运行")
		}
	case <-ctx.Done():
		t.Fatal("超时")
	}
}

// TestProfileAuthGuard 验证认证只阻止该账号的请求，含默认账号、协作及续聊。
func TestProfileAuthGuard(t *testing.T) {
	p := workspacePacket{
		Configs: agentProfiles{{Name: "one"}, {Name: "two"}, {Name: "review", Claude: true}},
		Health: map[string]profileStatus{
			"one":    {Checking: true, Authenticating: true},
			"two":    {Checking: true},
			"review": {Checking: true, Authenticating: true},
		},
	}
	for _, q := range []agentRequest{
		{Lead: "Codex"},
		{Lead: "Claude Code"},
		{Lead: "Antigravity", Helper: "Codex", Profile: "one"},
		{Lead: "Codex", Profile: "two", Helper: "Antigravity", Second: "Claude Code"},
	} {
		if p.checkAgentAccounts(q, nil) == nil {
			t.Fatal("未拦截认证中的账号", q.Lead, q.Helper, q.Second)
		}
	}
	q := agentRequest{Lead: "Codex", Profile: "two"}
	if p.checkAgentAccounts(q, nil) != nil || p.checkAgentAccounts(agentRequest{Lead: "API", Profile: "one"}, nil) != nil || p.checkAgentAccounts(q, &chatSession{Profile: "one"}) == nil {
		t.Fatal("检测、非参与账号或历史绑定处理错误")
	}
	if p.checkAgentAccounts(agentRequest{Lead: "Antigravity", Effort: "high"}, nil) != nil {
		t.Fatal("其他供应商不应受残留的 Codex 选项影响")
	}
	q.Effort = "high"
	if p.checkAgentAccounts(q, nil) == nil {
		t.Fatal("未校验实际使用的 Codex 模型能力")
	}
}

// TestInstanceWorkspace 验证受限实例管理命令、默认切换与磁盘恢复，不启动真实 CLI。
func TestInstanceWorkspace(t *testing.T) {
	dir := t.TempDir()
	a, b := agentProfile{Name: "Blue", Home: t.TempDir()}, agentProfile{Name: "Green", Home: t.TempDir()}
	for file, data := range map[string]agentProfiles{"codex-allowed.json": {a, b}, "codex-profiles.json": {a}, "claude-profiles.json": {}} {
		if err := writeProfileJSON(filepath.Join(dir, file), data); err != nil {
			t.Fatal(err)
		}
	}
	store, err := loadChats(filepath.Join(dir, "agent-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	win := &workbenchWindow{make(chan chatCommand, 3), make(chan workspacePacket, 1), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true, Projects: []workspaceProject{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) { return win, nil }, nil)
	}()
	defer func() {
		close(updates)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("后台未正常结束")
		}
	}()
	seq := int64(0)
	change := func(action string, p agentProfile) workspacePacket {
		seq++
		win.commands <- chatCommand{Action: action, Config: p, SendID: seq}
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case v := <-win.packets:
				if v.Changed == seq {
					return v
				}
			case <-timer.C:
				t.Fatal("配置回执超时")
			}
		}
	}
	if v := change("addProfile", agentProfile{Name: "Other", Home: t.TempDir()}); v.ChangeError == "" {
		t.Fatal("名单外实例通过")
	}
	if v := change("addProfile", b); v.ChangeError != "" || len(v.Profiles) != 2 {
		t.Fatal("新增实例失败", v.ChangeError)
	}
	if v := change("defaultProfile", b); v.ChangeError != "" || v.Profiles[0] != b.Name {
		t.Fatal("切换默认失败")
	}
	b.Disabled = true
	if v := change("saveProfile", b); v.ChangeError != "" || len(v.Profiles) != 1 || v.Profiles[0] != a.Name {
		t.Fatal("禁用实例后仍可调用")
	}
	restored := chatStore{file: store.file}
	if err := restored.loadInstances(); err != nil || len(restored.profiles) != 2 || !restored.profiles[0].Disabled {
		t.Fatal("恢复失败", err)
	}
}
