package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// initSwitchGitRepo 创建带一次提交和工作区未暂存改动的临时 Git 仓库，用于验证实时 Diff 摘要。
func initSwitchGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "DevDeck Test"},
		{"config", "user.email", "test@devdeck.local"},
	} {
		if _, err := runGit(t.Context(), dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(t.Context(), dir, "add", "main.go"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(t.Context(), dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("package main\nfunc main() { println(\"updated\") }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestInPlaceSwitchRoundTrip 验证 CLI 往返切换、状态重置、结构化首轮上下文桥接、次轮原生续接及 SQLite 持久化。
func TestInPlaceSwitchRoundTrip(t *testing.T) {
	dir := initSwitchGitRepo(t)
	dirs := map[string]string{"p": dir}
	pDefault := agentProfile{Name: "default", Home: t.TempDir()}
	pWork := agentProfile{Name: "work", Home: t.TempDir()}
	cMain := agentProfile{Name: "claude-a", Home: t.TempDir(), Claude: true}
	dbFile := filepath.Join(t.TempDir(), "history.json")
	store := &chatStore{
		file:     dbFile,
		managed:  true,
		profiles: agentProfiles{pDefault, pWork, cMain},
		jobs:     agentSessions{},
	}

	// 第 1 轮：Codex (default) 建立原生线程、用量基线及操作活动。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 1,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "default", Prompt: "实现登录接口并补充测试"},
	}, dirs); err != nil {
		t.Fatal("Turn 1 失败:", err)
	}
	store.queue = nil
	s := store.find(1)
	s.Status = "进行中"
	store.update(agentEvent{ID: 1, Agent: "Codex", Thread: "codex-thread-1"})
	store.update(agentEvent{
		ID: 1, Agent: "Codex",
		ActivityItem: &agentActivity{
			ID: "a1", Kind: "edit", Title: "处理文件变更", Status: "done",
			Files: []activityFile{{Path: "main.go", Kind: "update", Added: 10, Deleted: 2}},
		},
	})
	store.update(agentEvent{
		ID: 1, Agent: "Codex",
		ActivityItem: &agentActivity{ID: "a2", Kind: "command", Title: "执行命令 · go test ./...", Status: "done"},
		verification: &testVerification{Status: "passed", Command: "go test ./..."},
	})
	store.update(agentEvent{
		ID: 1, Agent: "Codex",
		Stat:  &callStat{Agent: "Codex", Stage: "回答", Tokens: &tokenCount{Total: 1200}},
		Meter: &codexTokens{Total: &tokenCount{Total: 1200}},
	})
	store.update(agentEvent{ID: 1, Agent: "Codex", Stage: "回答", Body: "已完成 main.go 登录接口初稿。", Done: true})
	if s.Thread != "codex-thread-1" || s.Baseline == nil || s.Baseline.Total != 1200 {
		t.Fatalf("Turn 1 状态异常: thread=%q baseline=%v", s.Thread, s.Baseline)
	}

	// 第 2 轮：原地切换 Codex -> Claude Code（AllowSwitch: true）。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 2, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "审查边界条件并继续优化"},
	}, dirs); err != nil {
		t.Fatal("Turn 2 切换失败:", err)
	}
	if len(store.queue) != 1 {
		t.Fatalf("期望队列 1 条，实际 %d", len(store.queue))
	}
	q2 := store.queue[0]
	store.queue = nil
	if s.Lead != "Claude Code" || s.ClaudeProfile != "claude-a" || s.ClaudeKey != cMain.binding() {
		t.Fatalf("Lead 或 Claude 实例未更新: lead=%q profile=%q", s.Lead, s.ClaudeProfile)
	}
	if s.Thread != "" || s.Baseline != nil || s.ClaudeCost != nil || q2.Thread != "" || q2.baseline != nil {
		t.Fatalf("切换后未重置原生线程与计费基线: s.Thread=%q q.Thread=%q baseline=%v", s.Thread, q2.Thread, s.Baseline)
	}
	// 检查时间线切换标记在用户消息之前。
	if len(s.Messages) < 4 {
		t.Fatalf("消息数不足: %d", len(s.Messages))
	}
	marker := s.Messages[len(s.Messages)-2]
	userMsg := s.Messages[len(s.Messages)-1]
	if marker.Role != "switch" || !marker.Done || marker.Label != "上下文交接" || marker.Context || marker.User || !strings.Contains(marker.Body, "Codex → Claude Code") {
		t.Fatalf("切换标记异常: %+v", marker)
	}
	if !userMsg.User || !userMsg.Context || userMsg.Body != "审查边界条件并继续优化" {
		t.Fatalf("切换后的用户消息异常: %+v", userMsg)
	}
	// 检查首轮结构化上下文桥接内容。
	for _, want := range []string{
		"[交接说明]",
		"[前序操作与文件改动摘要]",
		"main.go",
		"go test ./...",
		"最近验证：passed",
		"当前工作区 Git 状态",
		"notes.txt",
		"未暂存 Diff 统计",
		"[历史对话]",
		"实现登录接口并补充测试",
		"已完成 main.go 登录接口初稿。",
		"当前请求：\n审查边界条件并继续优化",
	} {
		if !strings.Contains(q2.Prompt, want) {
			t.Fatalf("Turn 2 首轮上下文桥接缺少 %q:\n%s", want, q2.Prompt)
		}
	}

	// 模拟 Turn 2 完成，回写 Claude 新原生线程与累计费用。
	s.Status = "进行中"
	cost1 := 0.08
	store.update(agentEvent{ID: 1, Agent: "Claude Code", Thread: "11111111-1111-1111-1111-111111111111"})
	store.update(agentEvent{ID: 1, Agent: "Claude Code", Stat: &callStat{Agent: "Claude Code", Stage: "回答", USD: &cost1}})
	store.update(agentEvent{ID: 1, Agent: "Claude Code", Stage: "回答", Body: "已补充空密码校验边界。", Done: true})
	if s.Thread != "11111111-1111-1111-1111-111111111111" || s.ClaudeCost == nil || *s.ClaudeCost != 0.08 {
		t.Fatalf("Turn 2 原生线程未回写: thread=%q cost=%v", s.Thread, s.ClaudeCost)
	}

	// 第 3 轮：继续使用 Claude Code（AllowSwitch: false）应走原生续接，不再重复拼本地历史。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 3,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "再检查错误码"},
	}, dirs); err != nil {
		t.Fatal("Turn 3 原生续接失败:", err)
	}
	q3 := store.queue[0]
	store.queue = nil
	if q3.Thread != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("Turn 3 未续接新原生线程: %q", q3.Thread)
	}
	if strings.Contains(q3.Prompt, "[交接说明]") || strings.Contains(q3.Prompt, "[历史对话]") {
		t.Fatalf("Turn 3 原生续接不应重复注入本地历史:\n%s", q3.Prompt)
	}
	s.Status = "进行中"
	cost2 := 0.12
	store.update(agentEvent{ID: 1, Agent: "Claude Code", Stat: &callStat{Agent: "Claude Code", Stage: "回答", resumed: true, USD: &cost2}})
	store.update(agentEvent{ID: 1, Agent: "Claude Code", Stage: "回答", Body: "错误码全部符合约定。", Done: true})

	// 第 4 轮：切回 Codex 并更换为 work 实例，验证往返保留前面全部对话。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 4, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "work", Prompt: "做最终回归验证"},
	}, dirs); err != nil {
		t.Fatal("Turn 4 切回 Codex 失败:", err)
	}
	q4 := store.queue[0]
	store.queue = nil
	if s.Lead != "Codex" || s.Profile != "work" || s.ProfileKey != pWork.binding() || s.Thread != "" || s.ClaudeCost != nil || q4.Thread != "" {
		t.Fatalf("Turn 4 切回状态异常: lead=%q profile=%q thread=%q cost=%v", s.Lead, s.Profile, s.Thread, s.ClaudeCost)
	}
	for _, want := range []string{"实现登录接口并补充测试", "已补充空密码校验边界。", "错误码全部符合约定。", "做最终回归验证"} {
		if !strings.Contains(q4.Prompt, want) {
			t.Fatalf("Turn 4 往返切换缺少前序对话 %q", want)
		}
	}
	s.Status = "已完成"

	// 验证 Role: "switch" 标记写入 SQLite 并在重载后完整恢复。
	if err := store.save(); err != nil {
		t.Fatal("保存 SQLite 失败:", err)
	}
	reloaded, err := loadChats(dbFile)
	if err != nil {
		t.Fatal("重载 SQLite 失败:", err)
	}
	rs := reloaded.find(1)
	if rs == nil || reloaded.ensureBody(rs) != nil {
		t.Fatal("重载会话正文失败")
	}
	switchCount := 0
	for _, m := range rs.Messages {
		if m.Role == "switch" {
			switchCount++
			if !m.Done || m.Context || m.User || m.Label != "上下文交接" {
				t.Fatalf("重载后 switch 消息字段丢失: %+v", m)
			}
		}
	}
	if switchCount != 2 {
		t.Fatalf("期望重载后保留 2 条切换标记，实际 %d 条", switchCount)
	}
}

