package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const acpInit = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{}},"promptCapabilities":{"image":true}}}}`
const acpNew = `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"session-A","configOptions":[{"id":"mode","currentValue":"default"}]}}`
const acpMessage = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"完成"}}}}`
const acpEnd = `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`
const acpAsk = `{"jsonrpc":"2.0","id":"req-1","method":"session/request_permission","params":{"sessionId":"session-A","toolCall":{"toolCallId":"edit-1","title":"修改示例","kind":"edit"},"options":[{"optionId":"never","kind":"reject_always"},{"optionId":"always","kind":"allow_always"},{"optionId":"now","kind":"allow_once"},{"optionId":"no","kind":"reject_once"}]}}`

// TestACPModelOptions 验证直接读取模型、旧版回退与选项不完整时的兼容路径。
func TestACPModelOptions(t *testing.T) {
	init := strings.Replace(acpInit, `"resume":{}`, `"options":{}`, 1)
	result := `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s1","configOptions":[{"id":"mode","currentValue":"default"},{"id":"model","currentValue":"sample","options":[{"value":"sample"}]}]}}`
	for _, tc := range []struct {
		frames string
		direct bool
	}{
		{init + "\n" + result, true},
		{acpInit + "\n" + result, false},
		{init + "\n" + acpNew + "\n" + strings.Replace(result, `"id":2`, `"id":3`, 1), false},
	} {
		var sent strings.Builder
		c, err := connectACP(t.Context(), strings.NewReader(tc.frames), &sent)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.modelCatalog(t.TempDir())
		if err != nil || got.DefaultModel != "sample" || strings.Contains(sent.String(), "session/new") == tc.direct {
			t.Fatalf("模型查询异常 %v %s", err, sent.String())
		}
	}
}

// runACPFrames 回放固定服务端事件，同时保留工作台写入的协议帧供断言。
func runACPFrames(t *testing.T, q agentRequest, frames ...string) (string, string, callStat, []agentEvent, error) {
	t.Helper()
	var stat callStat
	var sent strings.Builder
	var events []agentEvent
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	body, err := agyTurn(ctx, strings.NewReader(strings.Join(frames, "\n")), &sent, q, t.TempDir(), q.Prompt, &stat, nil, func(e agentEvent) {
		events = append(events, e)
	})
	return body, sent.String(), stat, events, err
}

