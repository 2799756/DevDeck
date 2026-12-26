package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestGoogleModelSlug 限制界面提交的模型标识。
func TestGoogleModelSlug(t *testing.T) {
	if validSlug("--skip") || validSlug("name --flag") || !validSlug("gemini-3.5-pro") {
		t.Fatal("模型校验错误")
	}
}

// TestAccounting 防止重复计费与未知值误报。
func TestAccounting(t *testing.T) {
	var stat callStat
	answer, err := parseClaude(`{"result":"ok","total_cost_usd":0.01,"usage":{"input_tokens":3,"output_tokens":7,"cache_read_input_tokens":20,"cache_creation_input_tokens":10},"modelUsage":{"claude-test":{}}}`, &stat)
	if err != nil || answer != "ok" || stat.Model != "claude-test" || stat.Tokens.Total != 40 || *stat.USD != 0.01 {
		t.Fatal(stat, err)
	}
	before := tokenCount{Total: 10, Input: 5, Output: 5}
	after := tokenCount{Total: 25, Input: 15, Output: 10}
	if after.difference(before).Total != 15 || before.difference(after) != nil || before.difference(before) != nil {
		t.Fatal("累计差额异常")
	}
}

// TestThreeAgents 验证任意主 Agent 和两个不同协作者，最终由主 Agent 复核。
func TestThreeAgents(t *testing.T) {
	names := []string{"Codex", "Claude Code", "Antigravity"}
	for i, lead := range names {
		q := agentRequest{ID: 2, Lead: lead, Project: "p", Helper: names[(i+1)%3], Second: names[(i+2)%3], Prompt: "拆分任务", ClaudeModel: "opus", AgyModel: "test-1", Model: "test-2"}
		dir := t.TempDir()
		if err := q.validate(dir); err != nil {
			t.Fatal(err)
		}
		var calls []string
		var last agentEvent
		runAgentFlow(t.Context(), q, dir, func(_ context.Context, name, _, prompt string) (string, error) {
			calls = append(calls, name)
			if len(calls) == 3 && strings.Contains(prompt, "一号材料") {
				t.Fatal("协作者串流")
			}
			if len(calls) == 4 && (!strings.Contains(prompt, "一号材料") || !strings.Contains(prompt, "二号材料")) {
				t.Fatal("丢失协作结果")
			}
			return []string{"委派", "一号材料", "二号材料", "汇总"}[len(calls)-1], nil
		}, func(e agentEvent) { last = e })
		if strings.Join(calls, "/") != strings.Join([]string{lead, q.Helper, q.Second, lead}, "/") || !last.Done || last.Failed {
			t.Fatal(calls, last)
		}
		q.Second = q.Helper
		if q.validate(dir) == nil {
			t.Fatal("重复角色")
		}
	}
}

// TestWriteBoundary 保证协作者、分派和未授权的调用都没有写入权限。
func TestWriteBoundary(t *testing.T) {
	q := agentRequest{Lead: "Codex", Helper: "Claude Code", Second: "Antigravity", Write: true}
	for _, name := range []string{"Codex", "Claude Code", "Antigravity"} {
		for _, stage := range []string{"分派", "协作", "汇总", "回答"} {
			if q.canWrite(name, stage) != (name == "Codex" && stage == "汇总") {
				t.Fatal(name, stage)
			}
		}
	}
	q.Write = false
	if q.canWrite("Codex", "汇总") {
		t.Fatal("意外开启写入")
	}
}

