package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// acpUpdateFrame 构造当前会话的协议帧，便于按真实 CLI 的分片顺序回放。
func acpUpdateFrame(update string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":` + update + `}}`
}

// TestACPExecutorFailure 核对执行器异常、正常技术讨论与分片脱敏。
func TestACPExecutorFailure(t *testing.T) {
	q := agentRequest{ID: 1, Lead: "Antigravity", Prompt: "test"}
	for _, code := range []string{"401", "403", "429", "500"} {
		head := strings.Replace(acpMessage, "完成", "\\n⚠ agent executor er", 1)
		tail := strings.Replace(acpMessage, "完成", "ror: generating and executing: Error "+code+", Message: secret-value\\n", 1)
		body, _, stat, events, err := runACPFrames(t, q, acpInit, acpNew, head, tail, acpEnd)
		if err == nil || body != "" || !strings.Contains(err.Error(), code) || strings.Contains(err.Error(), "secret-value") || stat.nativeID != "" {
			t.Fatalf("异常回执未被拦截：%v", err)
		}
		for _, e := range events {
			if e.Delta != "" {
				t.Fatal("原始异常进入流式回复")
			}
		}
		if _, _, _, _, err := runACPFrames(t, q, acpInit, acpNew, acpMessage, head, tail, acpEnd); err == nil || !strings.Contains(err.Error(), code) {
			t.Fatal("已开始输出后漏判分片错误")
		}
	}
	body, _, _, _, err := runACPFrames(t, q, acpInit, acpNew, strings.Replace(acpMessage, "完成", "说明 HTTP 401：⚠ agent executor error: 403", 1), acpEnd)
	if err != nil || body == "" {
		t.Fatal("误判正常技术讨论", err)
	}
}

// TestACPRunCommand 核对按工具编号拼接退出码、同命令复测与清单变更。
func TestACPRunCommand(t *testing.T) {
	q := agentRequest{ID: 1, Lead: "Antigravity", Prompt: "test"}
	start := acpUpdateFrame(`{"sessionUpdate":"tool_call","toolCallId":"a","name":"run_command","kind":"execute","status":"in_progress","rawInput":{"CommandLine":"node --test a.cjs"}}`)
	end := acpUpdateFrame(`{"sessionUpdate":"tool_call_update","toolCallId":"a","status":"completed","rawOutput":{"exit_code":1,"output":"test failure"}}`)
	steps := acpUpdateFrame(`{"sessionUpdate":"tool_call","name":"update_steps","toolCallId":"b","args":{"steps":[{"title":"开始","status":"done"},{"title":"检查","status":"in_progress"},{"title":"忽略","status":"skipped"},{"title":"异常","status":"failed"}]}}`)
	done := acpUpdateFrame(`{"sessionUpdate":"tool_call_update","toolCallId":"b","status":"completed"}`)
	for _, retry := range []bool{true, false} {
		frames := []string{acpInit, acpNew, strings.Replace(acpMessage, "完成", "先测试", 1), steps, done, start, end}
		if retry {
			frames = append(frames, start, strings.Replace(end, `"exit_code":1`, `"exit_code":0`, 1))
		}
		body, _, _, events, err := runACPFrames(t, q, append(frames, acpMessage, acpEnd)...)
		if err != nil || body != "完成" {
			t.Fatal(body, err)
		}
		s := &chatSession{ID: 1, Lead: q.Lead, Status: "进行中"}
		store := chatStore{items: []*chatSession{s}}
		for _, e := range events {
			store.update(e)
		}
		if s.testsFailed() == retry || s.testsPassed != retry || s.Verification == nil || s.Verification.Command != "node --test a.cjs" || s.Verification.ExitCode == nil {
			t.Fatal("测试结果不正确", s.Verification)
		}
		if !retry && (s.Activities[2].Status != "failed" || !strings.Contains(s.Activities[2].Detail, "退出码 1")) {
			t.Fatal("工具失败未展示")
		}
		if len(s.Tasks) != 4 || s.Tasks[0].Status != "completed" || s.Tasks[1].Status != "inProgress" || s.Tasks[2].Status != "skipped" || s.Tasks[3].Status != "failed" {
			t.Fatal(s.Tasks)
		}
		if s.Activities[0].Kind != "commentary" || s.Activities[0].Detail != "先测试" || s.Partial != "完成" {
			t.Fatal("正文混入说明")
		}
	}
}

