package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// TestLiveSteer 用双向管道检查引导绑定当前轮次且不吞掉通知。
func TestLiveSteer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	var output strings.Builder
	c := codexRPC{bufio.NewScanner(r), json.NewEncoder(&output)}
	q := agentRequest{ID: 1, steer: make(chan steerInput)}
	var ack steerResult
	read := c.steerReader(ctx, q, "thread", "turn", func(e agentEvent) { ack = *e.steering })
	go func() {
		// 等待请求被取走，再模拟交错的通知和回执。
		select {
		case q.steer <- steerInput{id: 7, text: "先检查", images: []string{"data:image/png;base64,abc"}}:
		case <-ctx.Done():
			return
		}
		io.WriteString(w, `{"id":"steer-7","result":{"turnId":"turn"}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"turn"}}}
`)
	}()
	f, err := read()
	if err != nil || f.Method != "turn/completed" || ack.id != 7 || !strings.Contains(output.String(), `"type":"image"`) || ack.problem != "" || !strings.Contains(output.String(), `"expectedTurnId":"turn"`) || !strings.Contains(output.String(), `"method":"turn/steer"`) {
		t.Fatalf("%v %+v %s", err, ack, output.String())
	}
}

// TestShareWrite 同目录无需确认，仍遵守并发上限和撤销保护。
func TestShareWrite(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	a := &chatSession{ID: 1, Project: "p", Dir: dir, Write: true}
	b := &chatSession{ID: 2, Project: "p", Dir: dir, Write: true, SendID: 9, Status: "等待中"}
	store := chatStore{items: []*chatSession{a, b}, jobs: agentSessions{1: {dir: dir}}, queue: []agentRequest{{ID: 2, Project: "p", Write: true}}}
	start := func(q agentRequest, dir string) error { store.jobs[q.ID] = &agentJob{dir: dir}; return nil }
	if !store.writeConflict(dir) {
		t.Fatal("写入期间不应允许撤销")
	}
	store.limit = 1
	if store.schedule(dirs, start) {
		t.Fatal("突破并发限制")
	}
	store.limit = 2
	if !store.schedule(dirs, start) || store.jobs[1] == nil || store.jobs[2] == nil {
		t.Fatal("共享写入未启动")
	}
	store.update(agentEvent{ID: 1, edited: []string{"file.go", ".env"}})
	store.update(agentEvent{ID: 2, edited: []string{"other.go", ".env"}})
	if a.SharedFile != "" || b.SharedFile != "" {
		t.Fatal("不同文件或敏感路径触发误报")
	}
	store.update(agentEvent{ID: 2, edited: []string{"FILE.go"}})
	if a.SharedFile != "FILE.go" || b.SharedFile != a.SharedFile {
		t.Fatal("双方未收到同文件提示")
	}
}

// TestNativePlan 检查各提供方的计划模式仍保留原有工具限制。
func TestNativePlan(t *testing.T) {
	for name, want := range map[string]string{"Claude Code": "--permission-mode plan --tools Read,Grep,Glob", "Antigravity": "acp --sandbox"} {
		q := agentRequest{Lead: name, Plan: true}
		args, err := sessionArgs(name, q)
		if err != nil || !strings.Contains(strings.Join(args, " "), want) || name == "Antigravity" && agyMode(q) != "plan" {
			t.Fatal(name, err, args)
		}
	}
}