// TestACPProtocol 验证配置顺序、图文输入、事件隔离和终态用量。
func TestACPProtocol(t *testing.T) {
	q := agentRequest{ID: 9, Lead: "Antigravity", Project: "p", Thread: "session-A", Prompt: "中文\n\"测试\"", Write: true, Permission: "auto",
		AgyModel: "gemini-new", AgyEffort: "xhigh", ImageURL: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII="}
	if err := q.validate(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	config := func(id int, model, level, mode string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"configOptions":[{"id":"model","currentValue":"%s","options":[{"group":"A","options":[{"value":"gemini-new"}]}]},{"id":"thought_level","currentValue":"%s","options":[{"value":"xhigh","name":"Extra"}]},{"id":"mode","currentValue":"%s","options":[{"value":"auto"}]}]}}`, id, model, level, mode)
	}
	body, sent, stat, events, err := runACPFrames(t, q,
		strings.Replace(acpInit, `"resume":{}`, `"resume":{},"close":{}`, 1),
		acpMessage, acpAsk, config(2, "first", "low", "default"), config(3, "gemini-new", "low", "default"),
		config(4, "gemini-new", "xhigh", "default"), config(5, "gemini-new", "xhigh", "auto"),
		strings.Replace(acpMessage, "session-A", "session-B", 1),
		strings.Replace(acpMessage, "agent_message_chunk", "user_message_chunk", 1),
		strings.Replace(acpMessage, "agent_message_chunk", "agent_thought_chunk", 1),
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"usage_update","used":888,"size":1024}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"plan","entries":[{"content":"测试","status":"in_progress"}]}}}`,
		acpMessage, strings.Replace(acpMessage, "完成", "。", 1),
		`{"jsonrpc":"2.0","id":6,"result":{"stopReason":"end_turn","usage":{"totalTokens":100,"inputTokens":80,"outputTokens":20,"thoughtTokens":8,"cachedReadTokens":15}}}`,
		`{"jsonrpc":"2.0","id":7,"result":{}}`)
	if err != nil || body != "完成。" || stat.nativeID != q.Thread || stat.Model != q.AgyModel || stat.ContextSize != 1024 || stat.ContextUsed != 888 ||
		stat.Tokens == nil || *stat.Tokens != (tokenCount{Input: 80, Output: 20, Total: 100, Thinking: 8, Cache: 15}) {
		t.Fatalf("ACP 回复异常：%q %+v %v", body, stat, err)
	}
	var deltas, methods []string
	var tasks []agentTask
	for _, e := range events {
		if e.ID != q.ID || e.Approval != "" {
			t.Fatal("历史事件混入当前轮次")
		}
		if e.Delta != "" {
			deltas = append(deltas, e.Delta)
		}
		if e.tasks != nil {
			tasks = e.tasks
		}
	}
	if strings.Join(deltas, "") != body || !slices.Equal(tasks, []agentTask{{"测试", "inProgress"}}) {
		t.Fatal("流式文字或清单异常", deltas, tasks)
	}
	for line := range strings.Lines(sent) {
		var f struct {
			JSONRPC, Method string
			Params          struct {
				SessionID, Cwd, ConfigID, Value string
				MCPServers                      []any
				Prompt                          []struct{ Type, Text, MimeType, Data string }
			}
		}
		if json.Unmarshal([]byte(line), &f) != nil || f.JSONRPC != "2.0" {
			t.Fatal("无效 JSON-RPC 帧")
		}
		p := f.Params
		methods = append(methods, f.Method+p.ConfigID+p.Value)
		switch f.Method {
		case "session/resume":
			if p.SessionID != q.Thread || !filepath.IsAbs(p.Cwd) || p.MCPServers == nil || len(p.MCPServers) != 0 {
				t.Fatal("恢复参数有误")
			}
		case "session/prompt":
			if p.SessionID != q.Thread || len(p.Prompt) != 2 || p.Prompt[0].Text != q.Prompt || p.Prompt[1].MimeType != "image/png" || "data:image/png;base64,"+p.Prompt[1].Data != q.ImageURL {
				t.Fatal("图文块未正确编码")
			}
		}
	}
	want := []string{"initialize", "session/resume", "", "session/set_config_optionmodelgemini-new", "session/set_config_optionthought_levelxhigh", "session/set_config_optionmodeauto", "session/prompt", "session/close"}
	if !slices.Equal(methods, want) || !strings.Contains(sent, `"outcome":"cancelled"`) {
		t.Fatal(methods)
	}
}

// TestACPSessionIsolation 只读协作者不继承主会话或写入授权，也不接收权限弹窗。
func TestACPSessionIsolation(t *testing.T) {
	q := agentRequest{ID: 9, Lead: "Codex", Helper: "Antigravity", Thread: "lead-1", Prompt: "测试"}
	body, sent, stat, events, err := runACPFrames(t, q, acpInit, acpNew, acpAsk,
		`{"jsonrpc":"2.0","id":9007199254740993,"method":"fs/write_text_file","params":{}}`, acpMessage, acpEnd)
	if err != nil || body != "完成" || stat.nativeID != "" || strings.Contains(sent, "lead-1") || !strings.Contains(sent, `"method":"session/new"`) ||
		!strings.Contains(sent, `"outcome":"cancelled"`) || !strings.Contains(sent, `"code":-32601`) || !strings.Contains(sent, `"id":9007199254740993`) {
		t.Fatal(err, sent, stat)
	}
	for _, e := range events {
		if e.steering != nil || e.Thread != "" || e.Approval != "" {
			t.Fatal("协作者越权")
		}
	}
	q.Lead, q.Helper, q.Thread = "Antigravity", "", "session-A"
	load := strings.Replace(acpInit, `"resume":{}`, `"list":{}`, 1)
	body, sent, stat, _, err = runACPFrames(t, q, load, acpMessage, acpNew, acpMessage, acpEnd)
	if err != nil || body != "完成" || stat.nativeID != q.Thread || !strings.Contains(sent, `"method":"session/load"`) || strings.Contains(sent, "session/new") {
		t.Fatal("历史重放有误", err, sent)
	}
}