// TestACPQuestionRoundTrip 提问工具返回 end_turn 后仍应等待，回答与排队消息不能串用。
func TestACPQuestionRoundTrip(t *testing.T) {
	x := startACPExchange(t)
	x.send(acpUpdateFrame(`{"sessionUpdate":"tool_call","toolCallId":"ask","name":"ask_question","kind":"other","status":"in_progress","rawInput":{"questions":[{"question":"颜色","options":["红","蓝"]},{"question":"语言","options":["Go","JS"],"is_multi_select":true}]}}`))
	x.send(acpUpdateFrame(`{"sessionUpdate":"tool_call_update","toolCallId":"ask","status":"pending"}`))
	x.send(strings.Replace(acpMessage, "完成", "不进入正文", 1))
	x.send(acpEnd)
	for e := range x.events {
		if e.Delta != "" {
			t.Fatal("问题副本混入正文")
		}
		if e.Approval == "" {
			continue
		}
		if e.Interaction == nil || len(e.Interaction.Questions) != 2 || !e.Interaction.Questions[1].Multi {
			t.Fatal("缺失提问卡片")
		}
		answer, err := inputResult(e.Interaction.Questions, []string{"红", "Go、JS"})
		if err != nil {
			t.Fatal(err)
		}
		x.decision <- answer
		break
	}
	x.read(`"session/prompt"`, `"id":4`, "第 1 题：红", "第 2 题：Go、JS")
	x.send(acpMessage)
	x.send(strings.Replace(acpEnd, `"id":3`, `"id":4`, 1))
	if err := <-x.done; err != nil {
		t.Fatal(err)
	}
}

// TestACPCompactCapability 仅当前会话实际声明 compact 后才可发送原生命令。
func TestACPCompactCapability(t *testing.T) {
	frames := make(chan acpFrame, 2)
	c := acpClient{ctx: t.Context(), frames: frames}
	c.observeCommands(json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact"}]}}`))
	frames <- acpFrame{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}`)}
	if c.requireCompact("s") == nil {
		t.Fatal("其他会话声明的压缩能力被复用")
	}
	c.observeCommands(json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact"}]}}`))
	if err := c.requireCompact("s"); err != nil {
		t.Fatal(err)
	}
}

