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
	c := codexRPC{scan: bufio.NewScanner(r), out: json.NewEncoder(&output)}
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
	// 模拟已完成的 Codex 补丁。
	update := func(id int, path, diff string) {
		c := reportedChange{Path: path, Diff: diff}
		c.Kind.Type = "update"
		store.update(agentEvent{ID: id, edited: sharedEdits(dir, []reportedChange{c})})
	}
	update(1, "file.go", "@@ -2 +2 @@\n-b\n+B\n")
	update(1, ".env", "@@ -1 +1 @@\n-a\n+A\n")
	update(2, ".env", "@@ -1 +1 @@\n-A\n+x\n")
	update(2, "other.go", "@@ -2 +2 @@\n-B\n+x\n")
	update(2, "FILE.go", "@@ -1,3 +1,4 @@\n+first\n a\n B\n-c\n+C\n")
	if a.SharedFile != "" || b.SharedFile != "" {
		t.Fatal("不同文件、敏感路径或仅上下文重叠触发误报")
	}
	update(2, "FILE.go", "@@ -3 +3 @@\n-B\n+new\n")
	if a.SharedFile != "FILE.go" || b.SharedFile != a.SharedFile {
		t.Fatal("行号移动后未识别覆盖")
	}
}

// TestSharedEditEvidence 核对行内容、删除和无法解析的补丁。
func TestSharedEditEvidence(t *testing.T) {
	add := sharedEdit{kind: "add"}
	if !add.parse("first\nsecond") {
		t.Fatal("新文件解析失败")
	}
	for _, tc := range []struct {
		kind, diff string
		want       bool
	}{
		{"update", "@@ -2 +2 @@\n-other\n+new\n", false},
		{"update", "@@ -2 +1,0 @@\n-second\n", true},
		{"update", "@@ -2 +2 @@\n-second\n", false},
		{"delete", "", true},
	} {
		c := reportedChange{Path: "a.go", Diff: tc.diff}
		c.Kind.Type = tc.kind
		edit := sharedEdits(".", []reportedChange{c})[0]
		if _, hit := edit.advance(append([]writtenLine(nil), add.added...)); hit != tc.want {
			t.Errorf("%s %q: 覆盖判断为 %v", tc.kind, tc.diff, hit)
		}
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