// TestACPResumeRecovery 回放恢复故障，验证自动交接只发生在正文发送前。
func TestACPResumeRecovery(t *testing.T) {
	failure := `{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"Internal error"}}`
	fresh := strings.Replace(acpNew, `"id":2`, `"id":3`, 1)
	end := strings.Replace(acpEnd, `"id":3`, `"id":4`, 1)
	load := strings.Replace(acpInit, `"resume":{}`, `"list":{}`, 1)
	for _, tc := range []struct {
		name             string
		frames           []string
		creates, prompts int
		success          bool
	}{
		{"nativeChild", []string{acpInit, failure, fresh, acpMessage, end}, 0, 0, false},
		{"resume", []string{acpInit, failure, fresh, acpMessage, end}, 1, 1, true},
		{"load", []string{load, failure, fresh, acpMessage, end}, 1, 1, true},
		{"auth", []string{acpInit, strings.Replace(failure, "-32603", "-32000", 1)}, 0, 0, false},
		{"denied", []string{acpInit, strings.Replace(failure, `"code"`, `"data":{"details":"403 forbidden secret-value"},"code"`, 1)}, 0, 0, false},
		{"disconnect", []string{acpInit}, 0, 0, false},
		{"createFailed", []string{acpInit, failure, strings.Replace(failure, `"id":2`, `"id":3`, 1)}, 1, 0, false},
		{"sameID", []string{acpInit, failure, strings.Replace(fresh, "session-A", "old", 1)}, 1, 0, false},
		{"promptFailed", []string{acpInit, failure, fresh, strings.Replace(failure, `"id":2`, `"id":4`, 1)}, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent strings.Builder
			c, err := connectACP(t.Context(), strings.NewReader(strings.Join(tc.frames, "\n")), &sent)
			if err != nil {
				t.Fatal(err)
			}
			p := liveAgent{acp: c}
			h := &handoffHistory{Prior: 1, Messages: []string{"旧设计", "增量"}}
			q := agentRequest{ID: 1, Lead: "Antigravity", Thread: "old", history: h, requireOriginal: tc.name == "nativeChild"}
			stat := callStat{Agent: q.Lead, resumed: true}
			s := &chatSession{ID: q.ID, Lead: q.Lead, Thread: q.Thread}
			store := chatStore{items: []*chatSession{s}}
			body, err := p.exchange(t.Context(), q, t.TempDir(), "增量 当前请求", &stat, nil, store.update)
			wire := sent.String()
			if (err == nil) != tc.success || strings.Contains(fmt.Sprint(err), "secret-value") ||
				strings.Count(wire, `"method":"session/new"`) != tc.creates || strings.Count(wire, `"method":"session/prompt"`) != tc.prompts {
				t.Fatal(err, wire)
			}
			if tc.prompts > 0 && (!stat.recovered || stat.resumed || strings.Count(wire, "旧设计") != 1 || strings.Count(wire, "增量") != 1 || strings.Count(wire, "当前请求") != 1) {
				t.Fatal("交接内容重复或缺失", wire)
			}
			stat.Failed = err != nil
			if err == nil {
				store.update(agentEvent{ID: q.ID, Thread: stat.nativeID})
			}
			store.update(agentEvent{ID: q.ID, Stat: &stat})
			if tc.success {
				if body != "完成" || s.Thread != "session-A" || len(s.Messages) != 1 || s.Messages[0].Role != "switch" || s.Messages[0].Context {
					t.Fatal(body, s.Thread, s.Messages)
				}
			} else if s.Thread != "old" || len(s.Messages) != 0 {
				t.Fatal("失败不应替换原会话", s.Thread, s.Messages)
			}
		})
	}
}

