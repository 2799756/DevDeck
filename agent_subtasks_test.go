package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestSubtaskCollaborationSpawnAndPersist 验证多模型协作派生真实持久子线程、实时视图、原生线程落盘及失败收尾。
func TestSubtaskCollaborationSpawnAndPersist(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	pCodex := agentProfile{Name: "codex-a", Home: t.TempDir()}
	pClaude := agentProfile{Name: "claude-a", Home: t.TempDir(), Claude: true}
	agyID, _ := agyIdentity("Signed in as dev@example.invalid (Google OAuth).")
	dbFile := filepath.Join(t.TempDir(), "subtasks.json")
	store := &chatStore{
		file:     dbFile,
		managed:  true,
		profiles: agentProfiles{pCodex, pClaude},
		jobs:     agentSessions{},
		limit:    4,
	}

	if err := store.handle(chatCommand{
		Action: "send", ID: 10, SendID: 1,
		Request: agentRequest{
			Project: "p", Lead: "Codex", Helper: "Claude Code", Second: "Antigravity",
			Profile: "codex-a", ClaudeProfile: "claude-a", agyProfile: agyID,
			Model: "gpt-5", ClaudeModel: "sonnet", AgyModel: "gemini-2.5-pro",
			Prompt: "请并行检查鉴权逻辑与交互状态",
		},
	}, dirs); err != nil {
		t.Fatal("主会话发送失败:", err)
	}

	var scheduled agentRequest
	store.schedule(dirs, func(q agentRequest, _ string) error {
		scheduled = q
		return nil
	})
	if scheduled.createSubtasks == nil || !scheduled.parallel {
		t.Fatalf("协作任务未绑定子线程生成器或未启用并行: parallel=%v", scheduled.parallel)
	}

	// 绑定同步 spawner 模拟 sessions.start 中的事件循环调度。
	var spawnedIDs []int
	scheduled.spawnSubtasks = func(_ context.Context, specs []subtaskSpec) []int {
		spawnedIDs = scheduled.createSubtasks(specs)
		store.update(agentEvent{ID: scheduled.ID, subtasks: spawnedIDs})
		return spawnedIDs
	}

	parent := store.find(10)
	var mu sync.Mutex
	safeUpdate := func(e agentEvent) {
		mu.Lock()
		defer mu.Unlock()
		store.update(e)
	}
	var sawActiveDuringHelper bool
	var sawChildVisible bool
	call := func(ctx context.Context, name, _ string, prompt string) (string, error) {
		cid := subtaskTarget(ctx)
		if name == "Codex" && cid == 0 && strings.Contains(prompt, "编写独立、具体的只读协作任务") {
			return "1. Claude Code：审查鉴权边界与错误码\n2. Antigravity：检查前端交互与空态", nil
		}
		if cid > 0 {
			mu.Lock()
			if len(parent.ActiveSubtasks) == 2 {
				sawActiveDuringHelper = true
			}
			// 推送子线程实时流式片段、活动和原生线程编号。
			store.update(agentEvent{ID: cid, Agent: name, Delta: "正在检查..."})
			store.update(agentEvent{
				ID: cid, Agent: name,
				ActivityItem: &agentActivity{ID: "act-" + name, Kind: "read", Title: "读取文件", Status: "done"},
			})
			threadID := "11111111-1111-1111-1111-111111111111"
			if name == "Antigravity" {
				threadID = "agy-child-session-1"
			}
			store.update(agentEvent{ID: cid, Agent: name, Thread: threadID})
			// 验证父会话被选中时，workspaceList 同时完整推送子线程正文、流式片段与活动。
			views, err := store.workspaceList(dirs, 10, true)
			if err == nil {
				for _, v := range views {
					if v.ID == cid && len(v.Messages) > 0 && v.Partial == "正在检查..." && len(v.Activities) == 1 {
						sawChildVisible = true
					}
				}
			}
			mu.Unlock()
			return name + " 分析完成：已确认边界。", nil
		}
		return "主 Agent 汇总：两位协作者结果一致。", nil
	}

	runAgentFlow(t.Context(), scheduled, dir, call, safeUpdate)

	if len(spawnedIDs) != 2 || !sawActiveDuringHelper || !sawChildVisible {
		t.Fatalf("协作子线程实时状态异常: ids=%v active=%v visible=%v", spawnedIDs, sawActiveDuringHelper, sawChildVisible)
	}
	if len(parent.ActiveSubtasks) != 0 {
		t.Fatalf("主会话完成后未清空 ActiveSubtasks: %v", parent.ActiveSubtasks)
	}
	lastParentMsg := parent.Messages[len(parent.Messages)-1]
	if !slices.Equal(lastParentMsg.Subtasks, spawnedIDs) {
		t.Fatalf("主会话最终回复未挂载 Subtasks: got=%v want=%v", lastParentMsg.Subtasks, spawnedIDs)
	}

	c0 := store.find(spawnedIDs[0])
	c1 := store.find(spawnedIDs[1])
	if c0 == nil || c1 == nil || c0.ParentID != 10 || c1.ParentID != 10 {
		t.Fatalf("子线程归属异常: c0=%v c1=%v", c0, c1)
	}
	if c0.Lead != "Claude Code" || c0.SubTask != "审查鉴权边界与错误码" || c0.Thread != "11111111-1111-1111-1111-111111111111" || c0.ClaudeProfile != "claude-a" || c0.Parallel != nil {
		t.Fatalf("Claude 子线程状态异常: %+v", c0)
	}
	if c1.Lead != "Antigravity" || c1.SubTask != "检查前端交互与空态" || c1.Thread != "agy-child-session-1" || c1.AgyProfile != agyID || c1.Parallel != nil {
		t.Fatalf("Antigravity 子线程状态异常: %+v", c1)
	}
	if c0.Status != "已完成" || len(c0.Messages) != 2 || !c0.Messages[0].User || !c0.Messages[1].Context {
		t.Fatalf("子线程消息持久化异常: status=%s msgs=%+v", c0.Status, c0.Messages)
	}

	// 验证 SQLite 保存与重载后保留 ParentID、SubTask、Subtasks 与子线程正文/Native 标志。
	if err := store.save(); err != nil {
		t.Fatal("保存 SQLite 失败:", err)
	}
	reloaded, err := loadChats(dbFile)
	if err != nil {
		t.Fatal("重载 SQLite 失败:", err)
	}
	// 分页模式下选中主会话，直属子线程应直接携带完整正文供右侧抽屉渲染。
	pagedViews, err := reloaded.workspaceList(dirs, 10, true)
	if err != nil {
		t.Fatal("重载 paged workspaceList 失败:", err)
	}
	foundChildren := 0
	for _, v := range pagedViews {
		if v.ID == 10 && (v.HistoryKey == "" || v.HistoryCount == 0) {
			t.Fatalf("主会话分页摘要异常: %+v", v)
		}
		if v.ParentID == 10 {
			foundChildren++
			if !v.Native || len(v.Messages) != 2 || v.SubTask == "" {
				t.Fatalf("分页模式下子线程快照缺失正文或 Native: %+v", v)
			}
		}
	}
	if foundChildren != 2 {
		t.Fatalf("重载后期望 2 个子线程，实际 %d", foundChildren)
	}
	fullViews, err := reloaded.workspaceChats(dirs, 10)
	if err != nil {
		t.Fatal("重载 workspaceChats 失败:", err)
	}
	for _, v := range fullViews {
		if v.ID == 10 {
			last := v.Messages[len(v.Messages)-1]
			if !slices.Equal(last.Subtasks, spawnedIDs) {
				t.Fatalf("重载后主消息丢失 Subtasks: %v", last.Subtasks)
			}
		}
	}

	// 串行模式首个协作者失败时：未启动的第二个子线程应置为「已停止」，主会话错误消息仍保留 Subtasks。
	parent.Status = "已完成"
	if err := store.handle(chatCommand{
		Action: "send", ID: 10, SendID: 2,
		Request: agentRequest{Project: "p", Lead: "Codex", Helper: "Claude Code", Second: "Antigravity", Prompt: "再次协作"},
	}, dirs); err != nil {
		t.Fatal(err)
	}
	store.limit = 1
	store.schedule(dirs, func(q agentRequest, _ string) error {
		scheduled = q
		return nil
	})
	var failIDs []int
	scheduled.spawnSubtasks = func(_ context.Context, specs []subtaskSpec) []int {
		failIDs = scheduled.createSubtasks(specs)
		store.update(agentEvent{ID: scheduled.ID, subtasks: failIDs})
		return failIDs
	}
	runAgentFlow(t.Context(), scheduled, dir, func(ctx context.Context, name, _, _ string) (string, error) {
		if subtaskTarget(ctx) == 0 {
			return "分派给 Claude Code 和 Antigravity", nil
		}
		return "", context.DeadlineExceeded
	}, store.update)
	if len(failIDs) != 2 || store.find(failIDs[0]).Status != "失败" || store.find(failIDs[1]).Status != "已停止" {
		t.Fatalf("串行失败收尾状态错误: c0=%v c1=%v", store.find(failIDs[0]), store.find(failIDs[1]))
	}
	if len(parent.ActiveSubtasks) != 0 || !slices.Equal(parent.Messages[len(parent.Messages)-1].Subtasks, failIDs) {
		t.Fatalf("失败主消息未保留 Subtasks: active=%v msg=%v", parent.ActiveSubtasks, parent.Messages[len(parent.Messages)-1].Subtasks)
	}
}

