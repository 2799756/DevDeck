package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestNativeHandoffRoundTrip 验证三种主助手和两个账号往返、重启恢复及差量计费。
func TestNativeHandoffRoundTrip(t *testing.T) {
	dir := t.TempDir()
	profiles := agentProfiles{{Name: "one", Home: t.TempDir()}, {Name: "two", Home: t.TempDir()}, {Name: "cc", Home: t.TempDir(), Claude: true}}
	file := filepath.Join(t.TempDir(), "chat.json")
	st := &chatStore{file: file, managed: true, profiles: profiles, jobs: agentSessions{}}
	dirs := map[string]string{"p": dir}
	var sendID int64
	send := func(lead, account, body string) agentRequest {
		t.Helper()
		sendID++
		r := agentRequest{Project: "p", Lead: lead, Prompt: body}
		switch lead {
		case "Codex":
			r.Profile = account
		case "Claude Code":
			r.ClaudeProfile = account
		case "Antigravity":
			r.agyProfile = account
		}
		if err := st.handle(chatCommand{Action: "send", ID: 1, AllowSwitch: true, SendID: sendID, Request: r}, dirs); err != nil {
			t.Fatal(err)
		}
		q := st.queue[0]
		st.queue = nil
		st.find(1).Status = "进行中"
		return q
	}
	done := func(thread, body string) {
		lead := st.find(1).Lead
		st.update(agentEvent{ID: 1, Agent: lead, Thread: thread})
		cost := 0.25
		st.update(agentEvent{ID: 1, Agent: lead, Stat: &callStat{Agent: lead, Stage: "回答", USD: &cost}, Meter: &codexTokens{Total: &tokenCount{Total: 800}}})
		st.update(agentEvent{ID: 1, Agent: lead, Stage: "回答", Body: body, Done: true})
	}
	send("Codex", "one", "原始要求")
	done("one-id", "最早回复")
	send("Claude Code", "cc", "审查")
	done("cc-id", "审查意见")
	send("Antigravity", "agy-a", "验证")
	done("agy-id", "验证结果")
	if q := send("Codex", "two", "另一个账号"); q.Thread != "" {
		t.Fatal("跨账号恢复")
	}
	done("two-id", "其他账号回复")
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	st = loaded
	st.profiles = profiles
	st.managed = true
	q := send("Codex", "one", "重新接手")
	if q.Thread != "one-id" || q.baseline == nil || q.baseline.Total != 800 || strings.Contains(q.Prompt, "最早回复") || !strings.Contains(q.Prompt, "审查意见") || !strings.Contains(q.Prompt, "验证结果") || !strings.Contains(q.Prompt, "其他账号回复") {
		t.Fatalf("增量交接错误 %q %s", q.Thread, q.Prompt)
	}
	done("one-id", "已接手")
	q = send("Claude Code", "cc", "继续检查")
	if q.Thread != "cc-id" || st.find(1).ClaudeCost == nil || *st.find(1).ClaudeCost != 0.25 || strings.Contains(q.Prompt, "审查意见") || !strings.Contains(q.Prompt, "已接手") {
		t.Fatal(q.Prompt)
	}
	done("cc-id", "再次检查")
	q = send("Antigravity", "agy-a", "继续验证")
	if q.Thread != "agy-id" || strings.Contains(q.Prompt, "验证结果") || !strings.Contains(q.Prompt, "再次检查") {
		t.Fatal(q.Prompt)
	}
	done("agy-id", "完成验证")
	q = send("Codex", "one", "收尾")
	if strings.Contains(q.Prompt, "其他账号回复") || !strings.Contains(q.Prompt, "完成验证") {
		t.Fatal(q.Prompt)
	}
	if v := st.snapshot(dirs, 1)[0]; len(v.Parked) != 0 || v.NativeProgress != nil || v.PendingSummary != "" {
		t.Fatal("工作台泄露线程绑定")
	}
}

