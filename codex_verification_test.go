package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// TestCodexVerification 按命令和目录区分复测，确保无关成功、搜索和权限拒绝不会冒充通过。
func TestCodexVerification(t *testing.T) {
	dir := t.TempDir()
	var tests codexTests
	ok, fail := 0, 1
	for _, cmd := range []string{"rg missing", "echo go test", "go test .; echo ok", "npm test | echo"} {
		if tests.record(dir, dir, cmd, "failed", "", &fail) != nil {
			t.Fatal(cmd)
		}
	}
	if tests.record(dir, t.TempDir(), "go test .", "completed", "", &ok) != nil {
		t.Fatal("识别了其他项目测试")
	}
	cmd := `"C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe" -Command 'node --test sum.test.cjs'`
	failed := tests.record(dir, dir, cmd, "failed", "spawn EPERM", &fail)
	if failed == nil || failed.Status != "failed" || failed.Command != "node --test sum.test.cjs" || !strings.Contains(failed.Hint, "沙箱") {
		t.Fatal(failed)
	}
	if v := tests.record(dir, dir, "go test .", "completed", "", &ok); v != failed {
		t.Fatal("无关测试清除了失败", v)
	}
	if v := tests.record(dir, filepath.Join(dir, "sub"), cmd, "completed", "", &ok); v != failed {
		t.Fatal("不同目录清除了失败", v)
	}
	if v := tests.record(dir, dir, cmd, "declined", "", nil); v != failed {
		t.Fatal("拒绝重试清除了失败", v)
	}
	second := tests.record(dir, dir, "npm test --token=unsafe", "failed", "", nil)
	if second == nil || second.Status != "failed" || strings.Contains(second.Command, "unsafe") {
		t.Fatal("失败记录未脱敏", second)
	}
	if v := tests.record(dir, dir, cmd, "completed", "", &ok); v != second {
		t.Fatal("遗漏另一个失败", v)
	}
	if v := tests.record(dir, dir, "npm test --token=unsafe", "completed", "", &ok); v.Status != "passed" {
		t.Fatal(v)
	}
	if v := tests.record(dir, dir, "go test .", "completed", "", nil); v.Status != "unverified" {
		t.Fatal("无退出码仍标记通过")
	}
	if v := tests.record(dir, dir, `.\.tools\go\bin\go.exe test -run TestX .`, "completed", "", &ok); v == nil || v.Status != "passed" {
		t.Fatal("未识别本地 Go 测试")
	}
}

// 扩大筛选范围的复测应覆盖原失败，其他文件、目录和不相交的筛选不能清除失败。
func TestCodexVerificationBroaderRetry(t *testing.T) {
	dir, ok, fail := t.TempDir(), 0, 1
	for _, tc := range []struct{ failed, retry, unrelated string }{
		{`D:\DevDeck\.tools\go\bin\go.exe test -v -run "TestShellWndProcFrameless" D:\DevDeck`, `D:\DevDeck\.tools\go\bin\go.exe test -v -run "TestShell|TestDashboardWallpaper" D:\DevDeck`, `D:\DevDeck\.tools\go\bin\go.exe test -v -run "TestDashboardWallpaper" D:\DevDeck`},
		{`node --test --test-name-pattern "窗口聚焦" panel.test.cjs`, `node --test --test-name-pattern "回调|窗口聚焦|无边框" panel.test.cjs`, `node --test --test-name-pattern "窗口聚焦" other.test.cjs`},
		{`go test -run 'TestA|TestB' .`, "go test .", "go test -run TestA ."},
	} {
		var tests codexTests
		failed := tests.record(dir, dir, tc.failed, "failed", "", &fail)
		if failed == nil || tests.record(dir, dir, tc.unrelated, "completed", "", &ok) != failed ||
			tests.record(dir, filepath.Join(dir, "sub"), tc.retry, "completed", "", &ok) != failed {
			t.Fatal("无关复测清除了失败", tc.failed)
		}
		if v := tests.record(dir, dir, tc.retry, "completed", "", &ok); v == nil || v.Status != "passed" {
			t.Errorf("扩大范围复测后仍失败 %s: %+v", tc.retry, v)
		}
	}
}

// TestCodexVerificationPipeline 验证过滤后的摘要、失败复测和自动合并边界。
func TestCodexVerificationPipeline(t *testing.T) {
	dir := t.TempDir()
	var tests codexTests
	ok := 0
	const cmd = `node --test --test-name-pattern="输入框用量|顶栏实时用量" workbench/panel.test.cjs`
	const pipeline = `pwsh.exe -Command 'git diff --check; ` + cmd + ` 2>&1 | Select-Object -Last 16'`
	if isTestCommand(pipeline) {
		t.Fatal("管道结果不能用于自动合并")
	}
	for _, tc := range []struct{ output, want string }{
		{"# pass 2\r\n# fail 0\r\n# cancelled 0\r\n# skipped 0", "passed"},
		{"# fail 0", "unverified"},
		{"# pass 0\n# fail 0\n# cancelled 0", "unverified"},
		{"# pass 1\n# fail 1\n# cancelled 0", "failed"},
		{"", "failed"},
	} {
		v := tests.record(dir, dir, pipeline, "completed", tc.output, &ok)
		if v == nil || v.Status != tc.want || v.Command != cmd || v.ExitCode != nil || v.Hint == "" {
			t.Fatalf("%q: %+v", tc.output, v)
		}
	}
	if v := tests.record(dir, dir, cmd, "completed", "", &ok); v == nil || v.Status != "passed" {
		t.Fatal("直接复测未清除失败", v)
	}
}

