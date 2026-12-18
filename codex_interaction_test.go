package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestInputRoundTrip 通过完整模拟协议链路测试提问、错误交互、回执和隐私。
func TestInputRoundTrip(t *testing.T) {
	frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"t"},"model":"m","sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"turn"}}}
{"method":"item/tool/requestUserInput","id":5,"params":{"threadId":"t","turnId":"old","questions":[{"id":"x","question":"obsolete"}]}}
{"method":"item/tool/requestUserInput","id":6,"params":{"threadId":"t","turnId":"turn","questions":[{"id":"x","question":"sensitive","isSecret":true}]}}
{"method":"item/tool/requestUserInput","id":7,"params":{"threadId":"t","turnId":"turn","questions":[{"id":"pick","question":"choose","options":[{"label":"blue"}]},{"id":"note","question":"note"}]}}
{"method":"item/completed","params":{"threadId":"t","turnId":"turn","item":{"type":"agentMessage","text":"ok","phase":"final_answer"}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"turn","status":"completed"}}}
`
	dir := t.TempDir()
	s := &chatSession{ID: 1, Dir: dir, Project: "p", Lead: "Codex", Status: "进行中"}
	decisions := make(chan string, 1)
	store := chatStore{file: filepath.Join(dir, "history.json"), items: []*chatSession{s}, jobs: agentSessions{1: {decisions: decisions}}}
	var out strings.Builder
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	body, err := codexTurn(ctx, strings.NewReader(frames), &out, agentRequest{ID: 1, Lead: "Codex"}, dir, "test", decisions, func(e agentEvent) {
		store.update(e)
		if e.Approval == "" {
			return
		}
		if s.Interaction == nil || len(s.Interaction.Questions) != 2 {
			t.Fatal("题目解析错误")
		}
		if err := store.save(); err != nil {
			t.Fatal(err)
		}
		var raw string
		err := store.db.QueryRow("SELECT header || COALESCE((SELECT group_concat(data) FROM messages WHERE session_id=1),'') FROM sessions WHERE id=1").Scan(&raw)
		if err != nil || strings.Contains(string(raw), "choose") {
			t.Fatal("问题不应写入会话文件")
		}
		send := func(a string, values ...string) error {
			return store.handle(chatCommand{ID: 1, Action: a, ApprovalID: s.ApprovalID, Answers: values}, map[string]string{"p": dir})
		}
		if send("accept") == nil || send("answer", "red", "mock") == nil {
			t.Fatal("错误输入被接受")
		}
		if err := send("answer", "blue", "mock"); err != nil {
			t.Fatal(err)
		}
		if send("answer", "blue", "mock") == nil {
			t.Fatal("重复提交生效")
		}
	})
	if err != nil || body != "ok" || strings.Count(out.String(), "-32601") != 2 || !strings.Contains(out.String(), `"pick":{"answers":["blue"]}`) || !strings.Contains(out.String(), `"note":{"answers":["mock"]}`) {
		t.Fatal("协议回执异常", err, out.String())
	}
}

// TestScopedPermissions 验证本轮授权、拒绝和只读隔离。
func TestScopedPermissions(t *testing.T) {
	for _, op := range []string{"accept", "decline", "readonly", "unknown"} {
		var out strings.Builder
		c := codexRPC{out: json.NewEncoder(&out)}
		f := codexFrame{Method: "item/permissions/requestApproval", ID: json.RawMessage("7"), Params: json.RawMessage(`{"permissions":{"network":{"enabled":true}}}`)}
		if op == "unknown" {
			f.Params = json.RawMessage(`{"permissions":{"network":{"enabled":true},"extra":true}}`)
		}
		ch := make(chan string, 1)
		ch <- op
		err := c.interact(t.Context(), f, agentRequest{Write: op != "readonly"}, true, codexApproval{}, ch, func(e agentEvent) {
			if e.Approval != "" && (!e.Interaction.TurnPermission || !strings.Contains(e.Approval, "网络")) {
				t.Fatal("范围不明确")
			}
		})
		expected := map[string]string{"accept": `"enabled":true`, "decline": `"permissions":{}`, "readonly": "-32601", "unknown": "-32601"}
		if err != nil || !strings.Contains(out.String(), expected[op]) || strings.Contains(out.String(), "session") {
			t.Fatal(op, out.String())
		}
	}
}

// TestLocalInputTurn 仅在显式开启时用虚构选项验证临时只读线程，不读取真实项目。
func TestLocalInputTurn(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_INPUT") != "1" || os.Getenv("CODEX_HOME") == "" {
		t.Skip("仅手动运行真实交互测试")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(withInstances(t.Context(), os.Getenv("CODEX_HOME"), ""), 90*time.Second)
	defer cancel()
	q := agentRequest{ID: 1, Lead: "Codex", Helper: "Claude Code", Model: "gpt-6.3-astra", Effort: "medium", FastTier: "priority"}
	ch := make(chan string, 1)
	asked := false
	body, err := agentTransport(ctx, agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
		return codexTurn(ctx, r, w, q, dir, "Synthetic input protocol test. Do not inspect files, memory or environment. Use only request_user_input once to ask which fictional hue to use, with options Blue and Gold. Then reply only with the selected hue.", ch, func(e agentEvent) {
			if e.Model != "" || e.Meter != nil || e.Approval != "" {
				t.Logf("收到事件 模型=%t 用量=%t 交互=%t", e.Model != "", e.Meter != nil, e.Approval != "")
			}
			if e.Approval == "" {
				return
			}
			if e.Interaction != nil && len(e.Interaction.Questions) == 1 {
				qs := e.Interaction.Questions
				for _, o := range qs[0].Options {
					if strings.HasPrefix(o.Label, "Blue") {
						v, _ := inputResult(qs, []string{o.Label})
						asked = true
						ch <- v
						return
					}
				}
			}
			ch <- "decline"
		})
	})
	if err != nil {
		t.Fatalf("临时线程失败，已提问=%t，错误类型=%s", asked, agentDiagnosis("", err.Error()))
	}
	if !asked || !strings.Contains(body, "Blue") {
		t.Fatalf("真实提问或回答不匹配，已提问=%t", asked)
	}
}

// TestInputStopAndSkip 验证跳过和取消不会残留问题或误发答案。
func TestInputStopAndSkip(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		s := &chatSession{ID: 1}
		ch := make(chan string, 1)
		store := chatStore{items: []*chatSession{s}, jobs: agentSessions{1: {cancel: cancel, decisions: ch}}}
		var out strings.Builder
		c := codexRPC{out: json.NewEncoder(&out)}
		f := codexFrame{Method: "item/tool/requestUserInput", ID: json.RawMessage("8"), Params: json.RawMessage(`{"questions":[{"id":"q","question":"test"}]}`)}
		err := c.interact(ctx, f, agentRequest{ID: 1}, true, codexApproval{}, ch, func(e agentEvent) {
			store.update(e)
			if e.Approval == "" {
				return
			}
			if stop {
				store.stop(s)
				store.update(e)
			} else {
				ch <- "decline"
			}
		})
		cancel()
		if stop {
			if err != context.Canceled || out.Len() != 0 || s.Interaction != nil || s.ApprovalID != "" || s.Status == "待确认" {
				t.Fatal("停止后仍有交互")
			}
		} else if err != nil || !strings.Contains(out.String(), `"answers":{}`) {
			t.Fatal("跳过失败", err)
		}
	}
}

// TestNonBlockingInput 确保可自动结束的问题不阻塞后续消息。
func TestNonBlockingInput(t *testing.T) {
	var out strings.Builder
	c := codexRPC{out: json.NewEncoder(&out)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	f := codexFrame{Method: "item/tool/requestUserInput", ID: json.RawMessage("9"), Params: json.RawMessage(`{"isBlocking":false,"questions":[{"id":"q","question":"test"}]}`)}
	err := c.interact(ctx, f, agentRequest{}, true, codexApproval{}, nil, func(e agentEvent) {
		if e.Approval != "" {
			t.Fatal("不应等待用户")
		}
	})
	if err != nil || !strings.Contains(out.String(), `"answers":{}`) {
		t.Fatal("非阻塞请求未完成", err)
	}
}

// TestLocalPlainTurn 用临时空目录验证非工具轮次可以完整结束。
func TestLocalPlainTurn(t *testing.T) {
	home := os.Getenv("CODEX_HOME")
	if os.Getenv("DEVDECK_TEST_INPUT") != "1" || !filepath.IsAbs(home) {
		t.Skip("仅手动运行真实会话测试")
	}
	ctx, cancel := context.WithTimeout(withInstances(t.Context(), home, ""), 70*time.Second)
	defer cancel()
	dir := t.TempDir()
	q := agentRequest{ID: 1, Lead: "Codex", Helper: "Claude Code", Model: "gpt-6.3-astra", Effort: "medium", FastTier: "priority"}
	body, err := agentTransport(ctx, agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
		return codexTurn(ctx, r, w, q, dir, "No tools, no file access. Reply with only the word BLUE.", nil, func(e agentEvent) {
			if e.Approval != "" {
				cancel()
			}
		})
	})
	if err != nil {
		t.Fatal(agentDiagnosis("", err.Error()))
	}
	if !strings.EqualFold(strings.TrimSpace(body), "BLUE") {
		t.Fatal("回答与测试预期不符")
	}
}

// TestTurnTerminalFrames 验证重试通知、终帧回复、异常请求和进度说明的边界。
func TestTurnTerminalFrames(t *testing.T) {
	const start = `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"t"},"sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"a"}}}
{"method":"error","params":{"threadId":"t","turnId":"old","willRetry":false,"error":{"message":"old"}}}
{"method":"error","params":{"threadId":"t","turnId":"a","willRetry":true,"error":{"message":"network"}}}
{"method":"item/tool/requestUserInput","id":77,"params":[]}
{"method":"item/completed","params":{"threadId":"t","turnId":"a","item":{"type":"agentMessage","phase":"commentary","text":"progress"}}}
`
	for _, tc := range []struct{ frame, want string }{
		{`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"a","status":"completed","items":[{"type":"agentMessage","phase":"final_answer","text":"done"}]}}}`, "done"},
		{`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"a","status":"completed"}}}`, ""},
		{`{"method":"error","params":{"threadId":"t","turnId":"a","willRetry":false,"error":{"message":"401 mock-secret"}}}`, ""},
	} {
		var out strings.Builder
		retrying := false
		body, err := codexTurn(t.Context(), strings.NewReader(start+tc.frame), &out, agentRequest{ID: 1}, t.TempDir(), "test", nil, func(e agentEvent) { retrying = retrying || strings.Contains(e.Activity, "重试") })
		if !retrying || !strings.Contains(out.String(), "-32601") || body != tc.want || (err == nil) != (tc.want != "") || err != nil && strings.Contains(err.Error(), "mock-secret") {
			t.Fatal(body, err, out.String())
		}
	}
}

// TestLocalHistoryRecovery 验证重启后手动解除失效线程，保留绑定和有效上下文。
func TestLocalHistoryRecovery(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 1, SendID: 42, Project: "p", Dir: dir, Lead: "Codex", Thread: "stale", Profile: "demo", Status: "待确认", Write: true, Messages: []chatMessage{{User: true, Context: true, Body: "good"}, {User: true, Context: true, Body: "unfinished"}}, Follows: []followEntry{{ID: 45, Prompt: "later"}}}
	store := &chatStore{file: filepath.Join(dir, "sessions"), items: []*chatSession{s}}
	cmd := chatCommand{ID: 1, SendID: 42, Action: "localHistory"}
	if store.handle(cmd, dirs) == nil {
		t.Fatal("运行时解除关联")
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	s = store.find(1)
	cmd.SendID--
	if store.handle(cmd, dirs) == nil || s.Thread == "" || s.Diagnosis == "" {
		t.Fatal("旧命令或恢复异常")
	}
	cmd.SendID++
	if err = store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if s.Thread != "" || s.Write || s.Profile != "demo" || !s.Follows[0].Paused || len(store.queue) > 0 {
		t.Fatal("恢复状态错误")
	}
	if err = store.save(); err != nil {
		t.Fatal(err)
	}
	store, err = loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.handle(chatCommand{ID: 1, SendID: 43, Action: "send", Request: agentRequest{Lead: "Codex", Project: "p", Prompt: "continue"}}, dirs); err != nil {
		t.Fatal(err)
	}
	q := store.queue[0]
	if q.Thread != "" || !strings.Contains(q.Prompt, "good") || strings.Contains(q.Prompt, "unfinished") {
		t.Fatal("错误的恢复上下文")
	}
}