// TestNativeHandoffBudget 验证历史裁剪、低余量降级与跨会话线程冲突。
func TestNativeHandoffBudget(t *testing.T) {
	s := &chatSession{Dir: t.TempDir(), Lead: "Codex", Profile: "a", Thread: "a-id", NativeProgress: &nativeProgress{Seen: 2}, Parked: []parkedThread{{Owner: nativeOwner{Lead: "Antigravity", Account: "ag"}, Thread: "ag-id", Progress: nativeProgress{Seen: 1}}}}
	s.Parked[0].Owner.Dir = s.Dir
	for range 201 {
		s.append(chatMessage{Context: true, Body: "消息"})
	}
	if s.NativeProgress.Seen != 1 || s.Parked[0].Progress.Seen != 0 {
		t.Fatal("裁剪后游标失效")
	}
	st := chatStore{items: []*chatSession{s}}
	q := agentRequest{Lead: "Antigravity", agyProfile: "ag", Prompt: "继续"}
	sw := detectSwitch(s, q)
	s.Parked[0].Progress.Size = 100000
	s.Parked[0].Progress.Used = 80000
	target, err := st.selectNative(s, q, sw)
	if err != nil {
		t.Fatal(err)
	}
	st.prepareNativePrompt(s, &q, sw, target)
	if q.Thread != "ag-id" || len(q.Prompt) > 4000 || !utf8.ValidString(q.Prompt) {
		t.Fatal("预算异常", len(q.Prompt))
	}
	s.Parked[0].Progress.Used = 99999
	if got, err := st.selectNative(s, q, sw); err != nil || got.Thread != "" {
		t.Fatal("长上下文未降级")
	}
	st.items = append(st.items, &chatSession{Lead: "Antigravity", Thread: "ag-id"})
	if _, err := st.selectNative(s, q, sw); err == nil {
		t.Fatal("未识别重复线程")
	}
}

