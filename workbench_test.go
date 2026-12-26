package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 工作树中的引用候选应来自当前工作树，不能丢弃结果或返回主目录的同名路径。
func TestWorkspaceWorktreeMentions(t *testing.T) {
	main := worktreeFixture(t)
	tree := filepath.Join(t.TempDir(), "中文 tree")
	if _, err := createGitWorktree(t.Context(), main, tree, "test-mentions", true); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree, "src/分支.go", "package main")
	writePreviewFixture(t, main, "src/主目录.go", "package main")
	store := &chatStore{file: filepath.Join(t.TempDir(), "history.json"), items: []*chatSession{
		{ID: 7, Project: "p", ProjectRoot: main, Dir: tree, WorktreeDir: tree, Status: "已完成"},
	}}
	win := &workbenchWindow{make(chan chatCommand, 3), make(chan workspacePacket, 1), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true, dirs: map[string]string{"p": main}, Projects: []workspaceProject{{ID: "p"}}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) { return win, nil },
			func(context.Context) ([]codexModel, error) { return nil, nil })
	}()
	defer func() { close(updates); <-done }()
	win.commands <- chatCommand{Action: "select", ID: 7}
	win.commands <- chatCommand{Action: "mentions", ID: 7, Request: agentRequest{Project: "p", Prompt: "src"}}
	timeout := time.After(6 * time.Second)
	for {
		select {
		case packet := <-win.packets:
			if packet.MentionProject != "p" || packet.MentionQuery != "src" {
				continue
			}
			if !slices.Contains(packet.MentionFiles, "src/分支.go") || slices.Contains(packet.MentionFiles, "src/主目录.go") {
				t.Fatal("引用目录错误", packet.MentionFiles)
			}
			return
		case <-timeout:
			t.Fatal("未收到工作树文件候选")
		}
	}
}

// TestWorkspaceModelCache 验证首包读取缓存、自动查询去重及手动刷新失败保留目录。
func TestWorkspaceModelCache(t *testing.T) {
	dir := t.TempDir()
	p := agentProfile{Name: "Blue", Home: t.TempDir()}
	cache, finish := openModelCache(dir, true)
	cache.Entries[codexCacheKey(p.Home)] = modelSnapshot{Saved: time.Now(), Codex: []codexModel{{Model: "cached"}}}
	cache.save()
	finish()
	store, err := loadChats(filepath.Join(dir, "agent-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.profiles = agentProfiles{p}
	win := &workbenchWindow{make(chan chatCommand, 3), make(chan workspacePacket, 1), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
	done := make(chan struct{})
	calls := make(chan struct{}, 3)
	go func() {
		defer close(done)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) { return win, nil }, func(context.Context) ([]codexModel, error) {
			calls <- struct{}{}
			return nil, errors.New("offline")
		})
	}()
	defer func() { close(updates); <-done }()
	read := func() workspacePacket {
		select {
		case v := <-win.packets:
			if len(v.Models) != 1 || v.Models[0].Model != "cached" {
				t.Fatal("未保留缓存模型")
			}
			return v
		case <-time.After(3 * time.Second):
			t.Fatal("未收到模型列表")
			return workspacePacket{}
		}
	}
	read()
	cmd := chatCommand{Action: "instanceModels", Request: agentRequest{Profile: p.Name}}
	win.commands <- cmd
	read()
	if len(calls) != 0 {
		t.Fatal("新鲜缓存不应请求 CLI")
	}
	cmd.Force = true
	win.commands <- cmd
	for read().ModelError == "" {
	}
	if len(calls) != 1 {
		t.Fatal("强制刷新次数异常")
	}
}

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

// TestAccountSetupWorkspace 在空目录模拟安装失败、重试识别和未完成的授权，不运行真实客户端。
func TestAccountSetupWorkspace(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = nil
	storeSettings(settings)
	store := &chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	win := &workbenchWindow{make(chan chatCommand, 1), make(chan workspacePacket, 1), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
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
			t.Error("工作台未正常退出")
		}
	}()
	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("未收到对应的账号回执")
			}
		}
	}
	first := await(func(p workspacePacket) bool { return p.InstanceReady })
	if len(first.Configs) != 0 || len(first.MissingCLI) != 3 {
		t.Fatal("未隔离本机账号或程序，停止测试")
	}
	win.commands <- chatCommand{Action: "openCLI", SendID: 100, Request: agentRequest{Lead: "Antigravity"}}
	agy := await(func(p workspacePacket) bool { return p.CLISeq == 100 && p.CLIBusy == "" })
	if agy.CLIMessage == "" || strings.Contains(agy.CLIMessage, dir) {
		t.Fatal("授权启动失败后应释放账号锁且不暴露程序路径")
	}
	install := func(seq int64) workspacePacket {
		win.commands <- chatCommand{Action: "installCLI", SendID: seq, Request: agentRequest{Lead: "Claude Code"}}
		return await(func(p workspacePacket) bool { return p.CLISeq == seq && p.CLIBusy == "" })
	}
	if p := install(101); p.CLIMessage == "" || p.CLIAgent != "Claude Code" || !slices.Contains(p.MissingCLI, "Claude Code") {
		t.Fatal("安装失败的回执缺少状态或来源")
	}
	win.commands <- chatCommand{Action: "addLoginProfile", SendID: 102, Config: agentProfile{Name: "Test", Claude: true}}
	added := await(func(p workspacePacket) bool { return p.Changed == 102 })
	if added.ChangeError != "" || len(added.Configs) != 1 || added.Configs[0].Home == "" {
		t.Fatal("未成功分配登录账号", added.ChangeError)
	}
	win.commands <- chatCommand{Action: "loginProfile", Request: agentRequest{Profile: "Test"}}
	failed := await(func(p workspacePacket) bool { h, ok := p.Health["Test"]; return ok && !h.Checking })
	if failed.Health["Test"].Login != "未登录" || failed.Health["Test"].Authenticating || strings.Contains(failed.Notice, dir) {
		t.Fatal("授权未完成后应允许重试，且不能展示本机路径")
	}
	if err := os.WriteFile(filepath.Join(dir, "claude.exe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if p := install(103); p.CLIMessage != "" || slices.Contains(p.MissingCLI, "Claude Code") || len(p.Configs) != 1 {
		t.Fatal("重试前应重新识别已安装的组件，并保留已有账号")
	}
}