// TestACPCatalog 验证分组模型、推理强度和模式来自当前服务端，不把变体当成独立模型。
func TestACPCatalog(t *testing.T) {
	var s acpSession
	if err := json.Unmarshal([]byte(`{
		"configOptions":[
			{"id":"model","currentValue":"a","options":[{"value":"a"},{"options":[{"value":"b"},{"value":"a"},{"value":"--bad"}]}]},
			{"id":"thought_level","currentValue":"extra","options":[{"value":"none"},{"value":"extra"}]},
			{"id":"mode","options":[{"value":"auto"}]}
		],
		"models":{"availableModels":[{"modelId":"b-low"},{"modelId":"b-high"},{"modelId":"a-medium"}]}
	}`), &s); err != nil {
		t.Fatal(err)
	}
	catalog, err := s.catalog(true)
	if err != nil || !catalog.Image || !catalog.Auto || !slices.Equal(catalog.Models, []string{"a", "b"}) ||
		catalog.DefaultModel != "a" || catalog.DefaultEffort != "xhigh" ||
		!slices.Equal(catalog.Efforts["a"], []string{"none", "xhigh"}) || !slices.Equal(catalog.Efforts[""], catalog.Efforts["a"]) ||
		!slices.Equal(catalog.Efforts["b"], []string{"low", "high"}) {
		t.Fatal(catalog, err)
	}
}