// TestUsageRoundTrip 验证恢复会话后的去重基准与最近一次计数。
func TestUsageRoundTrip(t *testing.T) {
	store := &chatStore{file: t.TempDir() + "/history", items: []*chatSession{{ID: 2, Project: "p", Dir: "d", Thread: "local", Lead: "Codex", Status: "已完成"}}}
	for i := 1; i <= 260; i++ {
		store.update(agentEvent{ID: 2, Agent: "Codex", Stat: &callStat{Agent: "Codex", Tokens: &tokenCount{Total: 10}}, Meter: &codexTokens{Total: &tokenCount{Total: int64(i * 10)}}})
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	next, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	s := next.find(2)
	if len(s.Stats) != 256 || s.Baseline.Total != 2600 || s.Stats[0].Tokens.Total != 10 {
		t.Fatal("统计恢复失败")
	}
	visible := next.snapshot(map[string]string{"p": "d"}, 2)
	if len(visible[0].Stats) != 1 || visible[0].Baseline != nil || visible[0].Thread != "" {
		t.Fatal("日常快照泄露无关元数据")
	}
}

// TestProviderResume 验证只以准确会话编号续接，切模型不重复拼接聊天记录。
func TestProviderResume(t *testing.T) {
	const sid = "c3b66b04-872b-4fbe-a3a4-058a026ef20a"
	dir := t.TempDir()
	for _, name := range []string{"Claude Code", "Antigravity"} {
		s := &chatSession{ID: 7, Project: "p", Dir: dir, Lead: name, Thread: sid, Messages: []chatMessage{{Body: "old", Context: true}}}
		st := &chatStore{items: []*chatSession{s}}
		cmd := chatCommand{ID: 7, Action: "send", Request: agentRequest{Lead: name, Project: "p", Prompt: "next", Thread: "forged", ClaudeModel: "opus", AgyModel: "m"}}
		if err := st.handle(cmd, map[string]string{"p": dir}); err != nil {
			t.Fatal(err)
		}
		q := st.queue[0]
		args, err := sessionArgs(name, q)
		if err != nil || q.Prompt != "next" || q.Thread != sid ||
			name == "Claude Code" && !strings.Contains(strings.Join(args, " "), "--resume "+sid) ||
			name == "Antigravity" && (args[1] != "acp" || strings.Contains(strings.Join(args, " "), sid)) {
			t.Fatal(err, args, q.Prompt)
		}
		q.Thread = "--continue"
		if _, err = sessionArgs(name, q); err == nil {
			t.Fatal("非法会话编号")
		}
		q.Helper = "Codex"
		args, err = sessionArgs(name, q)
		if err != nil || strings.Contains(strings.Join(args, " "), "--resume") {
			t.Fatal("协作任务复用了历史")
		}
	}
}

// TestNativeIdentityAndCost 验证原生编号读取和续接费用去重。
func TestNativeIdentityAndCost(t *testing.T) {
	const sid = "c3b66b04-872b-4fbe-a3a4-058a026ef20a"
	var stat callStat
	if _, err := parseClaude(`{"result":"ok","session_id":"`+sid+`"}`, &stat); err != nil || stat.nativeID != sid {
		t.Fatal(err)
	}
	s := &chatSession{ID: 1, Lead: "Claude Code"}
	st := &chatStore{items: []*chatSession{s}}
	for i, total := range []float64{1, 3, 1} {
		st.update(agentEvent{ID: 1, Stat: &callStat{Agent: s.Lead, USD: &total, resumed: i > 0}})
	}
	if *s.Stats[1].USD != 2 || s.Stats[2].USD != nil {
		t.Fatal(s.Stats)
	}
}

// TestUsageGuard 拒绝负值并确保各家思考等级不会串用。
func TestUsageGuard(t *testing.T) {
	if (cliTokens{Input: -1, Output: 5, Read: 2}).counts(true) != nil || (tokenCount{Total: 9}).difference(tokenCount{Total: -1}) != nil {
		t.Fatal("负值被计入统计")
	}
	q := agentRequest{ClaudeEffort: "low", AgyEffort: "high"}
	for _, name := range []string{"Claude Code", "Antigravity"} {
		args, err := sessionArgs(name, q)
		if err != nil || name == "Claude Code" && !strings.Contains(strings.Join(args, " "), "--effort low") ||
			name == "Antigravity" && strings.Contains(strings.Join(args, " "), "--effort") {
			t.Fatal(args)
		}
	}
}

// TestParallelHelpers 用屏障验证两位协作者可并发且结果不会乱序。
func TestParallelHelpers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	q := agentRequest{ID: 1, Lead: "Codex", Helper: "Claude Code", Second: "Antigravity", parallel: true}
	ready := make(chan struct{})
	seen := make(chan struct{})
	result, ok := collectHelpers(ctx, q, "", "任务", func(c context.Context, name, _, _ string) (string, error) {
		if name == q.Helper {
			close(ready)
			select {
			case <-seen:
			case <-c.Done():
				return "", c.Err()
			}
		} else {
			<-ready
			close(seen)
		}
		return name, nil
	}, func(agentEvent) {})
	if !ok || result != "\n[Claude Code]\nClaude Code\n[Antigravity]\nAntigravity" {
		t.Fatal(result)
	}
}