// TestSameVendorAccountSwitch 验证同厂商 Codex / Antigravity 账号原地切换、无变化不重置以及 checkAgentAccounts。
func TestSameVendorAccountSwitch(t *testing.T) {
	dir := initSwitchGitRepo(t)
	dirs := map[string]string{"p": dir}
	pDefault := agentProfile{Name: "default", Home: t.TempDir()}
	pWork := agentProfile{Name: "work", Home: t.TempDir()}
	store := &chatStore{
		managed:  true,
		profiles: agentProfiles{pDefault, pWork},
		jobs:     agentSessions{},
	}

	// Codex 同厂商换号：AllowSwitch=false 必须拦截，AllowSwitch=true 正常切换并生成「上下文交接」标记。
	s := &chatSession{
		ID: 1, Project: "p", Dir: dir, WorktreeDir: dir, ProjectRoot: dir,
		Lead: "Codex", Profile: "default", ProfileKey: pDefault.binding(),
		Thread: "codex-old", Baseline: &tokenCount{Total: 500}, Status: "已完成",
		Messages: []chatMessage{
			{Label: "你", Body: "检查配置", User: true, Context: true},
			{Label: "Codex · 回答", Body: "已检查", Context: true},
		},
	}
	store.items = []*chatSession{s}

	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 1,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "work", Prompt: "继续"},
	}, dirs); err == nil {
		t.Fatal("AllowSwitch=false 时不应允许切换 Codex 账号")
	}

	// 同账号发送 AllowSwitch=true 不应误清空原生线程或插入切换标记。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 2, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "default", Prompt: "同账号继续"},
	}, dirs); err != nil {
		t.Fatal("同账号续聊失败:", err)
	}
	if store.queue[0].Thread != "codex-old" || s.Thread != "codex-old" {
		t.Fatalf("未实际换号却清空了原生线程: q=%q s=%q", store.queue[0].Thread, s.Thread)
	}
	store.queue = nil
	s.Status = "已完成"

	// 切换到 work 账号。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 3, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "work", Prompt: "换号继续"},
	}, dirs); err != nil {
		t.Fatal("AllowSwitch=true 切换 Codex 账号失败:", err)
	}
	q := store.queue[0]
	store.queue = nil
	if s.Profile != "work" || s.ProfileKey != pWork.binding() || s.Thread != "" || s.Baseline != nil || q.Thread != "" {
		t.Fatalf("Codex 换号状态错误: profile=%q thread=%q", s.Profile, s.Thread)
	}
	marker := s.Messages[len(s.Messages)-2]
	if marker.Role != "switch" || !marker.Done || marker.Label != "上下文交接" || !strings.Contains(marker.Body, "Codex (default) → Codex (work)") {
		t.Fatalf("Codex 换号标记异常: %+v", marker)
	}
	if !strings.Contains(q.Prompt, "[交接说明]") || !strings.Contains(q.Prompt, "已检查") {
		t.Fatalf("Codex 换号未注入首轮上下文:\n%s", q.Prompt)
	}

	// 验证 workbench.go 的 checkAgentAccounts 在 AllowSwitch=true 时按目标账号校验登录与模型目录。
	pkt := workspacePacket{
		Configs: store.profiles,
		Health: map[string]profileStatus{
			"default": {Authenticating: true},
			"work":    {Authenticating: false},
		},
		Catalogs: map[string]instanceCatalog{
			"work": {Models: []codexModel{{Model: "gpt-5", SupportedReasoningEfforts: []struct{ ReasoningEffort string }{{ReasoningEffort: "high"}}}}},
		},
	}
	oldSession := &chatSession{Lead: "Codex", Profile: "default"}
	if err := pkt.checkAgentAccounts(agentRequest{Lead: "Codex", Profile: "work", Model: "gpt-5", Effort: "high", AllowSwitch: false}, oldSession); err == nil {
		t.Fatal("AllowSwitch=false 时应继续校验原会话账号状态")
	}
	if err := pkt.checkAgentAccounts(agentRequest{Lead: "Codex", Profile: "work", Model: "gpt-5", Effort: "high", AllowSwitch: true}, oldSession); err != nil {
		t.Fatalf("AllowSwitch=true 应校验目标账号 work: %v", err)
	}

	// Antigravity 同厂商换号：通过 agyLabels 显示可读名称，AllowSwitch=false 拦截、AllowSwitch=true 放行。
	agyA, _ := agyIdentity("Signed in as alice@example.invalid (Google OAuth).")
	agyB, _ := agyIdentity("Signed in as bob@example.invalid (Google OAuth).")
	store.setAgyLabels([]agyAccount{{ID: agyA, Label: "工作"}, {ID: agyB, Label: "私人"}})
	sAgy := &chatSession{
		ID: 2, Project: "p", Dir: dir, Lead: "Antigravity", AgyProfile: agyA, Thread: "agy-sess-1", Status: "已完成",
		Messages: []chatMessage{{Label: "你", Body: "分析构建日志", User: true, Context: true}},
	}
	store.items = append(store.items, sAgy)
	if err := store.handle(chatCommand{
		Action: "send", ID: 2, SendID: 1,
		Request: agentRequest{Project: "p", Lead: "Antigravity", agyProfile: agyB, Prompt: "继续"},
	}, dirs); err == nil {
		t.Fatal("AllowSwitch=false 时不应允许 Antigravity 换号")
	}
	if err := store.handle(chatCommand{
		Action: "send", ID: 2, SendID: 2, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Antigravity", agyProfile: agyB, Prompt: "用新账号接手"},
	}, dirs); err != nil {
		t.Fatal("AllowSwitch=true Antigravity 换号失败:", err)
	}
	if sAgy.AgyProfile != agyB || sAgy.Thread != "" || store.queue[0].Thread != "" {
		t.Fatalf("Antigravity 换号状态错误: profile=%q thread=%q", sAgy.AgyProfile, sAgy.Thread)
	}
	agyMarker := sAgy.Messages[len(sAgy.Messages)-2]
	if agyMarker.Role != "switch" || agyMarker.Label != "上下文交接" || !strings.Contains(agyMarker.Body, "Antigravity (工作) → Antigravity (私人)") {
		t.Fatalf("Antigravity 换号标记异常: %+v", agyMarker)
	}
}