// TestDelegationIsolation 验证分派材料隔离、结论限长和只读回查。
func TestDelegationIsolation(t *testing.T) {
	h := newHandoffHistory([]chatMessage{{Body: "禁止传递"}, {Context: true, Body: "主对话"}})
	q := agentRequest{ID: 3, Lead: "Codex", Helper: "Claude Code", Second: "Antigravity", history: h}
	task := "1. **Claude Code：**甲方任务\n补充甲\n2. Antigravity：乙方任务"
	result, ok := collectHelpers(t.Context(), q, "", task, func(ctx context.Context, name, dir, prompt string) (string, error) {
		if strings.Contains(prompt, "主对话") || strings.Contains(prompt, "甲方任务") != (name == q.Helper) || strings.Contains(prompt, "乙方任务") != (name == q.Second) {
			t.Fatal(prompt)
		}
		return strings.Repeat("结论", 5000), nil
	}, func(agentEvent) {})
	if !ok || len(result) > 16000 || !utf8.ValidString(result) || len(h.Results) != 2 {
		t.Fatal("结论预算不正确")
	}
	ctx := context.WithValue(t.Context(), secretScopeKey{}, &secretScope{ctx: t.Context(), history: h, readOnly: true, historyOnly: true})
	m := &browserMCPServer{}
	if _, err := m.callTool(ctx, "handoff_read", []byte(`{"agent":"Claude Code"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.callTool(ctx, "request_secret", nil); err == nil {
		t.Fatal("汇总权限越界")
	}
	if _, err := m.callTool(t.Context(), "handoff_read", nil); err == nil {
		t.Fatal("未绑定连接读到了历史")
	}
	if text, err := h.read([]byte("{}")); err != nil || strings.Contains(text, "禁止传递") || !strings.Contains(text, "主对话") {
		t.Fatal(text, err)
	}
}

// TestNativeHandoffMissing 仅在握手明确报告不存在时重建，鉴权失败不能重试。
func TestNativeHandoffMissing(t *testing.T) {
	var sent strings.Builder
	var count int
	q := agentRequest{Lead: "Codex", Thread: "old", onMissingThread: func() { count++ }}
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"error":{"code":-1,"message":"no rollout found for thread id old"}}
{"id":5,"result":{"thread":{"id":"fresh"},"sandbox":{"type":"readOnly"}}}
`
	_, meta, err := openCodexThread(strings.NewReader(frames), &sent, q, t.TempDir())
	if err != nil || count != 1 || meta.Thread != "fresh" || strings.Count(sent.String(), "thread/start") != 1 {
		t.Fatal(err, sent.String())
	}
	sent.Reset()
	if _, _, err = openCodexThread(strings.NewReader(strings.Replace(frames, "no rollout found", "permission denied", 1)), &sent, q, t.TempDir()); err == nil || count != 1 || strings.Contains(sent.String(), "thread/start") {
		t.Fatal("拒绝恢复后不应自动新建")
	}
	q.Lead = "Antigravity"
	q.Prompt = "继续"
	_, wire, _, _, err := runACPFrames(t, q, acpInit, `{"jsonrpc":"2.0","id":2,"error":{"code":-32002,"message":"missing"}}`, strings.Replace(acpNew, `"id":2`, `"id":3`, 1), acpMessage, strings.Replace(acpEnd, `"id":3`, `"id":4`, 1))
	if err != nil || count != 2 || strings.Count(wire, "session/prompt") != 1 {
		t.Fatal(err, wire)
	}
}

// TestNativeHandoffClaudeRecovery 验证失效原生会话仅在下一次请求回退，不挤掉其他账号。
func TestNativeHandoffClaudeRecovery(t *testing.T) {
	s := &chatSession{ID: 1, Lead: "Claude Code", Thread: "cc", Status: "进行中", Parked: []parkedThread{{Thread: "codex"}}}
	st := chatStore{items: []*chatSession{s}}
	stat := callStat{Agent: s.Lead, resumed: true}
	if _, err := parseClaude(`{"is_error":true,"result":"authorization failed"}`, &stat); err == nil || stat.missingThread {
		t.Fatal("授权失败误判为历史失效")
	}
	if _, err := parseClaude(`{"is_error":true,"result":"No conversation found with session ID: cc"}`, &stat); err == nil || !stat.missingThread {
		t.Fatal("未识别失效的原生会话")
	}
	st.update(agentEvent{ID: 1, Agent: s.Lead, Stat: &stat})
	if s.Thread != "" || len(s.Parked) != 1 {
		t.Fatal("恢复影响其他线程")
	}
}

// TestDelegationFormats 验证非标准任务格式和超长历史下的用户意图保留。
func TestDelegationFormats(t *testing.T) {
	names := []string{"Claude Code", "Antigravity"}
	for _, task := range []string{"Claude Code：审查；Antigravity：验证", "### Claude Code\n审查\n### Antigravity\n验证", "Claude: 审查; agy: 验证"} {
		if got := delegatedAssignment(names[0], names, task, "备用"); got != "审查" {
			t.Fatal(got)
		}
	}
	if got := delegatedAssignment(names[1], names, "Claude Code：只给甲", "备用"); got != "备用" {
		t.Fatal(got)
	}
	s := &chatSession{Project: standaloneChat, Messages: []chatMessage{{Context: true, User: true, Body: "最初目标"}, {Context: true, User: true, Body: "最近要求"}, {Context: true, Body: "开头" + strings.Repeat("大", 40000) + "结尾"}}}
	h := newHandoffHistory(s.Messages)
	q := agentRequest{Lead: "Codex", Prompt: "当前目标", history: h}
	got := (&chatStore{}).contextPrompt(s, q, "", switchInfo{}, 4096, true)
	for _, part := range []string{"最初目标", "最近要求", "开头", "结尾", "handoff_read", "当前目标"} {
		if !strings.Contains(got, part) {
			t.Fatal(part)
		}
	}
	if len(got) > 4096+len(q.Prompt) || !utf8.ValidString(got) {
		t.Fatal("内容超出预算或编码错误")
	}
}