// TestDailyUsage 确认明细淘汰后摘要仍包含当天所有已知用量。
func TestDailyUsage(t *testing.T) {
	s := &chatSession{ID: 1, Project: "p", Dir: "p"}
	store := chatStore{items: []*chatSession{s}}
	for range 258 {
		store.update(agentEvent{ID: 1, Stat: &callStat{At: time.Now().UnixMilli(), Tokens: &tokenCount{Total: 7}}})
	}
	got := store.snapshot(map[string]string{"p": "p"}, 0)[0]
	if len(s.Stats) != 256 || len(got.Stats) != 1 || got.Today.Calls != 258 || got.Today.Tokens != 1806 || got.Today.HasUSD {
		t.Fatal(got.Today)
	}
}

// TestHelperFailure 验证失败取消另一协作者且仅发出一次结束事件。
func TestHelperFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	q := agentRequest{ID: 1, Lead: "Codex", Helper: "Claude Code", Second: "Antigravity", parallel: true}
	var done []agentEvent
	runAgentFlow(ctx, q, "", func(c context.Context, name, _, _ string) (string, error) {
		if name == q.Lead {
			return "分派", nil
		}
		if name == q.Helper {
			return "", context.Canceled
		}
		<-c.Done()
		return "", c.Err()
	}, func(e agentEvent) {
		if e.Done {
			done = append(done, e)
		}
	})
	if ctx.Err() != nil || len(done) != 1 || !done[0].Failed || done[0].Agent != q.Helper {
		t.Fatal(done)
	}
}

// TestHelperSlots 验证协作占用两个名额，容量不足时自动串行。
func TestHelperSlots(t *testing.T) {
	for _, limit := range []int{1, 2, 3} {
		s := chatStore{limit: limit, jobs: agentSessions{}}
		for i := 1; i <= 2; i++ {
			s.items = append(s.items, &chatSession{ID: i, Dir: "dir", Project: "p"})
			s.queue = append(s.queue, agentRequest{ID: i, Project: "p", Second: "Antigravity"})
		}
		s.schedule(map[string]string{"p": "dir"}, func(q agentRequest, dir string) error {
			s.jobs[q.ID] = &agentJob{parallel: q.parallel}
			return nil
		})
		if s.jobs[1].parallel != (limit > 1) || len(s.jobs) != 1+limit/3 || s.jobs[2] != nil && s.jobs[2].parallel {
			t.Fatal(limit, s.jobs)
		}
	}
}

// TestPermissionModes 校验命令行权限与协作隔离。
func TestPermissionModes(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct{ name, mode, flag string }{
		{"Claude Code", "auto", "--permission-mode auto"},
		{"Claude Code", "full", "--permission-mode bypassPermissions"},
		{"Antigravity", "auto", "acp --sandbox"},
		{"Antigravity", "full", "--dangerously-skip-permissions"},
	} {
		q := agentRequest{ID: 1, Project: "p", Lead: tt.name, Prompt: "test", Write: true, Permission: tt.mode}
		if err := q.validate(dir); err != nil {
			t.Fatal(err)
		}
		args, err := sessionArgs(q.Lead, q)
		if err != nil || !strings.Contains(strings.Join(args, " "), tt.flag) || tt.name == "Antigravity" && tt.mode == "auto" && agyMode(q) != "auto" {
			t.Fatal(args, err)
		}
		q.Helper = "Codex"
		if q.canWrite("Codex", "协作") || q.canWrite(q.Lead, "分派") || !q.canWrite(q.Lead, "汇总") {
			t.Fatal("主角色权限错误")
		}
		q.Plan = true
		if q.validate(dir) == nil {
			t.Fatal("计划接受写入")
		}
	}
}