// TestInPlaceSwitchSafetyGuardrails 验证 API 隔离、原生压缩、排队追加、待发队列与归档会话的安全边界。
func TestInPlaceSwitchSafetyGuardrails(t *testing.T) {
	dir := initSwitchGitRepo(t)
	dirs := map[string]string{"p": dir}
	pDefault := agentProfile{Name: "default", Home: t.TempDir()}
	pWork := agentProfile{Name: "work", Home: t.TempDir()}
	cMain := agentProfile{Name: "claude-a", Home: t.TempDir(), Claude: true}
	store := &chatStore{
		managed:  true,
		profiles: agentProfiles{pDefault, pWork, cMain},
		relays: []relayAccount{
			{relayInfo: relayInfo{ID: "r1", Name: "R1", Base: "https://example.invalid/v1", Model: "m1", Protocol: "chat"}, Key: "k1"},
			{relayInfo: relayInfo{ID: "r2", Name: "R2", Base: "https://example.invalid/v1", Model: "m2", Protocol: "chat"}, Key: "k2"},
		},
		jobs: agentSessions{},
	}

	// 1. API <-> CLI 与 API 换 RelayID，即便 AllowSwitch=true 也必须拦截。
	sAPI := &chatSession{
		ID: 1, Project: "p", Dir: dir, Lead: "API", RelayID: "r1", Status: "已完成",
		Messages: []chatMessage{{Label: "你", Body: "hello", User: true, Context: true}},
	}
	sCLI := &chatSession{
		ID: 2, Project: "p", Dir: dir, Lead: "Codex", Profile: "default", ProfileKey: pDefault.binding(),
		Thread: "t-cli", Status: "已完成",
		Messages: []chatMessage{{Label: "你", Body: "hello", User: true, Context: true}},
	}
	store.items = []*chatSession{sAPI, sCLI}

	for _, tc := range []struct {
		name string
		cmd  chatCommand
	}{
		{"API转CLI无RelayID", chatCommand{Action: "send", ID: 1, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "Codex", Profile: "default", Prompt: "x"}}},
		{"API转CLI带RelayID", chatCommand{Action: "send", ID: 1, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "Codex", RelayID: "r1", Prompt: "x"}}},
		{"API换RelayID", chatCommand{Action: "send", ID: 1, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "API", RelayID: "r2", Prompt: "x"}}},
		{"CLI转API", chatCommand{Action: "send", ID: 2, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "API", RelayID: "r1", Prompt: "x"}}},
		{"Compact切Lead", chatCommand{Action: "send", ID: 2, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "Antigravity", Compact: true}}},
		{"Compact换账号", chatCommand{Action: "send", ID: 2, SendID: 1, AllowSwitch: true, Request: agentRequest{Project: "p", Lead: "Codex", Profile: "work", Compact: true}}},
		{"未授权切Lead", chatCommand{Action: "send", ID: 2, SendID: 1, AllowSwitch: false, Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "x"}}},
	} {
		if err := store.handle(tc.cmd, dirs); err == nil {
			t.Fatalf("%s 未被拦截", tc.name)
		}
	}
	if sAPI.Lead != "API" || sCLI.Lead != "Codex" || sCLI.Thread != "t-cli" || len(sCLI.Messages) != 1 {
		t.Fatal("被拒绝的请求意外修改了会话状态")
	}

	// 验证 API 正常续聊绝不注入本地 Git 或项目活动摘要。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 2,
		Request: agentRequest{Project: "p", Lead: "API", RelayID: "r1", Prompt: "继续聊天"},
	}, dirs); err != nil {
		t.Fatal("API 正常续聊失败:", err)
	}
	if strings.Contains(store.queue[0].Prompt, "Git") || strings.Contains(store.queue[0].Prompt, "前序操作") || strings.Contains(store.queue[0].Prompt, "main.go") {
		t.Fatalf("API 提示词泄露了工作区信息:\n%s", store.queue[0].Prompt)
	}
	store.queue = nil

	// 2. 存在待发队列 Follows、运行中或已归档会话禁止原地切换。
	sCLI.Follows = []followEntry{{ID: 10, Prompt: "queued", Paused: true}}
	if err := store.handle(chatCommand{
		Action: "send", ID: 2, SendID: 2, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "切"},
	}, dirs); err == nil {
		t.Fatal("存在待发队列时不应允许切换")
	}
	sCLI.Follows = nil

	sCLI.Status = "已归档"
	if err := store.handle(chatCommand{
		Action: "send", ID: 2, SendID: 2, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "切"},
	}, dirs); err == nil {
		t.Fatal("已归档会话不应允许直接切换")
	}

	// 3. 运行中 enqueueFollow 锁定 s.Lead 且忽略 Request.AllowSwitch。
	sCLI.Status = "进行中"
	sCLI.SendID = 5
	if err := store.handle(chatCommand{
		Action: "enqueueFollow", ID: 2, SendID: 5, FollowID: 1, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", AllowSwitch: true, Prompt: "追加"},
	}, dirs); err == nil {
		t.Fatal("enqueueFollow 不应允许跨 Lead")
	}
	if err := store.handle(chatCommand{
		Action: "enqueueFollow", ID: 2, SendID: 5, FollowID: 1, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "work", AllowSwitch: true, Prompt: "追加换号"},
	}, dirs); err == nil {
		t.Fatal("enqueueFollow 不应允许换账号")
	}
	if err := store.handle(chatCommand{
		Action: "send", ID: 2, SendID: 6, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "运行中切换"},
	}, dirs); err == nil {
		t.Fatal("运行中会话不应允许切换")
	}
}