// TestInstanceWorkspace 验证实例管理命令、默认切换与磁盘恢复，不启动真实 CLI。
func TestInstanceWorkspace(t *testing.T) {
	dir := t.TempDir()
	a, b := agentProfile{Name: "Blue", Home: t.TempDir()}, agentProfile{Name: "Green", Home: t.TempDir()}
	for file, data := range map[string]agentProfiles{"codex-profiles.json": {a}, "claude-profiles.json": {}} {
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
	if v := change("addProfile", agentProfile{Name: "Other", Home: a.Home}); v.ChangeError == "" {
		t.Fatal("重复目录实例通过")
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

// TestWorkbenchProbeFallbackLogin 验证工作台账号探测在无具体登录提示时填充兜底文案且保留端点摘要。
func TestWorkbenchProbeFallbackLogin(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = nil
	storeSettings(settings)

	home := filepath.Join(dir, "agent-homes", "codex-relay")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	tomlData := renderCodexConfigTOML("https://relay.example.com/v1", false, "RelayA", "gpt-5.3-codex", "")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), tomlData, 0600); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]agentProfiles{
		"codex-profiles.json":  {{Name: "RelayA", Home: home}},
		"claude-profiles.json": {},
	} {
		if err := writeProfileJSON(filepath.Join(dir, file), data); err != nil {
			t.Fatal(err)
		}
	}
	store, err := loadChats(filepath.Join(dir, "agent-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	win := &workbenchWindow{make(chan chatCommand, 3), make(chan workspacePacket, 4), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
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
			t.Error("工作台未正常退出")
		}
	}()
	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("等待探测回执超时")
			}
		}
	}
	await(func(p workspacePacket) bool { return p.InstanceReady })
	win.commands <- chatCommand{Action: "probeProfile", Request: agentRequest{Profile: "RelayA"}}
	checked := await(func(p workspacePacket) bool {
		h, ok := p.Health["RelayA"]
		return ok && !h.Checking && h.Checked != ""
	})
	got := checked.Health["RelayA"]
	if got.Login != "暂时无法连接，请重试" || !got.Managed || got.Provider != "RelayA" || got.ServiceHost != "relay.example.com" || got.BaseURL != "https://relay.example.com/v1" {
		t.Fatalf("工作台探测失败兜底异常：%+v", got)
	}
}