// TestACPMalformedQuestion 无法校验的提问不允许按普通回复自动发出下一条。
func TestACPMalformedQuestion(t *testing.T) {
	for _, raw := range []string{`{}`, `{"questions":[{"question":"x","is_secret":true}]}`, `{"questions":[{"question":""}]}`} {
		frame := acpUpdateFrame(fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"ask","name":"ask_question","status":"pending","rawInput":%s}`, raw))
		if _, _, _, _, err := runACPFrames(t, agentRequest{Lead: "Antigravity"}, acpInit, acpNew, frame, acpMessage, acpEnd); err == nil {
			t.Fatal("问题未拦截")
		}
	}
}

// TestACPLegacySelection 旧版模型后缀只在当前目录可验证时拆分，原生线程保持不变。
func TestACPLegacySelection(t *testing.T) {
	const model = "gemini-4-neon"
	const old = model + "-high"
	options := `[{"id":"mode","currentValue":"default"},{"id":"model","currentValue":"gemini-4-neon","options":[{"value":"gemini-4-neon"}]},{"id":"thought_level","currentValue":"high","options":[{"value":"high"},{"value":"low"}]}]`
	frame := `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"session-A","configOptions":` + options + `}}`
	q := agentRequest{Lead: "Antigravity", Thread: "session-A", AgyModel: old}
	body, sent, stat, _, err := runACPFrames(t, q, acpInit, frame, acpMessage, acpEnd)
	if err != nil || body != "完成" || stat.Model != model || stat.nativeID != q.Thread || strings.Contains(sent, "session/new") {
		t.Fatal("旧模型未正确续接", err)
	}
	catalog := &agyCatalog{Models: []string{model, "custom", "custom-low"}, Efforts: map[string][]string{model: {"low", "high"}, "custom": {"low"}}}
	if m, e := catalog.selection("custom-low", ""); m != "custom-low" || e != "" {
		t.Fatal("误拆独立模型")
	}
	if m, e := catalog.selection(old, "low"); m != model || e != "low" {
		t.Fatal("丢失强度覆盖")
	}
	stars := catalog.favorites([]string{"Antigravity|" + old, "Antigravity|" + model, "Codex|" + old})
	if len(stars) != 2 || stars[0] != "Antigravity|"+model || stars[1] != "Codex|"+old {
		t.Fatal(stars)
	}
}

// TestACPVerifiedChanges 只允许连续且匹配整轮快照的原生编辑，预览、失败和外部修改都不能撤销。
func TestACPVerifiedChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	for _, mode := range []string{"valid", "manual", "failed", "pending", "gap", "external"} {
		t.Run(mode, func(t *testing.T) {
			verify, report := changeReports(dir)
			var edits []sharedEdit
			turn := &acpTurn{dir: dir, q: agentRequest{Write: true, Lead: "Antigravity", report: report}, emit: func(e agentEvent) {
				edits = append(edits, e.edited...)
			}, tools: map[string]*acpTool{}}
			update := func(status, old, after string) {
				p := "/" + filepath.ToSlash(path)
				if mode == "external" {
					p = "../a.txt"
				}
				data, _ := json.Marshal(rpcFields{"kind": "edit", "name": "write_file", "toolCallId": "x", "status": status,
					"rawInput": rpcFields{"Path": path, "Content": after},
					"content":  []rpcFields{{"type": "diff", "path": p, "oldText": old, "newText": after + "\n"}}})
				var v acpToolCall
				if err := json.Unmarshal(data, &v); err != nil {
					t.Fatal(err)
				}
				if err := turn.toolUpdate(v); err != nil {
					t.Fatal(err)
				}
			}
			update("completed", "before\n", "middle")
			status, old := "completed", "middle"
			if mode == "gap" {
				old = "manual"
			}
			if mode == "failed" || mode == "pending" {
				status = mode
			}
			update(status, old, "after")
			// 并发覆盖检测只接收项目内已执行的行级变更。
			want := 2
			if mode == "external" {
				want = 0
			} else if status != "completed" {
				want = 1
			}
			if len(edits) != want || want > 0 && (edits[0].path != "a.txt" || len(edits[0].added) != 1) {
				t.Fatalf("并发编辑记录不符，期望 %d 条，实际 %v", want, edits)
			}
			p := &filePair{before: fileImage{data: []byte("before\n"), present: true}, after: fileImage{data: []byte("after"), present: true}}
			if mode == "manual" {
				p.after.data = []byte("after\n")
			}
			if verify("a.txt", p) != (mode == "valid") {
				t.Fatal("核验结果错误")
			}
		})
	}
}

// TestCodexConsecutiveChanges 多次修改同一文件时逐次匹配，验证行尾标记与夹杂的手动修改。
func TestCodexConsecutiveChanges(t *testing.T) {
	verify, report := changeReports(t.TempDir())
	for _, diff := range []string{"@@ -1 +1 @@\n-before\n+middle\n", "@@ -1 +1 @@\n-middle\n+after\n\\ No newline at end of file\n"} {
		c := reportedChange{Path: "a.txt", Diff: diff}
		c.Kind.Type = "update"
		report([]reportedChange{c})
	}
	p := &filePair{before: fileImage{data: []byte("before\n"), present: true}, after: fileImage{data: []byte("after"), present: true}}
	if !verify("a.txt", p) {
		t.Fatal("连续补丁未通过")
	}
	p.after.data = append(p.after.data, '\n')
	if verify("a.txt", p) {
		t.Fatal("未识别额外换行")
	}
}

// TestSignedInACPQuestion 仅显式启用时使用本机登录进行临时只读问答，不打印账号、原始诊断或响应。
func TestSignedInACPQuestion(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_SIGNED_AGY") != "1" {
		t.Skip("需显式启用已登录的 Antigravity 测试")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	q := agentRequest{ID: 1, Lead: "Antigravity", Project: "fixture"}
	args, cleanup, err := agyRestrictedArgs(agentArgs(q.Lead), false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	decisions := make(chan string, 1)
	var stat callStat
	asked := false
	prompt := "Synthetic UI test. Do not access files, memory, network, or the environment. Use only ask_question once to ask me which imaginary color, offering Blue and Gold. After I answer, reply only with the chosen color."
	body, err := agyTransport(ctx, append(args, "--disable-telemetry", "--include-default-customizations=false"), dir, func(r, w *os.File) (string, error) {
		return agyTurn(ctx, r, w, q, dir, prompt, &stat, decisions, func(e agentEvent) {
			if e.Approval == "" {
				return
			}
			if !asked && e.Interaction != nil && len(e.Interaction.Questions) == 1 {
				reply, err := inputResult(e.Interaction.Questions, []string{"Blue"})
				if err == nil {
					asked = true
					decisions <- reply
					return
				}
			}
			cancel()
		})
	})
	if err != nil {
		t.Fatalf("临时问答失败（已提问 %t）：%s", asked, agentDiagnosis("", err.Error()))
	}
	if !asked || stat.nativeID == "" || !strings.Contains(strings.ToLower(body), "blue") {
		t.Fatalf("未完成原生交互，提问=%t，原生线程=%t", asked, stat.nativeID != "")
	}
	data, _ := json.Marshal(stat.Tokens)
	t.Logf("已登录的 ACP 问答成功，模型 %s，计数 %s", stat.Model, data)
}