// TestLocalContextBridgeOversizedAndGoalPreservation 验证超长单条消息首尾安全截断、不报错且保留原始目标。
func TestLocalContextBridgeOversizedAndGoalPreservation(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	hugeHead := "HEAD_MARKER_核心架构分析_"
	hugeTail := "_TAIL_MARKER_最终验证结论"
	hugeBody := hugeHead + strings.Repeat("中文上下文填充内容", 2600) + hugeTail // > 70 KB UTF-8

	s := &chatSession{
		ID: 1, Project: "p", Dir: dir, Lead: "Codex", Thread: "old-thread", Status: "已完成",
		Messages: []chatMessage{
			{Label: "你", Body: "原始目标：将认证中间件迁移至无状态令牌并保持零停机", User: true, Context: true},
			{Label: "Codex · 回答", Body: "初步方案已拟定。", Context: true},
			{Label: "Codex · 回答", Body: hugeBody, Context: true},
		},
	}
	store := &chatStore{items: []*chatSession{s}, jobs: agentSessions{}}

	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 1, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Claude Code", Prompt: "继续第二步迁移"},
	}, dirs); err != nil {
		t.Fatalf("超长历史消息不应阻塞切换: %v", err)
	}
	q := store.queue[0]
	if !utf8.ValidString(q.Prompt) {
		t.Fatal("截断后的提示词破坏了 UTF-8 字符边界")
	}
	ctxPart, _, ok := strings.Cut(q.Prompt, "\n\n当前请求：\n")
	if !ok {
		t.Fatalf("缺少当前请求分隔符:\n%s", q.Prompt)
	}
	if len(ctxPart) > localContextMaxBytes {
		t.Fatalf("上下文超出 48 KB 预算: %d > %d", len(ctxPart), localContextMaxBytes)
	}
	for _, want := range []string{
		"[原始目标]",
		"将认证中间件迁移至无状态令牌并保持零停机",
		hugeHead,
		"已按上下文预算截断",
		hugeTail,
		"当前请求：\n继续第二步迁移",
	} {
		if !strings.Contains(q.Prompt, want) {
			t.Fatalf("截断桥接结果缺少 %q", want)
		}
	}
}