// TestSubtaskDirectFollowupAndSync 验证直接与子线程多轮续聊、同步回主对话并桥接到主对话下一轮。
func TestSubtaskDirectFollowupAndSync(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	pCodex := agentProfile{Name: "codex-a", Home: t.TempDir()}
	pClaude := agentProfile{Name: "claude-a", Home: t.TempDir(), Claude: true}
	dbFile := filepath.Join(t.TempDir(), "sync.json")
	store := &chatStore{
		file:     dbFile,
		managed:  true,
		profiles: agentProfiles{pCodex, pClaude},
		jobs:     agentSessions{},
	}

	parent := &chatSession{
		ID: 1, Project: "p", Dir: dir, Lead: "Codex", Profile: "codex-a", ProfileKey: pCodex.binding(),
		Thread: "parent-thread-1", Baseline: &tokenCount{Total: 800}, Status: "已完成",
		Messages: []chatMessage{
			{Label: "你", Body: "主任务：重构支付回调", User: true, Context: true},
			{Label: "Codex · 汇总", Body: "初版汇总完成。", Context: true, Subtasks: []int{subtaskIDFloor}},
		},
	}
	child := &chatSession{
		ID: subtaskIDFloor, ParentID: 1, SubTask: "检查幂等风险", Project: "p", Dir: dir,
		Lead: "Claude Code", ClaudeProfile: "claude-a", ClaudeKey: pClaude.binding(),
		Thread: "22222222-2222-2222-2222-222222222222", Status: "已完成",
		Messages: []chatMessage{
			{Label: "委派任务", Body: "检查支付回调幂等性", User: true, Context: true},
			{Label: "Claude Code · 回答", Body: "发现重复回调缺少唯一键约束。", Context: true},
		},
	}
	store.items = []*chatSession{child, parent}

	// 1. 直接在子线程上追问，验证沿用子线程自身原生 Thread。
	if err := store.handle(chatCommand{
		Action: "send", ID: child.ID, SendID: 10,
		Request: agentRequest{Project: "p", Lead: "Claude Code", ClaudeProfile: "claude-a", Prompt: "给出具体 SQL 索引方案"},
	}, dirs); err != nil {
		t.Fatal("子线程直接追问失败:", err)
	}
	if len(store.queue) != 1 || store.queue[0].Thread != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("子线程追问未复用自身原生线程: %+v", store.queue)
	}
	if strings.Contains(store.queue[0].Prompt, "[历史对话]") {
		t.Fatal("子线程原生续接不应重复拼接本地历史")
	}
	store.queue = nil
	child.Status = "进行中"

	// 子线程运行期间禁止 syncSubtask。
	if err := store.handle(chatCommand{Action: "syncSubtask", ID: child.ID}, dirs); err == nil {
		t.Fatal("运行中的子线程不应允许同步")
	}

	store.update(agentEvent{ID: child.ID, Agent: "Claude Code", Stage: "回答", Body: "建议在 orders(trade_no) 建立唯一索引并采用 ON CONFLICT DO NOTHING。", Done: true})

	// 2. 一键同步子线程最新结论回主对话。
	if err := store.handle(chatCommand{Action: "syncSubtask", ID: child.ID}, dirs); err != nil {
		t.Fatal("syncSubtask 失败:", err)
	}
	if parent.Thread != "parent-thread-1" || parent.Baseline == nil || parent.Baseline.Total != 800 || parent.ClaudeCost != nil {
		t.Fatalf("同步后未保留主对话原生线程与基线: thread=%q baseline=%v", parent.Thread, parent.Baseline)
	}
	syncMsg := parent.Messages[len(parent.Messages)-1]
	if syncMsg.Role != "subtask-sync" || !syncMsg.Done || !syncMsg.Context || syncMsg.User || syncMsg.Label != "子线程同步 · Claude Code" || !slices.Equal(syncMsg.Subtasks, []int{child.ID}) || !strings.Contains(syncMsg.Body, "ON CONFLICT DO NOTHING") {
		t.Fatalf("同步消息字段异常: %+v", syncMsg)
	}

	// 3. 主对话下一轮自动通过增量交接补入新同步的结论。
	if err := store.handle(chatCommand{
		Action: "send", ID: 1, SendID: 20,
		Request: agentRequest{Project: "p", Lead: "Codex", Profile: "codex-a", Prompt: "按最新索引方案落地改动"},
	}, dirs); err != nil {
		t.Fatal("主对话续聊失败:", err)
	}
	qParent := store.queue[0]
	store.queue = nil
	if qParent.Thread != "parent-thread-1" || !strings.Contains(qParent.Prompt, "子线程同步 · Claude Code") || !strings.Contains(qParent.Prompt, "ON CONFLICT DO NOTHING") {
		t.Fatalf("主对话下一轮未衔接子线程同步结论:\n%s", qParent.Prompt)
	}
	parent.Status = "已完成"

	// 4. 验证 Role: "subtask-sync" 与 Subtasks 持久化到 SQLite 并正确重载。
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadChats(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	rp := reloaded.find(1)
	if reloaded.ensureBody(rp) != nil {
		t.Fatal("重载主会话失败")
	}
	foundSync := false
	for _, m := range rp.Messages {
		if m.Role == "subtask-sync" && m.Context && m.Done && slices.Equal(m.Subtasks, []int{child.ID}) {
			foundSync = true
		}
	}
	if !foundSync {
		t.Fatal("SQLite 重载后丢失 subtask-sync 消息")
	}

	// 5. 无已完成回复的子线程不能同步。
	emptyChild := &chatSession{
		ID: subtaskIDFloor + 1, ParentID: 1, Project: "p", Dir: dir, Lead: "Antigravity", Status: "失败",
		Messages: []chatMessage{{Label: "委派任务", Body: "x", User: true, Context: true}},
	}
	store.items = append(store.items, emptyChild)
	if err := store.handle(chatCommand{Action: "syncSubtask", ID: emptyChild.ID}, dirs); err == nil {
		t.Fatal("无有效助手回复的子线程不应允许同步")
	}
}

