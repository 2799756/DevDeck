package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCodexTurn 模拟官方协议帧，验证恢复、流式消息、权限决策和最终回答。
func TestCodexTurn(t *testing.T) {
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"thread"},"model":"model-a","sandbox":{"type":"workspaceWrite"}}}
{"id":3,"result":{"turn":{"id":"turn"}}}
{"method":"account/rateLimits/updated","params":{"rateLimits":{"primary":{"usedPercent":12,"windowDurationMins":300}}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"old","item":{"type":"fileChange","status":"completed","changes":[{"path":"bad"}]}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"turn","item":{"type":"fileChange","status":"failed","changes":[{"path":"bad"}]}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"turn","item":{"type":"fileChange","status":"completed","changes":[{"path":"a","kind":{"type":"add"},"diff":"ok"}]}}}
{"method":"item/agentMessage/delta","params":{"threadId":"thread","turnId":"turn","delta":"正在分析"}}
{"method":"item/agentMessage/delta","params":{"threadId":"thread","turnId":"turn","delta":"，请确认"}}
{"method":"item/commandExecution/requestApproval","id":7,"params":{"threadId":"thread","turnId":"turn","command":"go test ."}}
{"method":"item/completed","params":{"threadId":"other","turnId":"turn","item":{"type":"agentMessage","text":"别的会话"}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","text":"完成","phase":"final_answer"}}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"turn","status":"completed"}}}
`
	var out strings.Builder
	q := agentRequest{ID: 1, Lead: "Codex", Model: "model-a", Effort: "high", Thread: "thread", Write: true}
	var got []reportedChange
	var previews []activityFile
	q.report = func(items []reportedChange) { got = append(got, items...) }
	choices := make(chan string, 1)
	var delta, approval string
	limits := []allowance{{Agent: "Codex", Name: "每周", Remaining: 50}, {Agent: "Antigravity", Name: "daily", Remaining: 60}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	body, err := codexTurn(ctx, strings.NewReader(frames), &out, q, t.TempDir(), "测试", choices, func(e agentEvent) {
		if e.ActivityItem != nil {
			previews = append(previews, e.ActivityItem.Files...)
		}
		if e.Approval != "" {
			if delta != "正在分析，请确认" {
				t.Fatal("审批前未刷新文本")
			}
			approval = e.Approval
			choices <- "accept"
		}
		delta += e.Delta
		limits = mergeCodexLimits(limits, e.limits)
	})
	if len(limits) != 3 || limits[2].Remaining != 88 || limits[2].Name != "5 小时" {
		t.Fatal(limits)
	}
	if err != nil || body != "完成" || delta != "正在分析，请确认" || !strings.Contains(approval, "go test .") {
		t.Fatal(err, body, delta, approval)
	}
	if len(previews) != 1 || previews[0].Patch != "+ok\n" {
		t.Fatal(previews)
	}
	if len(got) != 1 || got[0].Path != "a" || got[0].Kind.Type != "add" {
		t.Fatal(got)
	}
	for _, word := range []string{"thread/resume", `"windows":{"sandbox":"unelevated"}`, `"approvalPolicy":"on-request"`, `"decision":"accept"`, `"effort":"high"`, `"model":"model-a"`} {
		if !strings.Contains(out.String(), word) {
			t.Fatal(word, out.String())
		}
	}
	q.Write = false
	out.Reset()
	if _, err := codexTurn(ctx, strings.NewReader(frames), &out, q, t.TempDir(), "测试", choices, func(agentEvent) {}); err == nil || strings.Contains(out.String(), "turn/start") {
		t.Fatal("沙箱不匹配时仍继续运行")
	}
}

// TestCodexPermissionModes 检查审核请求、已配置沙箱及权限不匹配时的中止行为。
func TestCodexPermissionModes(t *testing.T) {
	const frames = `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"t"},"sandbox":{"type":"readOnly"},"approvalPolicy":"untrusted"}}
{"id":3,"result":{"turn":{"id":"r"}}}
{"method":"item/fileChange/requestApproval","id":7,"params":{"threadId":"t","turnId":"r"}}
{"method":"item/completed","params":{"threadId":"t","turnId":"r","item":{"type":"agentMessage","text":"完成","phase":"final_answer"}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"completed"}}}
`
	q := agentRequest{ID: 1, Lead: "Codex", Write: true, Review: true}
	var out strings.Builder
	ch := make(chan string, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := codexTurn(ctx, strings.NewReader(frames), &out, q, t.TempDir(), "test", ch, func(e agentEvent) {
		if e.Approval != "" {
			ch <- "decline"
		}
	})
	if err != nil || !strings.Contains(out.String(), `"decision":"decline"`) || !strings.Contains(out.String(), `"approvalPolicy":"untrusted"`) || !strings.Contains(out.String(), `"sandbox":"read-only"`) {
		t.Fatal(err, out.String())
	}
	out.Reset()
	wrong := strings.Replace(frames, "untrusted", "never", 1)
	if _, err = codexTurn(ctx, strings.NewReader(wrong), &out, q, t.TempDir(), "test", nil, func(agentEvent) {}); err == nil || strings.Contains(out.String(), "turn/start") {
		t.Fatal("审核策略不匹配时仍继续运行")
	}
	out.Reset()
	q.Review = false
	configured := strings.Replace(frames, `{"id":2`, `{"id":4,"result":{"config":{"windows":{"sandbox":"elevated"}}}}
{"id":2`, 1)
	configured = strings.Replace(configured, "untrusted", "on-request", 1)
	if _, err = codexTurn(ctx, strings.NewReader(configured), &out, q, t.TempDir(), "test", nil, func(agentEvent) {}); err == nil || !strings.Contains(err.Error(), "只读沙箱") || strings.Contains(out.String(), "unelevated") || strings.Contains(out.String(), "turn/start") {
		t.Fatal(err, out.String())
	}
}

// TestCodexWindowsSandbox 检查只读和计划模式的线程级兼容配置及实例显式选择。
func TestCodexWindowsSandbox(t *testing.T) {
	const frames = `{"id":1,"result":{}}
{"id":4,"result":{"config":CONFIG}}
{"id":2,"result":{"thread":{"id":"t"},"sandbox":{"type":"readOnly"},"approvalPolicy":"never"}}
{"id":3,"result":{"turn":{"id":"r"}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"completed","items":[{"type":"agentMessage","text":"ok"}]}}}
`
	for _, tc := range []struct {
		config                 string
		plan, prefer, fallback bool
	}{
		{`{}`, false, true, true},
		{`{}`, true, true, true},
		{`{"features":{"prefer_mxc":false}}`, false, false, true},
		{`{"windows":{"allow_mxc":false}}`, false, false, true},
		{`{"windows":{"sandbox":"elevated"}}`, true, false, false},
		{`{"windows":{"sandbox":"unelevated"}}`, false, false, false},
		{`{"windows":{"sandbox":"mxc"}}`, true, false, false},
	} {
		var out strings.Builder
		q := agentRequest{ID: 1, Lead: "Codex", Plan: tc.plan}
		_, err := codexTurn(t.Context(), strings.NewReader(strings.Replace(frames, "CONFIG", tc.config, 1)), &out, q, t.TempDir(), "read", nil, func(agentEvent) {})
		wire := out.String()
		if err != nil || strings.Contains(wire, `"prefer_mxc":true`) != tc.prefer || strings.Contains(wire, `"sandbox":"unelevated"`) != tc.fallback ||
			!strings.Contains(wire, `"sandbox":"read-only"`) || !strings.Contains(wire, `"approvalPolicy":"never"`) || strings.Contains(wire, "danger-full-access") {
			t.Fatal(tc, err, wire)
		}
	}
	var out strings.Builder
	bad := `{"id":1,"result":{}}
{"id":4,"error":{"message":"policy error"}}
`
	_, err := codexTurn(t.Context(), strings.NewReader(bad), &out, agentRequest{}, t.TempDir(), "read", nil, func(agentEvent) {})
	if err == nil || !strings.Contains(err.Error(), "沙箱") || strings.Contains(out.String(), "thread/start") {
		t.Fatal("无法读取配置时仍启动线程", err)
	}
}

// TestCodexFileApproval 只向所属审批传递脱敏差异，拒绝、过期或其他轮次的补丁不能入库。
func TestCodexFileApproval(t *testing.T) {
	const frames = `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"t"},"sandbox":{"type":"readOnly"},"approvalPolicy":"untrusted"}}
{"id":3,"result":{"turn":{"id":"r"}}}
{"method":"item/started","params":{"threadId":"t","turnId":"r","item":{"id":"a","type":"fileChange","changes":[{"path":"a.go","kind":{"type":"update"},"diff":"@@ -1 +1,2 @@\n-old\n+new\n+password=unsafe"},{"path":".env","kind":{"type":"add"},"diff":"unsafe"}]}}}
{"method":"item/started","params":{"threadId":"t","turnId":"other","item":{"id":"a","type":"fileChange","changes":[{"path":"wrong.go","kind":{"type":"add"},"diff":"bad"}]}}}
{"method":"item/fileChange/requestApproval","id":5,"params":{"threadId":"other","turnId":"r","itemId":"a"}}
{"method":"item/fileChange/requestApproval","id":6,"params":{"threadId":"t","turnId":"r","itemId":"b"}}
{"method":"item/fileChange/requestApproval","id":7,"params":{"threadId":"t","turnId":"r","itemId":"a","reason":"review"}}
{"method":"item/completed","params":{"threadId":"t","turnId":"r","item":{"id":"a","type":"fileChange","status":"declined"}}}
{"method":"item/fileChange/requestApproval","id":8,"params":{"threadId":"t","turnId":"r","itemId":"a"}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"completed","items":[{"type":"agentMessage","text":"ok"}]}}}
`
	var out strings.Builder
	q := agentRequest{ID: 1, Lead: "Codex", Write: true, Review: true}
	ch := make(chan string, 1)
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 1, Dir: dir, Project: "p", Status: "进行中"}
	store := chatStore{items: []*chatSession{s}, jobs: agentSessions{1: {decisions: ch}}}
	count := 0
	_, err := codexTurn(t.Context(), strings.NewReader(frames), &out, q, dir, "edit", ch, func(e agentEvent) {
		store.update(e)
		if e.ActivityItem != nil && len(e.ActivityItem.Files) > 0 {
			t.Fatal("待确认或拒绝的文件进入活动")
		}
		if e.Approval == "" {
			return
		}
		count++
		p := store.snapshot(dirs, 1)[0].Interaction.FileChange
		if p == nil || store.snapshot(dirs, 0)[0].Interaction != nil {
			t.Fatal("审批预览归属错误")
		}
		if count == 2 {
			if p.Total != 2 || len(p.Files) != 1 || p.Files[0].Path != "a.go" || !p.Files[0].Limited || !strings.Contains(p.Files[0].Patch, "+new") || strings.Contains(p.Files[0].Patch, "unsafe") || !strings.Contains(e.Approval, "review") {
				t.Fatal("预览错误", p, e.Approval)
			}
		} else if p.Total != 0 || len(p.Files) != 0 {
			t.Fatal("串用预览", p)
		}
		if err := store.handle(chatCommand{ID: 1, Action: "decline", ApprovalID: s.ApprovalID}, dirs); err != nil {
			t.Fatal(err)
		}
		if s.Interaction != nil || strings.Contains(s.Messages[len(s.Messages)-1].Body, "+new") {
			t.Fatal("审批后仍保留补丁")
		}
	})
	if err != nil || count != 3 || !strings.Contains(out.String(), "-32601") {
		t.Fatal(err, count, out.String())
	}
}

// TestChatHistory 验证中断恢复、会话归属、归档与正文按需加载。
func TestChatHistory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.json")
	store, err := loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &chatSession{ID: 3, Project: "a", Dir: dir, Thread: "thread", Status: "待确认", Approval: "old"}
	s.append(chatMessage{Body: "hello"})
	store.items = []*chatSession{s}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store, err = loadChats(path)
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"a": dir}
	list := store.snapshot(dirs, 0)
	if len(list) != 1 || list[0].Status != "失败" || list[0].Messages != nil || list[0].Thread != "" || list[0].Dir != "" {
		t.Fatal(list)
	}
	if len(store.snapshot(dirs, 3)[0].Messages) != 2 || len(store.snapshot(map[string]string{"a": "elsewhere"}, 3)) != 0 {
		t.Fatal("会话加载错误")
	}
	for _, op := range []string{"archive", "restore", "archive", "delete"} {
		if err := store.handle(chatCommand{ID: 3, Action: op}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.items) != 0 {
		t.Fatal("归档删除失败")
	}
}

// TestSessionSidebar 验证置顶、重命名和归档在重载后保留正文。
func TestSessionSidebar(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	file := filepath.Join(dir, "history.json")
	s := &chatSession{ID: 7, Project: "p", Dir: dir, Status: "已完成"}
	s.append(chatMessage{Body: "原文", At: 1234})
	store := &chatStore{file: file, items: []*chatSession{s}}
	for _, action := range []string{"pin", "rename", "archive"} {
		if err := store.handle(chatCommand{ID: 7, Action: action, Request: agentRequest{Prompt: " 新标题 "}}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.workspaceChats(dirs, 7)
	if err != nil || len(rows) != 1 || rows[0].Status != "已归档" || rows[0].Title != "新标题" || !rows[0].Pinned || rows[0].LastMessageAt != 1234 || len(rows[0].Messages) != 1 || rows[0].Messages[0].Body != "原文" {
		t.Fatal(rows, err)
	}
	if store.handle(chatCommand{ID: 7, Action: "unpin"}, dirs) == nil {
		t.Fatal("归档应只读")
	}
	for _, action := range []string{"restore", "unpin"} {
		if err := store.handle(chatCommand{ID: 7, Action: action}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	if store.find(7).Pinned || store.find(7).Status != "已完成" {
		t.Fatal("恢复状态错误")
	}
}

// TestCodexLocalThread 验证真实临时线程的沙箱协商，不发送用户消息。
func TestCodexLocalThread(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_CODEX") != "1" {
		t.Skip("仅在本机集成验证时运行")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	_, err := agentTransport(ctx, agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
		c, err := connectCodex(r, w)
		if err != nil {
			return "", err
		}
		var result struct {
			Thread  struct{ ID string }
			Sandbox struct{ Type string }
		}
		err = c.request(2, "thread/start", rpcFields{"cwd": dir, "ephemeral": true, "sandbox": "read-only", "approvalPolicy": "never"}, &result)
		if err == nil && (result.Thread.ID == "" || result.Sandbox.Type != "readOnly") {
			t.Errorf("线程或沙箱异常：%q", result.Sandbox.Type)
		}
		return "", err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestApprovalOwnership 验证连续审批和同项目并发会话不会复用旧决策。
func TestApprovalOwnership(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	store := &chatStore{jobs: agentSessions{}}
	for _, n := range []int{1, 2} {
		store.items = append(store.items, &chatSession{ID: n, Project: "p", Dir: dir})
		store.jobs[n] = &agentJob{decisions: make(chan string, 1)}
		store.update(agentEvent{ID: n, Approval: "同一条命令"})
	}
	first := store.snapshot(dirs, 1)
	if first[0].ApprovalID == "" || first[1].ApprovalID != "" {
		t.Fatal("审批编号未隔离")
	}
	decide := func(n int, key, action string) error {
		return store.handle(chatCommand{ID: n, ApprovalID: key, Action: action}, dirs)
	}
	key := first[0].ApprovalID
	if decide(2, key, "accept") == nil || decide(1, "", "accept") == nil {
		t.Fatal("错误会话或缺失编号被接受")
	}
	if err := decide(1, key, "accept"); err != nil {
		t.Fatal(err)
	}
	if got := <-store.jobs[1].decisions; got != "accept" {
		t.Fatal(got)
	}
	store.update(agentEvent{ID: 1, Approval: "同一条命令"})
	if decide(1, key, "accept") == nil || len(store.jobs[1].decisions) != 0 {
		t.Fatal("旧审批被重放")
	}
	if err := decide(1, store.find(1).ApprovalID, "decline"); err != nil {
		t.Fatal(err)
	}
	if got := <-store.jobs[1].decisions; got != "decline" || len(store.jobs[2].decisions) != 0 {
		t.Fatal("决策串流")
	}
}

// TestCompactReceipt 验证压缩使用专用接口，忽略其他线程回执和提前到达的事件。
func TestCompactReceipt(t *testing.T) {
	frames := `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"thread"},"model":"m","sandbox":{"type":"readOnly"}}}
{"method":"turn/started","params":{"threadId":"thread","turn":{"id":"op"}}}
{"id":3,"result":{}}
{"method":"turn/completed","params":{"threadId":"other","turn":{"id":"op","status":"failed"}}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"op","status":"completed"}}}
`
	for _, ok := range []bool{true, false} {
		input := frames
		if !ok {
			input = strings.Replace(input, "completed\"}}}", "failed\"}}}", 1)
		}
		var out strings.Builder
		_, err := codexTurn(t.Context(), strings.NewReader(input), &out, agentRequest{ID: 1, Thread: "thread", Compact: true, Model: "m"}, "dir", "secret", nil, func(agentEvent) {})
		if (err == nil) != ok || !strings.Contains(out.String(), "thread/compact/start") || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), `"method":"turn/start"`) {
			t.Fatal(err, out.String())
		}
	}
}

// TestImageByteLimits 验证单图和整条消息按解码后的字节数限制。
func TestImageByteLimits(t *testing.T) {
	raw := make([]byte, maxImageBytes+1)
	header, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	copy(raw, header)
	const prefix = "data:image/png;base64,"
	if err := checkAttachment(prefix + base64.StdEncoding.EncodeToString(raw)); err == nil || !strings.Contains(err.Error(), "10 MiB") {
		t.Fatalf("单图超限校验异常：%v", err)
	}
	pic := prefix + base64.StdEncoding.EncodeToString(raw[:maxImageBytes])
	q := agentRequest{ID: 1, Project: "p", Lead: "Codex", Model: "m", Prompt: "图"}
	for range 8 {
		q.ImageURLs = append(q.ImageURLs, pic)
	}
	dir := t.TempDir()
	if err := q.validate(dir); err != nil {
		t.Fatal(err)
	}
	q.ImageURLs = append(q.ImageURLs, prefix+base64.StdEncoding.EncodeToString(header))
	if err := q.validate(dir); err == nil || !strings.Contains(err.Error(), "80 MiB") {
		t.Fatalf("总量超限校验异常：%v", err)
	}
}

// TestImageTier 验证图片格式和模型能力，Fast 仅用于当前轮次。
func TestImageTier(t *testing.T) {
	pic := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII="
	q := agentRequest{ID: 1, Project: "p", Lead: "Codex", Model: "m", ImageURL: pic, FastTier: "priority", Prompt: "图"}
	m := codexModel{Model: "m", InputModalities: []string{"image"}, AdditionalSpeedTiers: []string{"fast"}}
	dir := t.TempDir()
	if err := q.validate(dir); err != nil {
		t.Fatal(err)
	}
	q.ImageURLs = make([]string, maxAttachments)
	for i := range q.ImageURLs {
		q.ImageURLs[i] = pic
	}
	if err := q.validate(dir); err != nil {
		t.Fatal(err)
	}
	q.AttachedFiles = []string{"a.txt"}
	if q.validate(dir) == nil {
		t.Fatal("混合附件数量超限")
	}
	q.AttachedFiles = nil
	q.ImageURLs = append(q.ImageURLs, pic)
	if q.validate(dir) == nil {
		t.Fatal("图片数量超限")
	}
	q.ImageURLs = []string{pic, pic}
	if q.validate(dir) != nil || len(q.images()) != 2 {
		t.Fatal("首图合并失败")
	}
	if checkModelOptions(q, []codexModel{m}) != nil || checkModelOptions(q, nil) == nil || checkAttachment("file:///a.png") == nil {
		t.Fatal("附件限制异常")
	}
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"a"},"model":"m","sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"t"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","text":"ok"}}}
{"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed"}}}
`
	var out strings.Builder
	_, err := codexTurn(t.Context(), strings.NewReader(frames), &out, q, dir, q.Prompt, nil, func(agentEvent) {})
	if err != nil || !strings.Contains(out.String(), `"serviceTierForTurn":"priority"`) || strings.Count(out.String(), pic) != 2 {
		t.Fatal("未发送指定选项", err)
	}
	q.Helper = "Claude Code"
	if q.validate(dir) == nil {
		t.Fatal("图片不应发送给协作组")
	}
}

