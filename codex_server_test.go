package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCodexTurn 模拟官方协议帧，验证恢复、流式消息、权限决策和最终回答。
func TestCodexTurn(t *testing.T) {
	frames := `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"thread"},"model":"model-a","sandbox":{"type":"workspaceWrite"}}}
{"id":3,"result":{"turn":{"id":"turn"}}}
{"method":"item/agentMessage/delta","params":{"threadId":"thread","turnId":"turn","delta":"正在分析"}}
{"method":"item/commandExecution/requestApproval","id":7,"params":{"threadId":"thread","turnId":"turn","command":"go test ."}}
{"method":"item/completed","params":{"threadId":"other","turnId":"turn","item":{"type":"agentMessage","text":"别的会话"}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","text":"完成","phase":"final_answer"}}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"turn","status":"completed"}}}
`
	var out strings.Builder
	q := agentRequest{ID: 1, Lead: "Codex", Model: "model-a", Effort: "high", Thread: "thread", Write: true}
	choices := make(chan string, 1)
	var delta, approval string
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	body, err := codexTurn(ctx, strings.NewReader(frames), &out, q, t.TempDir(), "测试", choices, func(e agentEvent) {
		if e.Approval != "" {
			approval = e.Approval
			choices <- "accept"
		}
		delta += e.Delta
	})
	if err != nil || body != "完成" || delta != "正在分析" || !strings.Contains(approval, "go test .") {
		t.Fatal(err, body, delta, approval)
	}
	for _, word := range []string{"thread/resume", `"decision":"accept"`, `"effort":"high"`, `"model":"model-a"`} {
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
		if err := store.handle(chatCommand{ID: 3, Action: op}, dirs, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.items) != 0 {
		t.Fatal("归档删除失败")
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
		return store.handle(chatCommand{ID: n, ApprovalID: key, Action: action}, dirs, nil, nil)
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