// TestQuotaWindowParsingAndReplace 验证窗口周期解析与单提供方额度替换不会误伤其他提供方或旧快照。
func TestQuotaWindowParsingAndReplace(t *testing.T) {
	for label, want := range map[string]int64{
		"5h": 300, "5 小时": 300, "daily": 1440, "每日": 1440, "weekly": 10080, "每周": 10080, "7 天": 10080, "30 分钟": 30, "unknown": 0,
	} {
		if got := parseQuotaWindowMins(label); got != want {
			t.Fatalf("parseQuotaWindowMins(%q) = %d, want %d", label, got, want)
		}
	}
	orig := []allowance{{Agent: "Codex", Name: "5 小时", Remaining: 60, WindowMins: 300}, {Agent: "Antigravity", Name: "Pro 5h", Remaining: 80}}
	next := replaceAgentLimits(orig, "Codex", []allowance{{Agent: "Codex", Name: "5 小时", Remaining: 55, WindowMins: 300}})
	if len(next) != 2 || orig[0].Remaining != 60 || next[0].Agent != "Antigravity" || next[1].Remaining != 55 {
		t.Fatalf("replaceAgentLimits 异常：orig=%+v next=%+v", orig, next)
	}
	if msg := classifyQuotaError("Codex", t.Context(), context.DeadlineExceeded, "").Error(); !strings.Contains(msg, "超时") {
		t.Fatalf("超时错误分类异常：%s", msg)
	}
	if msg := classifyQuotaError("Antigravity", t.Context(), nil, `{"error":"unauthenticated"}`).Error(); !strings.Contains(msg, "未登录") {
		t.Fatalf("未登录错误分类异常：%s", msg)
	}
}

// TestStreamingQuotaRefreshAndCache 验证分平台流式返回、失败保留上次缓存与单平台定向刷新。
func TestStreamingQuotaRefreshAndCache(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	for _, exe := range []string{"codex.exe", "agy.exe"} {
		if err := os.WriteFile(filepath.Join(dir, exe), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = nil
	storeSettings(settings)

	origCodex, origAgy := fetchCodexLimits, fetchAgyLimits
	defer func() { fetchCodexLimits, fetchAgyLimits = origCodex, origAgy }()

	agyGate := make(chan struct{})
	codexCalls, agyCalls := 0, 0
	var codexErr, agyErr error
	fetchCodexLimits = func(ctx context.Context, _ *codexHelper) ([]allowance, error) {
		codexCalls++
		if codexErr != nil {
			return nil, codexErr
		}
		return []allowance{{Agent: "Codex", Name: "5 小时", Remaining: 63, Reset: time.Now().Add(50 * time.Minute).UnixMilli(), WindowMins: 300}}, nil
	}
	fetchAgyLimits = func(ctx context.Context, _ string) ([]allowance, error) {
		agyCalls++
		select {
		case <-agyGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if agyErr != nil {
			return nil, agyErr
		}
		return []allowance{{Agent: "Antigravity", Name: "Gemini 5h", Remaining: 82, Reset: time.Now().Add(3 * time.Hour).UnixMilli(), WindowMins: 300}}, nil
	}

	home := t.TempDir()
	for file, data := range map[string]agentProfiles{
		"codex-profiles.json":  {{Name: "Main", Home: home}},
		"claude-profiles.json": {},
	} {
		if err := writeProfileJSON(filepath.Join(dir, file), data); err != nil {
			t.Fatal(err)
		}
	}
	store, err := loadChats(filepath.Join(dir, "agent-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	win := &workbenchWindow{make(chan chatCommand, 4), make(chan workspacePacket, 4), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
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
			t.Error("工作台未正常退出")
		}
	}()
	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("等待额度回执超时")
			}
		}
	}
	await(func(p workspacePacket) bool { return p.InstanceReady })

	// 1. 触发全量刷新：Codex 立即返回并渲染，无需等待仍在阻塞的 Antigravity。
	win.commands <- chatCommand{Action: "refreshUsage"}
	mid := await(func(p workspacePacket) bool {
		return p.QuotaStatus["Codex"].UpdatedAt > 0 && !p.QuotaStatus["Codex"].Checking && p.QuotaStatus["Antigravity"].Checking
	})
	if !mid.Checking || len(mid.Limits) != 1 || mid.Limits[0].Agent != "Codex" || mid.Limits[0].WindowMins != 300 {
		t.Fatalf("Codex 应优先流式回传：%+v %+v", mid.Limits, mid.QuotaStatus)
	}

	// 放行 Antigravity 后两者均完成。
	close(agyGate)
	allDone := await(func(p workspacePacket) bool {
		return !p.Checking && p.QuotaStatus["Antigravity"].UpdatedAt > 0
	})
	if len(allDone.Limits) != 2 {
		t.Fatalf("全部完成后应包含两个提供方额度：%+v", allDone.Limits)
	}

	// 2. 单平台定向刷新失败：仅重查 Codex，保留原 Codex 与 Antigravity 缓存，同时记录脱敏错误。
	codexErr = context.DeadlineExceeded
	prevUpdated := allDone.QuotaStatus["Codex"].UpdatedAt
	win.commands <- chatCommand{Action: "refreshUsage", Request: agentRequest{Lead: "Codex"}}
	failed := await(func(p workspacePacket) bool {
		return !p.Checking && p.QuotaStatus["Codex"].Error != ""
	})
	if codexCalls != 2 || agyCalls != 1 {
		t.Fatalf("单平台刷新不应重复查 Antigravity：codex=%d agy=%d", codexCalls, agyCalls)
	}
	if len(failed.Limits) != 2 || failed.QuotaStatus["Codex"].UpdatedAt != prevUpdated {
		t.Fatalf("刷新失败应保留原缓存与上次更新时间：limits=%+v status=%+v", failed.Limits, failed.QuotaStatus)
	}

	// 3. 明确授权失效或令牌被撤销：立即清空旧 Codex 额度缓存，保留 Antigravity 额度。
	codexErr = errors.New("未登录或授权已过期，请先登录 Codex")
	win.commands <- chatCommand{Action: "refreshUsage", Request: agentRequest{Lead: "Codex"}}
	revoked := await(func(p workspacePacket) bool {
		return !p.Checking && p.QuotaStatus["Codex"].UpdatedAt == 0 && strings.Contains(p.QuotaStatus["Codex"].Error, "授权已过期")
	})
	if len(revoked.Limits) != 1 || revoked.Limits[0].Agent != "Antigravity" {
		t.Fatalf("授权失效时应清空 Codex 旧缓存并保留其他平台：limits=%+v status=%+v", revoked.Limits, revoked.QuotaStatus)
	}
}