// TestSubtaskGuardrailsAndConcurrentWrite 验证禁止三级嵌套、同家族并发写入保护、工作树归属及独立对话支持。
func TestSubtaskGuardrailsAndConcurrentWrite(t *testing.T) {
	dir := t.TempDir()
	standaloneRoot := filepath.Join(t.TempDir(), "chat-workspaces")
	dirs := map[string]string{"p": dir, standaloneChat: standaloneRoot}
	store := &chatStore{jobs: agentSessions{}}

	parent := &chatSession{ID: 1, Project: "p", Dir: dir, Lead: "Codex", Status: "进行中", Write: true}
	child1 := &chatSession{ID: subtaskIDFloor, ParentID: 1, Project: "p", Dir: dir, Lead: "Claude Code", Status: "已完成"}
	child2 := &chatSession{ID: subtaskIDFloor + 1, ParentID: 1, Project: "p", Dir: dir, Lead: "Antigravity", Status: "已完成"}
	store.items = []*chatSession{child2, child1, parent}

	// 1. 禁止子线程嵌套派生孙子线程。
	if err := store.handle(chatCommand{
		Action: "send", ID: child1.ID, SendID: 1,
		Request: agentRequest{Project: "p", Lead: "Claude Code", Helper: "Codex", Prompt: "再委派"},
	}, dirs); err == nil || !strings.Contains(err.Error(), "子线程暂不支持继续派生子任务") {
		t.Fatalf("未拦截嵌套派生: %v", err)
	}

	// 2. 禁止子线程执行 finishTree、relink、fork。
	for _, action := range []string{"finishTree", "relink", "fork"} {
		if err := store.handle(chatCommand{Action: action, ID: child1.ID, ForkID: 99, Request: agentRequest{Project: "p"}}, dirs); err == nil {
			t.Fatalf("子线程应拒绝 %s", action)
		}
	}

	// 3. 并发写入保护：父会话正在写入时，子线程写入必须被拒，但只读允许。
	if err := store.handle(chatCommand{
		Action: "send", ID: child1.ID, SendID: 2,
		Request: agentRequest{Project: "p", Lead: "Claude Code", Write: true, Permission: "auto", Prompt: "修改文件"},
	}, dirs); err == nil || !strings.Contains(err.Error(), "同一工作区已有其他线程正在写入") {
		t.Fatalf("父写子写未被拦截: %v", err)
	}
	if err := store.handle(chatCommand{
		Action: "send", ID: child1.ID, SendID: 3,
		Request: agentRequest{Project: "p", Lead: "Claude Code", Write: false, Prompt: "只读分析"},
	}, dirs); err != nil {
		t.Fatalf("父写入时子线程只读应放行: %v", err)
	}
	store.queue = nil

	// 子线程 1 正在写入时，兄弟子线程 2 与父会话写入均被拒绝。
	parent.Status, parent.Write = "已完成", false
	child1.Status, child1.Write = "进行中", true
	if err := store.handle(chatCommand{
		Action: "send", ID: child2.ID, SendID: 4,
		Request: agentRequest{Project: "p", Lead: "Antigravity", Write: true, Permission: "auto", Prompt: "写"},
	}, dirs); err == nil || !strings.Contains(err.Error(), "同一工作区已有其他线程正在写入") {
		t.Fatalf("兄弟并发写入未被拦截: %v", err)
	}
	if err := store.handle(chatCommand{
		Action: "send", ID: parent.ID, SendID: 5,
		Request: agentRequest{Project: "p", Lead: "Codex", Write: true, Permission: "auto", Prompt: "写"},
	}, dirs); err == nil || !strings.Contains(err.Error(), "同一工作区已有其他线程正在写入") {
		t.Fatalf("子写父写未被拦截: %v", err)
	}
	child1.Status = "已完成"
	if err := store.handle(chatCommand{
		Action: "send", ID: parent.ID, SendID: 6,
		Request: agentRequest{Project: "p", Lead: "Codex", Write: true, Permission: "auto", Prompt: "空闲后写入"},
	}, dirs); err != nil {
		t.Fatalf("子线程结束后父会话写入应成功: %v", err)
	}

	// 4. activeCount 只计主会话，不把子线程算入活跃上限。
	if got := store.activeCount(dirs); got != 1 {
		t.Fatalf("activeCount 应只计 1 个主会话，实际 %d", got)
	}

	// 5. 独立对话（:chat）子线程归属校验与续聊。
	soloParent := &chatSession{ID: 50, Project: standaloneChat, Dir: chatDir(standaloneRoot, 50), Lead: "Codex", Status: "已完成"}
	soloChild := &chatSession{ID: subtaskIDFloor + 5, ParentID: 50, Project: standaloneChat, Dir: chatDir(standaloneRoot, 50), Lead: "Claude Code", Status: "已完成"}
	store.items = append(store.items, soloParent, soloChild)
	if !soloChild.belongsTo(dirs) {
		t.Fatal("独立对话子线程归属校验失败")
	}
	if err := store.handle(chatCommand{
		Action: "send", ID: soloChild.ID, SendID: 1,
		Request: agentRequest{Project: standaloneChat, Lead: "Claude Code", Prompt: "继续独立对话子线程"},
	}, dirs); err != nil {
		t.Fatalf("独立对话子线程发送失败: %v", err)
	}
}