// TestLegacyAntigravityThreadIsBridged verifies that an unbound legacy thread cannot reuse its native session after account handoff.
func TestLegacyAntigravityThreadIsBridged(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{
		ID: 1, Project: "p", Dir: dir, Lead: "Antigravity", Thread: "legacy-thread", Status: "已完成",
		Messages: []chatMessage{{Label: "你", Body: "旧目标", User: true, Context: true}},
	}
	store := &chatStore{items: []*chatSession{s}, jobs: agentSessions{}}
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 1, AllowSwitch: true,
		Request: agentRequest{Project: "p", Lead: "Antigravity", agyProfile: "current-account", Prompt: "继续"},
	}, dirs); err != nil {
		t.Fatal(err)
	}
	if len(store.queue) != 1 || store.queue[0].Thread != "" || s.Thread != "" {
		t.Fatalf("legacy Antigravity thread was reused: queue=%q session=%q", store.queue[0].Thread, s.Thread)
	}
	if !strings.Contains(store.queue[0].Prompt, "[交接说明]") {
		t.Fatal("legacy Antigravity handoff did not include local context")
	}
}

// TestModelHandoff 验证仅在模型变更的用户消息前记录一次交接。
func TestModelHandoff(t *testing.T) {
	dirs := map[string]string{"p": t.TempDir()}
	store := &chatStore{jobs: agentSessions{}}
	for i, model := range []string{"m1", "m2", "m2"} {
		if err := store.handle(chatCommand{Action: "send", ID: 1, SendID: int64(i + 1), Request: agentRequest{Project: "p", Lead: "Codex", Model: model, Prompt: "继续"}}, dirs); err != nil {
			t.Fatal(err)
		}
		store.queue = nil
		store.find(1).Status = "已完成"
	}
	msgs := store.find(1).Messages
	if len(msgs) != 4 || msgs[1].Role != "switch" || msgs[1].Label != "模型交接" || msgs[1].Body != "m1 → m2" || msgs[1].Context || !msgs[2].User {
		t.Fatalf("交接位置或内容异常: %+v", msgs)
	}
}
