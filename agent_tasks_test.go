package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestLiveTasksCodex 验证不注入清单提示词时仍能更新和保存原生计划。
func TestLiveTasksCodex(t *testing.T) {
	const frames = `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"a"},"sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"t"}}}
{"method":"turn/plan/updated","params":{"threadId":"a","turnId":"t","plan":[{"step":"分析","status":"inProgress"}]}}
{"method":"turn/plan/updated","params":{"threadId":"a","turnId":"t","plan":[{"step":"分析","status":"completed"},{"step":"测试","status":"inProgress"}]}}
{"method":"turn/plan/updated","params":{"threadId":"a","turnId":"other","plan":[]}}
{"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed","items":[{"type":"agentMessage","text":"答复"}]}}}
`
	dir := t.TempDir()
	s := &chatSession{ID: 1, Lead: "Codex", Project: "p", Dir: dir, Status: "进行中", steering: 3, SharedFile: "a.go"}
	store := chatStore{items: []*chatSession{s}, file: filepath.Join(dir, "agent-sessions.json")}
	var out strings.Builder
	_, err := codexTurn(t.Context(), strings.NewReader(frames), &out, agentRequest{ID: 1, Lead: "Codex"}, dir, "请求", nil, store.update)
	if strings.Contains(out.String(), "update_plan") || strings.Contains(out.String(), "原生任务清单工具") {
		t.Fatal("不应额外要求模型使用任务清单")
	}
	if err != nil || len(s.Tasks) != 2 || s.Tasks[0].Status != "completed" {
		t.Fatal(err, s.Tasks)
	}
	store.update(agentEvent{ID: 1, steering: &steerResult{steerInput: steerInput{id: 3, text: "补充"}}})
	emitTasks(1, "Claude Code", nil, store.update)
	store.update(agentEvent{ID: 1, Stage: "已停止", Done: true})
	if len(s.Tasks) != 0 || s.SharedFile != "a.go" || s.SteerID != 3 {
		t.Fatal("任务结束时会话状态异常")
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	s.Messages, s.lazy = nil, true
	if err := store.ensureBody(s); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 2 || s.Messages[0].Body != "补充" || len(s.Messages[1].Tasks) != 2 || s.Messages[1].Tasks[1].Status != "inProgress" {
		t.Fatal(s.Messages)
	}
}

// TestLiveTasksClaude 验证任务回执、子任务隔离、快照独立与最终用量。
func TestLiveTasksClaude(t *testing.T) {
	const frames = `{"type":"user","tool_use_result":{"task":{"id":"1","subject":"检查"}}}
{"type":"user","tool_use_result":{"success":true,"taskId":"1","statusChange":{"to":"in_progress"}}}
{"type":"user","parent_tool_use_id":"child","tool_use_result":{"newTodos":[]}}
{"type":"user","tool_use_result":{"newTodos":[{"content":"token=private","status":"completed"}]}}
{"type":"result","result":"完成","usage":{"input_tokens":3},"session_id":"s"}
`
	var stat callStat
	var updates [][]agentTask
	body, err := claudeTaskStream(strings.NewReader(frames), agentRequest{}, &stat, func(e agentEvent) { updates = append(updates, e.tasks) })
	if err != nil || body != "完成" || stat.nativeID != "s" || stat.Tokens == nil || len(updates) != 3 || updates[0][0].Status != "pending" || updates[1][0].Status != "inProgress" || updates[2][0].Step != "token=[已脱敏]" {
		t.Fatal(err, body, updates)
	}
}