// TestACPUsageSnapshots 只记最新一次单轮快照，忽略其他会话，最终用量优先。
func TestACPUsageSnapshots(t *testing.T) {
	snapshot := func(session string, total int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"%s","update":{"sessionUpdate":"usage_update","used":888,"size":1024,"_meta":{"antigravity":{"turnUsage":{"totalTokens":%d}}}}}}`, session, total)
	}
	for _, total := range []int64{23, 34} {
		end := acpEnd
		if total == 34 {
			end = strings.Replace(end, `"end_turn"`, `"end_turn","usage":{"totalTokens":34}`, 1)
		}
		_, _, stat, _, err := runACPFrames(t, agentRequest{}, acpInit, acpNew, snapshot("session-A", 12),
			snapshot("session-A", 23), snapshot("session-B", 300), acpMessage, end)
		if err != nil || stat.Tokens == nil || stat.Tokens.Total != total || stat.ContextUsed != 888 {
			t.Fatal(stat, err)
		}
	}
}

// TestACPFailures 拒绝无效协议、错误会话和未经确认的配置，不重新发送已执行的请求。
func TestACPFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		q       agentRequest
		frames  []string
		prompts int
	}{
		{"invalid", agentRequest{}, []string{`not-json`}, 0},
		{"version", agentRequest{}, []string{strings.Replace(acpInit, `"protocolVersion":1`, `"protocolVersion":2`, 1)}, 0},
		{"wrongID", agentRequest{}, []string{acpInit, strings.Replace(acpNew, `"id":2`, `"id":20`, 1)}, 0},
		{"noResume", agentRequest{Thread: "session-A"}, []string{`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`}, 0},
		{"wrongSession", agentRequest{Thread: "session-B"}, []string{acpInit, acpNew}, 0},
		{"foreignDirectory", agentRequest{}, []string{acpInit, strings.Replace(acpNew, `"sessionId":`, `"cwd":"C:/another-project","sessionId":`, 1)}, 0},
		{"unsupportedImage", agentRequest{ImageURL: "data:image/png;base64,abc"}, []string{strings.Replace(acpInit, `"image":true`, `"image":false`, 1), acpNew}, 0},
		{"noSession", agentRequest{}, []string{acpInit, `{"jsonrpc":"2.0","id":2,"result":{}}`}, 0},
		{"badModel", agentRequest{AgyModel: "unknown"}, []string{acpInit, acpNew}, 0},
		{"badMode", agentRequest{Write: true, Permission: "auto"}, []string{acpInit, acpNew}, 0},
		{"unknownLevel", agentRequest{AgyEffort: "max"}, []string{acpInit, acpNew}, 0},
		{"auth", agentRequest{}, []string{acpInit, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"secret-value"}}`}, 0},
		{"cannotRestore", agentRequest{Thread: "session-A"}, []string{acpInit, `{"jsonrpc":"2.0","id":2,"error":{"code":-32002,"message":"secret-value"}}`}, 0},
		{"empty", agentRequest{}, []string{acpInit, acpNew, acpEnd}, 1},
		{"disconnect", agentRequest{}, []string{acpInit, acpNew, acpMessage}, 1},
		{"failed", agentRequest{}, []string{acpInit, acpNew, acpMessage, `{"jsonrpc":"2.0","id":3,"error":{"code":-32603,"message":"secret-value"}}`}, 1},
		{"escalation", agentRequest{}, []string{acpInit, acpNew, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"current_mode_update","currentModeId":"auto"}}}`, acpMessage, acpEnd}, 1},
		{"tooLong", agentRequest{}, []string{acpInit, acpNew, strings.Replace(acpMessage, "完成", strings.Repeat("x", maxLogBytes+1), 1), acpEnd}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.q.Lead = "Antigravity"
			body, sent, stat, _, err := runACPFrames(t, tc.q, tc.frames...)
			if err == nil || strings.Contains(err.Error(), "secret-value") || body != "" || stat.nativeID != "" || strings.Count(sent, `"method":"session/prompt"`) != tc.prompts {
				t.Fatal(err, stat, sent)
			}
			if tc.q.Thread != "" && strings.Contains(sent, "session/new") {
				t.Fatal("恢复失败后意外新建会话")
			}
		})
	}
	for _, reason := range []string{"cancelled", "max_tokens", "max_turn_requests", "refusal", "unknown"} {
		_, _, _, _, err := runACPFrames(t, agentRequest{}, acpInit, acpNew, acpMessage, strings.Replace(acpEnd, "end_turn", reason, 1))
		if err == nil {
			t.Errorf("错误接受了停止原因 %s", reason)
		}
	}
}

type acpExchange struct {
	send     func(string)
	read     func(...string)
	cancel   context.CancelFunc
	steer    chan steerInput
	decision chan string
	events   chan agentEvent
	done     chan error
}

// startACPExchange 用双向管道模拟真实交互，服务端等待客户端回复再发送下一帧。
func startACPExchange(t *testing.T) *acpExchange {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r, server := io.Pipe()
	client, w := io.Pipe()
	stop := func() {
		cancel()
		server.Close()
		client.Close()
	}
	timer := time.AfterFunc(5*time.Second, stop)
	t.Cleanup(func() { timer.Stop(); stop() })
	x := &acpExchange{cancel: cancel, steer: make(chan steerInput, 1), decision: make(chan string, 1), events: make(chan agentEvent, 32), done: make(chan error, 1)}
	x.send = func(line string) {
		t.Helper()
		if _, err := fmt.Fprintln(server, line); err != nil {
			t.Fatal(err)
		}
	}
	scan := bufio.NewScanner(client)
	x.read = func(contains ...string) {
		t.Helper()
		if !scan.Scan() {
			t.Fatal("未收到预期 ACP 帧", contains, scan.Err())
		}
		for _, s := range contains {
			if !strings.Contains(scan.Text(), s) {
				t.Fatal("错误回执", s, scan.Text())
			}
		}
	}
	q := agentRequest{ID: 1, Lead: "Antigravity", Project: "p", Write: true, Review: true, steer: x.steer}
	dir := t.TempDir()
	go func() {
		defer w.Close()
		defer r.Close()
		body, err := agyTurn(ctx, r, w, q, dir, "开始", &callStat{}, x.decision, func(e agentEvent) { x.events <- e })
		if err == nil && body != "完成" {
			err = fmt.Errorf("错误回复 %q", body)
		}
		x.done <- err
		close(x.events)
	}()
	x.read(`"method":"initialize"`)
	x.send(acpInit)
	x.read(`"method":"session/new"`)
	x.send(acpNew)
	x.read(`"method":"session/prompt"`, `"id":3`)
	return x
}

// TestACPTextPause 服务端暂停发帧时，已收到的文字也应在结束回执前完整显示。
func TestACPTextPause(t *testing.T) {
	x := startACPExchange(t)
	for _, part := range []string{"完", "成"} {
		x.send(strings.Replace(acpMessage, "完成", part, 1))
	}
	timeout := time.After(2 * time.Second)
	var text string
	for text != "完成" {
		select {
		case e, ok := <-x.events:
			if !ok {
				t.Fatal("提前结束", text)
			}
			text += e.Delta
		case <-timeout:
			t.Fatal("分片停顿时未刷新", text)
		}
	}
	x.send(acpEnd)
	if err := <-x.done; err != nil {
		t.Fatal(err)
	}
	for e := range x.events {
		if e.Delta != "" {
			t.Fatal("重复推送", e.Delta)
		}
	}
}

// TestACPPermissionAndSteer 连续审批不串用，追加消息只有收到协议回执后才进入历史。
func TestACPPermissionAndSteer(t *testing.T) {
	x := startACPExchange(t)
	x.send(strings.Replace(acpAsk, "session-A", "session-foreign", 1))
	x.read(`"outcome":"cancelled"`)
	x.send(strings.Replace(acpAsk, "allow_once", "allow_always", 1))
	x.read(`"outcome":"cancelled"`)
	x.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"tool_call","toolCallId":"edit-1","kind":"edit","status":"pending","title":"修改示例","content":[{"type":"diff","path":"a.go","oldText":"head\nold\nend\n","newText":"head\nnew\napi_key=hidden-value\nend\n"},{"type":"diff","path":".env","newText":"secret"}]}}}`)
	x.send(acpAsk)
	x.send(strings.Replace(acpAsk, "req-1", "req-2", 1))
	x.decision <- "accept"
	x.read(`"id":"req-1"`, `"optionId":"now"`)
	x.decision <- "decline"
	x.read(`"id":"req-2"`, `"optionId":"no"`)
	x.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-A","update":{"sessionUpdate":"tool_call_update","toolCallId":"edit-1","status":"completed"}}}`)
	x.steer <- steerInput{id: 99, text: "继续", block: "附件"}
	x.read(`"method":"session/prompt"`, `"id":4`, `"sessionId":"session-A"`, `"text":"附件继续"`)
	x.send(`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}`)
	x.send(acpMessage)
	x.send(acpEnd)
	if err := <-x.done; err != nil {
		t.Fatal(err)
	}
	var approvals, confirmed int
	var edited bool
	for e := range x.events {
		if e.Approval != "" {
			approvals++
			p := e.Interaction.FileChange
			if p == nil || p.Total != 2 || len(p.Files) != 1 || p.Files[0].Path != "a.go" || p.Files[0].Added != 2 || p.Files[0].Deleted != 1 ||
				strings.Contains(p.Files[0].Patch, "hidden-value") || !strings.Contains(p.Files[0].Patch, "+new") {
				t.Fatal("审批差异不完整或泄露凭据", p)
			}
		}
		if e.steering != nil && e.steering.id == 99 && e.steering.problem == "" {
			confirmed++
		}
		if a := e.ActivityItem; a != nil && a.Kind == "edit" && a.Status == "done" && len(a.Files) == 1 {
			edited = true
		}
	}
	if approvals != 2 || confirmed != 1 || !edited {
		t.Fatal(approvals, confirmed, edited)
	}
}