// TestCancelLoginProfile 验证取消等待浏览器登录时能立即终止阻塞的授权流程并恢复可操作状态。
func TestCancelLoginProfile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "stub.go")
	if err := os.WriteFile(src, []byte("package main\nimport \"time\"\nfunc main(){ time.Sleep(30 * time.Second) }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	goBin, err := filepath.Abs(filepath.Join(".tools", "go", "bin", "go.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(goBin); err != nil {
		t.Skip("未找到本地 go.exe 工具链")
	}
	stubExe := filepath.Join(dir, "claude.exe")
	if out, err := exec.Command(goBin, "build", "-o", stubExe, src).CombinedOutput(); err != nil {
		t.Fatalf("编译假授权程序失败：%v %s", err, out)
	}
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = map[string]string{"Claude Code": stubExe}
	storeSettings(settings)
	store := &chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	win := &workbenchWindow{make(chan chatCommand, 2), make(chan workspacePacket, 4), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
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
			t.Error("工作台未正常退出")
		}
	}()
	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("未收到对应的账号回执")
			}
		}
	}
	await(func(p workspacePacket) bool { return p.InstanceReady })
	win.commands <- chatCommand{Action: "addLoginProfile", SendID: 201, Config: agentProfile{Name: "CancelTest", Claude: true}}
	await(func(p workspacePacket) bool { return p.Changed == 201 })
	win.commands <- chatCommand{Action: "loginProfile", Request: agentRequest{Profile: "CancelTest"}}
	await(func(p workspacePacket) bool {
		h := p.Health["CancelTest"]
		return h.Authenticating && h.Login == "等待浏览器登录"
	})
	win.commands <- chatCommand{Action: "cancelLogin", Request: agentRequest{Profile: "CancelTest"}}
	canceled := await(func(p workspacePacket) bool {
		h, ok := p.Health["CancelTest"]
		return ok && !h.Authenticating && !h.Checking
	})
	if canceled.Health["CancelTest"].Login != "未登录" || canceled.Notice != "已取消登录" {
		t.Fatalf("取消登录后应恢复未登录并提示已取消：health=%+v notice=%q", canceled.Health["CancelTest"], canceled.Notice)
	}
}