// TestCodexVerificationQueue 终帧缺少命令时仍识别失败，保留回复、原生线程和暂停队列，手动继续后重置本轮。
func TestCodexVerificationQueue(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	path := filepath.Join(t.TempDir(), "history.json")
	store, err := loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	request := agentRequest{Project: "p", Lead: "Codex", Prompt: "执行测试"}
	if err = store.handle(chatCommand{Action: "send", ID: 1, SendID: 1, Request: request}, dirs); err != nil {
		t.Fatal(err)
	}
	if err = store.handle(chatCommand{Action: "enqueueFollow", ID: 1, SendID: 1, FollowID: 2, Request: agentRequest{Project: "p", Prompt: "下一步"}}, dirs); err != nil {
		t.Fatal(err)
	}
	store.queue = nil
	s := store.find(1)
	s.Status = "进行中"
	cwd, _ := json.Marshal(dir)
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"t"},"sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"r"}}}
{"method":"item/started","params":{"threadId":"t","turnId":"r","item":{"id":"a","type":"commandExecution","command":"node --test a.cjs","cwd":` + string(cwd) + `}}}
{"method":"item/completed","params":{"threadId":"t","turnId":"r","item":{"id":"a","type":"commandExecution","exitCode":1}}}
{"method":"item/completed","params":{"threadId":"t","turnId":"r","item":{"id":"b","type":"commandExecution","command":"go test .","exitCode":0,"cwd":` + string(cwd) + `}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"completed","items":[{"type":"agentMessage","text":"已回复"}]}}}
`
	var out strings.Builder
	request.ID = 1
	body, err := codexTurn(t.Context(), strings.NewReader(frames), &out, request, dir, "test", nil, store.update)
	if err != nil {
		t.Fatal(err)
	}
	store.update(agentEvent{ID: 1, Agent: "Codex", Done: true, Body: body, Stage: "回答"})
	if s.testsPassed || !s.testsFailed() || s.Status != "已完成" || len(store.queue) != 0 || len(s.Follows) != 1 || !s.Follows[0].Paused {
		t.Fatal("测试失败后未暂停", s.Verification, s.Follows)
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	s = store.find(1)
	if err = store.ensureBody(s); err != nil {
		t.Fatal(err)
	}
	answer := s.Messages[len(s.Messages)-1]
	if !s.testsFailed() || s.Thread != "t" || !s.Follows[0].Paused || !answer.Context || answer.Body != "已回复" || answer.Verification == nil || answer.Verification.Command != "node --test a.cjs" || *answer.Verification.ExitCode != 1 {
		t.Fatal("恢复后丢失验证结果", answer)
	}
	if err = store.handle(chatCommand{Action: "resumeFollow", ID: 1, FollowID: 2}, dirs); err != nil {
		t.Fatal(err)
	}
	if s.Verification != nil || len(store.queue) != 1 || store.queue[0].Thread != "t" || len(s.Follows) != 0 {
		t.Fatal("手动恢复失败")
	}
	store.queue = nil
	s.Status = "进行中"
	store.update(agentEvent{ID: 1, Agent: "Codex", Done: true, Body: "正常回复", Stage: "回答"})
	if s.Status != "已完成" || s.Verification != nil || s.Messages[len(s.Messages)-1].Verification != nil || answer.Verification.Status != "failed" {
		t.Fatal("正常续聊应清除会话失败标记并保留旧回复的失败记录")
	}
}

// TestCodexVerificationEdits 修改后撤销旧的通过标记，先前失败仍需明确复测。
func TestCodexVerificationEdits(t *testing.T) {
	s := &chatSession{ID: 1, Lead: "Codex", Status: "进行中", Verification: &testVerification{Status: "passed"}, testsPassed: true}
	store := chatStore{items: []*chatSession{s}}
	edit := agentEvent{ID: 1, Agent: "Codex", ActivityItem: &agentActivity{Kind: "edit", Status: "done"}}
	store.update(edit)
	if s.Verification.Status != "unverified" || s.testsPassed {
		t.Fatal("修改后保留过期的通过记录")
	}
	s.Verification = &testVerification{Status: "failed"}
	store.update(edit)
	if !s.testsFailed() {
		t.Fatal("修改覆盖了待复测的失败")
	}
	s.Parallel = &parallelTree{Auto: true}
	store.update(agentEvent{ID: 1, Agent: "Codex", Done: true, Body: "回复"})
	if len(store.treeQueue) > 0 {
		t.Fatal("存在失败仍自动收尾")
	}
}