// TestStage2Activity 验证官方命令输出、推理标签及会话持久化。
// 验证工具活动和读图路径在结束后可从历史恢复。
func TestStage2Activity(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "history.json")
	store, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	s := &chatSession{ID: 1, Project: "p", Dir: dir, Lead: "Codex"}
	store.items = []*chatSession{s}
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"a"},"model":"m","sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"t"}}}
{"method":"item/started","params":{"threadId":"a","turnId":"t","item":{"id":"c","type":"commandExecution","command":"go test"}}}
{"method":"item/commandExecution/outputDelta","params":{"threadId":"a","turnId":"t","itemId":"c","delta":"password=hidden\nok"}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"id":"c","type":"commandExecution","exitCode":1,"durationMs":35}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"id":"r","type":"reasoning","text":"hidden"}}}
{"method":"item/started","params":{"threadId":"a","turnId":"t","item":{"id":"img","type":"imageView","path":"a b.png"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"id":"img","type":"imageView"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"id":"img2","type":"imageView","path":"second.png"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","text":"ok"}}}
{"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed"}}}
`
	var out strings.Builder
	_, err = codexTurn(t.Context(), strings.NewReader(frames), &out, agentRequest{ID: 1, Model: "m"}, dir, "test", nil, store.update)
	if err != nil {
		t.Fatal(err)
	}
	store.update(agentEvent{ID: 1, Stat: &callStat{Agent: "Codex", Millis: 99}})
	store.update(agentEvent{ID: 1, Done: true, Body: "ok"})
	if err = store.save(); err != nil {
		t.Fatal(err)
	}
	store, err = loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	m := store.snapshot(map[string]string{"p": dir}, 1)[0].Messages[0]
	if m.At == 0 || m.Millis != 99 || len(m.Activities) != 5 {
		t.Fatal(m)
	}
	if img := m.Activities[2]; img.Kind != "image" || img.Status != "done" || img.Detail != "a b.png" || m.Activities[3].Detail != "second.png" {
		t.Fatal(m.Activities)
	}
	a := m.Activities[0]
	if a.Millis != 35 || a.Status != "failed" || strings.Contains(a.Detail, "hidden") || !strings.Contains(a.Detail, "ok") || m.Activities[1].Title != "模型推理处理" || m.Activities[1].Detail != "" {
		t.Fatal(m)
	}
}

// TestStage2Attachments 验证附件的项目边界与用户消息隔离。
func TestStage2Attachments(t *testing.T) {
	dir := t.TempDir()
	for path, data := range map[string]string{"a.txt": "正文", ".env": "不可读", "big.txt": strings.Repeat("x", (maxTextKiB<<10)+1), "binary": "a\x00b"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := &chatStore{}
	for _, path := range []string{".env", "../a.txt", "big.txt", "binary", "a.txt"} {
		q := agentRequest{Project: "p", Lead: "Codex", Prompt: "问题", AttachedFiles: []string{path}}
		err := store.handle(chatCommand{ID: 1, Action: "send", Request: q}, map[string]string{"p": dir})
		if (err == nil) != (path == "a.txt") {
			t.Fatal(path, err)
		}
	}
	m := store.items[0].Messages[0]
	if m.Body != "问题" || !strings.Contains(m.Label, "a.txt") || !strings.Contains(store.queue[0].Prompt, "正文") {
		t.Fatal(m)
	}
}

// TestCommentarySequence 验证进展与命令按事件顺序保留且不重复流式正文。
func TestCommentarySequence(t *testing.T) {
	const frames = `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"a"},"sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"t"}}}
{"method":"item/started","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","id":"x","phase":"commentary"}}}
{"method":"item/agentMessage/delta","params":{"threadId":"a","turnId":"t","delta":"先检查"}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","id":"x","phase":"commentary","text":"先检查"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"commandExecution","id":"y","command":"go test"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","id":"z","phase":"final_answer","text":"完成"}}}
{"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed"}}}
`
	s := &chatSession{ID: 1}
	store := chatStore{items: []*chatSession{s}}
	var out strings.Builder
	var started bool
	body, err := codexTurn(t.Context(), strings.NewReader(frames), &out, agentRequest{ID: 1}, t.TempDir(), "test", nil, func(e agentEvent) {
		store.update(e)
		if a := e.ActivityItem; a != nil && a.ID == "x" && a.Status == "running" {
			started = a.Kind == "commentary"
		}
	})
	if !started || err != nil || body != "完成" || s.Partial != "" || len(s.Activities) < 2 || s.Activities[0].Detail != "先检查" || s.Activities[1].Kind != "command" {
		t.Fatal(err, body, s.Activities)
	}
}

// TestLocalAttachments 验证本地附件无需项目路径，且与项目文件共享容量限制。
func TestLocalAttachments(t *testing.T) {
	dir := t.TempDir()
	store := &chatStore{}
	content := strings.Repeat("x", maxTextKiB<<10)
	q := agentRequest{Project: "p", Lead: "Codex", Prompt: "问题", UploadedFiles: []uploadedFile{{"folder/a.txt", content}}}
	if err := store.handle(chatCommand{ID: 1, Action: "send", Request: q}, map[string]string{"p": dir}); err != nil {
		t.Fatal(err)
	}
	if err := store.queue[0].validate(dir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(store.queue[0].Prompt, content) || !strings.Contains(store.items[0].Messages[0].Label, "folder/a.txt") {
		t.Fatal("缺少本地附件")
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := attachmentBlock(dir, []string{"b.txt"}, q.UploadedFiles); err == nil {
		t.Fatal("合计超限")
	}
	q.ID = 2
	q.UploadedFiles[0].Name = "folder/.env"
	if q.validate(dir) == nil {
		t.Fatal("敏感文件未拒绝")
	}
}

// TestRunningAttachments 验证直接引导、排队转引导和正常出队均发送附件正文。
func TestRunningAttachments(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.txt"), []byte(strings.Repeat("a", 2<<20)+"项目内容"), 0600); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"p": dir}
	for _, mode := range []string{"steer", "promote", "queue"} {
		s := &chatSession{ID: 10, Lead: "Codex", Project: "p", Dir: dir, Status: "进行中", CanSteer: true, SendID: 5}
		job := &agentJob{steer: make(chan steerInput, 1)}
		store := &chatStore{items: []*chatSession{s}, jobs: agentSessions{10: job}}
		cmd := chatCommand{Action: "enqueueFollow", ID: 10, SendID: 5, FollowID: 6, Request: agentRequest{Project: "p", Prompt: "检查", AttachedFiles: []string{"p.txt"}, UploadedFiles: []uploadedFile{{"a.txt", "上传内容"}}}}
		if mode == "steer" {
			cmd.Action = "steer"
		}
		if err := store.handle(cmd, dirs); err != nil {
			t.Fatal(err)
		}
		if mode == "promote" {
			if err := store.handle(chatCommand{Action: "steer", ID: 10, SendID: 5, FollowID: 7, QueuedID: 6}, dirs); err != nil {
				t.Fatal(err)
			}
		}
		var body string
		if mode == "queue" {
			delete(store.jobs, 10)
			s.Status = "已完成"
			if err := store.sendFollow(s); err != nil {
				t.Fatal(err)
			}
			body = store.queue[0].Prompt
		} else {
			input := <-job.steer
			body = input.block + input.text
			store.update(agentEvent{ID: 10, steering: &steerResult{steerInput: input, ready: true}})
		}
		if !strings.Contains(body, "项目内容") || !strings.Contains(body, "上传内容") || s.Messages[0].Body != "检查" || !strings.Contains(s.Messages[0].Label, "a.txt") {
			t.Fatal(mode)
		}
	}
}