// TestACPSteerHandoff 官方 CLI 先结束原请求，最后一个引导编号才携带终态。
func TestACPSteerHandoff(t *testing.T) {
	x := startACPExchange(t)
	for i := 3; i <= 4; i++ {
		x.steer <- steerInput{id: int64(i), text: "继续"}
		x.read(fmt.Sprintf(`"id":%d`, i+1))
		x.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"stopReason":"end_turn"}}`, i))
	}
	x.send(acpMessage)
	x.send(`{"jsonrpc":"2.0","id":5,"result":{"stopReason":"end_turn"}}`)
	if err := <-x.done; err != nil {
		t.Fatal(err)
	}
	var confirmed []int64
	for e := range x.events {
		if r := e.steering; r != nil && r.id != 0 && r.problem == "" {
			confirmed = append(confirmed, r.id)
		}
	}
	if !slices.Equal(confirmed, []int64{3, 4}) {
		t.Fatal("引导回执错序", confirmed)
	}
}

// TestACPDuplicateApproval 拒绝将同一个待审批编号重复绑定到不同工具。
func TestACPDuplicateApproval(t *testing.T) {
	x := startACPExchange(t)
	x.send(acpAsk)
	x.send(strings.Replace(acpAsk, "edit-1", "edit-2", 1))
	x.read(`"id":"req-1"`, `"outcome":"cancelled"`)
	x.read(`"method":"session/cancel"`)
	if err := <-x.done; err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatal(err)
	}
}

// TestACPCancel 验证取消同时释放待批请求，发送会话取消通知，且不确认失败的引导。
func TestACPCancel(t *testing.T) {
	x := startACPExchange(t)
	x.steer <- steerInput{id: 55, text: "补充"}
	x.read(`"id":4`)
	x.send(`{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"secret-value"}}`)
	x.send(acpAsk)
	failed := false
	for e := range x.events {
		if e.steering != nil && e.steering.id == 55 && e.steering.problem != "" && !strings.Contains(e.steering.problem, "secret-value") {
			failed = true
		}
		if e.Approval != "" {
			break
		}
	}
	x.cancel()
	x.read(`"id":"req-1"`, `"outcome":"cancelled"`)
	x.read(`"method":"session/cancel"`, `"sessionId":"session-A"`)
	if err := <-x.done; !errors.Is(err, context.Canceled) || !failed {
		t.Fatal(err, failed)
	}
}

// TestACPPolicy 不修改用户配置，不把永久放行复制到只读或审核调用中。
func TestACPPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "settings.json")
	original := "\ufeff" + `{"modelProvider":"gemini","gcp":{"project":"sample","location":"us"},"customModelsConfig":{"customModels":[{"modelName":"gemini-api://example.com/models/sample","label":"示例"}]},"toolPermission":"always-proceed","allowNonWorkspaceAccess":true,"permissions":{"deny":["read_file(private)"],"allow":["write_file(*)"]},"private":"secret-value"}`
	if err := os.WriteFile(file, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	for _, review := range []bool{false, true} {
		args, cleanup, err := agyRestrictedArgs(agentArgs("Antigravity"), review)
		if err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(base, args[len(args)-1])
		raw, err := os.ReadFile(filepath.Join(tmp, "settings.json"))
		cleanup()
		var policy agyPolicy
		if err != nil || json.Unmarshal(raw, &policy) != nil || policy.AllowNonWorkspaceAccess || policy.ToolPermission != "request-review" ||
			policy.ModelProvider != "gemini" || policy.GCP == nil || policy.GCP.Project != "sample" || policy.CustomModelsConfig == nil || len(policy.CustomModelsConfig.CustomModels) != 1 ||
			!slices.Contains(policy.Permissions.Deny, "read_file(private)") || strings.Contains(string(raw), "secret-value") || strings.Contains(string(raw), `"allow":`) {
			t.Fatal("权限隔离错误", err)
		}
		for _, rule := range []string{"command(*)", "write_file(*)", "mcp(*)"} {
			if slices.Contains(policy.Permissions.Deny, rule) == review || slices.Contains(policy.Permissions.Ask, rule) != review {
				t.Fatal("权限规则错误", rule, review)
			}
		}
		if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("临时配置未清理")
		}
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != original {
		t.Fatal("全局配置被修改")
	}
}

// TestACPReviewQueue 验证审核权限只对显式授权的主角色有效，队列逐项恢复。
func TestACPReviewQueue(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{Project: "p", Lead: "Antigravity", Review: true, Prompt: "检查"}
	st := chatStore{jobs: agentSessions{}}
	dirs := map[string]string{"p": dir}
	if err := st.handle(chatCommand{ID: 7, Action: "send", SendID: 1, Request: q}, dirs); err != nil {
		t.Fatal(err)
	}
	if len(st.queue) != 1 || !st.queue[0].Review || !st.queue[0].Write || st.queue[0].Permission != "" {
		t.Fatal("没有绑定审核权限")
	}
	if err := st.handle(chatCommand{ID: 7, Action: "enqueueFollow", SendID: 1, FollowID: 2, Request: q, NextPermission: "review"}, dirs); err != nil {
		t.Fatal(err)
	}
	s := st.find(7)
	st.queue = nil
	s.Status = "已完成"
	if err := st.sendFollow(s); err != nil || len(st.queue) != 1 || !st.queue[0].Review || !st.queue[0].Write {
		t.Fatal("审核任务未恢复", err)
	}
}