// TestSubtaskLifecycleCascadeAndRuntimeArgs 验证父会话归档/恢复/删除级联、单删子线程及子线程持久化 CLI 参数。
func TestSubtaskLifecycleCascadeAndRuntimeArgs(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	dbFile := filepath.Join(t.TempDir(), "cascade.json")
	store := &chatStore{file: dbFile, jobs: agentSessions{}}

	parent := &chatSession{
		ID: 1, SendID: 3, Project: "p", Dir: dir, Lead: "Codex", Status: "已完成",
		ActiveSubtasks: []int{subtaskIDFloor, subtaskIDFloor + 1},
		Messages: []chatMessage{
			{Label: "Codex · 汇总", Body: "完成", Context: true, Subtasks: []int{subtaskIDFloor, subtaskIDFloor + 1}},
		},
	}
	c1 := &chatSession{ID: subtaskIDFloor, SendID: 1, ParentID: 1, Project: "p", Dir: dir, Lead: "Claude Code", Status: "已完成"}
	c2 := &chatSession{ID: subtaskIDFloor + 1, SendID: 2, ParentID: 1, Project: "p", Dir: dir, Lead: "Antigravity", Status: "已完成"}
	store.items = []*chatSession{c2, c1, parent}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	// 1. 归档/恢复主会话级联子线程；有运行中子线程时拦截归档。
	c1.Status = "进行中"
	if err := store.handle(chatCommand{Action: "archive", ID: 1}, dirs); err == nil {
		t.Fatal("子线程运行中不应允许归档主会话")
	}
	c1.Status = "已完成"
	if err := store.handle(chatCommand{Action: "archive", ID: 1}, dirs); err != nil {
		t.Fatal("归档主会话失败:", err)
	}
	if parent.Status != "已归档" || c1.Status != "已归档" || c2.Status != "已归档" {
		t.Fatalf("归档未级联子线程: p=%s c1=%s c2=%s", parent.Status, c1.Status, c2.Status)
	}
	if err := store.handle(chatCommand{Action: "restore", ID: 1}, dirs); err != nil {
		t.Fatal("恢复主会话失败:", err)
	}
	if parent.Status != "已完成" || c1.Status != "已完成" || c2.Status != "已完成" {
		t.Fatalf("恢复未级联子线程: p=%s c1=%s c2=%s", parent.Status, c1.Status, c2.Status)
	}

	// 2. 删除单个子线程不影响主会话，并清理主会话中对该子线程的引用。
	if err := store.handle(chatCommand{Action: "delete", ID: c1.ID, SendID: 1}, dirs); err != nil {
		t.Fatal("单删子线程失败:", err)
	}
	if store.find(c1.ID) != nil || store.find(1) == nil || slices.Contains(parent.ActiveSubtasks, c1.ID) || slices.Contains(parent.Messages[0].Subtasks, c1.ID) {
		t.Fatalf("单删子线程清理不完整: active=%v msg=%v", parent.ActiveSubtasks, parent.Messages[0].Subtasks)
	}

	// 3. 删除主会话级联停止并删除剩余子线程（包括正在运行的子线程）。
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c2.Status = "进行中"
	store.jobs[c2.ID] = &agentJob{cancel: cancel}
	if err := store.handle(chatCommand{Action: "delete", ID: 1, SendID: 3}, dirs); err != nil {
		t.Fatal("删除主会话失败:", err)
	}
	if ctx.Err() == nil || store.find(1) != nil || store.find(c2.ID) != nil || store.jobs[c2.ID] != nil {
		t.Fatalf("删除主会话未停止或未清理子线程: ctxErr=%v items=%d jobs=%d", ctx.Err(), len(store.items), len(store.jobs))
	}

	// 4. 验证持久子线程 CLI 参数不包含 --no-session-persistence（确保保留原生 session_id）。
	childTurn := agentRequest{ID: subtaskIDFloor, Lead: "Claude Code", Helper: "", Write: false}
	args, err := sessionArgs("Claude Code", childTurn)
	if err != nil || slices.Contains(args, "--no-session-persistence") {
		t.Fatalf("持久子线程不应禁用 Claude 会话持久化: args=%v err=%v", args, err)
	}
	ephemeralTurn := agentRequest{ID: 1, Lead: "Codex", Helper: "Claude Code", Write: false}
	eArgs, err := sessionArgs("Claude Code", ephemeralTurn)
	if err != nil || !slices.Contains(eArgs, "--no-session-persistence") {
		t.Fatalf("非持久协作参数行为意外改变: args=%v err=%v", eArgs, err)
	}
}