// TestRedactExcerptPartial 验证局部脱敏保留错误上下文与文件位置，同时完全遮盖各类凭据值。
func TestRedactExcerptPartial(t *testing.T) {
	in := strings.Join([]string{
		"ERROR invalid token at auth.go:88",
		`ERROR login failed: password=mySecret99 {"api_key": "sk-abc123456789", "ok": false}`,
		"Authorization: Bearer topSecretJwtValue",
		"Cookie: sid=cookieSecret1; theme=dark",
		"connect postgres://admin:dbPass123@127.0.0.1:5432/app?token=qSecret",
		"run --token \"spaced secret value\" --verbose",
	}, "\n")
	got := redactExcerpt(in)
	for _, leaked := range []string{"mySecret99", "sk-abc123456789", "topSecretJwtValue", "cookieSecret1", "admin:dbPass123", "qSecret", "spaced secret value"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("未脱敏敏感值 %q:\n%s", leaked, got)
		}
	}
	for _, kept := range []string{"ERROR invalid token at auth.go:88", "ERROR login failed:", `"ok": false`, "Authorization: Bearer [已脱敏]", "postgres://[已脱敏]@127.0.0.1:5432/app", "--verbose"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("错误上下文被误删 %q:\n%s", kept, got)
		}
	}
	if pk := redactExcerpt("-----BEGIN RSA PRIVATE KEY-----\nabcdef"); strings.Contains(pk, "abcdef") {
		t.Fatalf("未拦截私钥: %s", pk)
	}
}

// TestRedactExcerptAuthorizationAndFormats 验证 JSON Authorization、非标准认证方案及 Cookie 脱敏无绕过与残留。
func TestRedactExcerptAuthorizationAndFormats(t *testing.T) {
	in := strings.Join([]string{
		`{"authorization": "Basic dXNlcjpwYXNz", "ok": true}`,
		`{"authorization": "plainSecretVal"}`,
		`{"Proxy-Authorization": "Bearer proxySecret99"}`,
		`Authorization: ApiKey apiKeySecret88`,
		`curl -H "Authorization: ApiKey curlSecret77" https://example.com/health`,
		`Proxy-Authorization: Basic cHJveHk6cGFzcw==`,
		`Cookie: sid=cookieSecret1; theme=dark`,
	}, "\n")
	got := redactExcerpt(in)
	for _, leaked := range []string{"dXNlcjpwYXNz", "plainSecretVal", "proxySecret99", "ApiKey", "apiKeySecret88", "curlSecret77", "cHJveHk6cGFzcw==", "cookieSecret1"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("脱敏存在绕过，泄漏 %q:\n%s", leaked, got)
		}
	}
	for _, kept := range []string{
		`"authorization": "[已脱敏]"`,
		`"ok": true`,
		`"Proxy-Authorization": "[已脱敏]"`,
		`Authorization: [已脱敏]`,
		`https://example.com/health`,
		`Proxy-Authorization: Basic [已脱敏]`,
		`Cookie: [已脱敏]`,
	} {
		if !strings.Contains(got, kept) {
			t.Fatalf("期望保留上下文或标准标记 %q:\n%s", kept, got)
		}
	}
	if strings.Contains(got, "[已脱敏]]") {
		t.Fatalf("脱敏标记存在多余右括号:\n%s", got)
	}
}

func TestRedactSingleLineCommands(t *testing.T) {
	for _, line := range []string{"run --token abc12345678", "Bearer abc12345678", "run sk-abc12345678", "run ghp_abc12345678"} {
		if strings.Contains(redactExcerpt(line), "abc12345678") {
			t.Fatal("无冒号和等号的凭据未脱敏")
		}
	}
	if got := redactExcerpt("  npm run dev -- --port 3000  "); got != "npm run dev -- --port 3000" {
		t.Fatal(got)
	}
}
