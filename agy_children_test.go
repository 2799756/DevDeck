package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyChildren(t *testing.T) {
	dir := t.TempDir()
	profile := strings.Repeat("a", 64)
	home := agyProfileHome(dir, profile)
	const parent = "aaaaaaaa-abcd-4321-abcd-123456789abc"
	const child = "bbbbbbbb-abcd-4321-abcd-123456789abc"
	write := func(id, dir, file, data string) {
		p := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", dir)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(child, "logs", "transcript.jsonl", `{"type":"SYSTEM_MESSAGE","content":"private"}
{"type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=now sender=`+parent+` priority=HIGH content=task\n</SYSTEM_MESSAGE>"}
{"type":"PLANNER_RESPONSE","model":"gemini-hydrogen","thinking":"private","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"dir\""}}]}
{"type":"GENERIC","content":"ok"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"send_message","args":{"Message":"done"}}]}
{"type":"USER_INPUT","content":"follow up"}
{"type":"PLANNER_RESPONSE","content":"already shown"}
{"type":"PLANNER_RESPONSE","content":`)
	if len(agyChildren(home, parent, child)) != 0 {
		t.Fatal("unregistered child")
	}
	write(parent, "subagents", child+".json", `{"conversationId":"`+child+`","subagentDescriptor":{"role":"Worker"}}`)
	if rows := agyChildren(home, parent, "../"+child); len(rows) != 1 || rows[0].Steps != nil {
		t.Fatal(rows)
	}
	rows := agyChildren(home, parent, child)
	if len(rows) != 1 || rows[0].Role != "Worker" || len(rows[0].Steps) != 4 || rows[0].Steps[0].Detail != "task" || rows[0].Steps[1].Detail != "dir" || rows[0].Steps[3].Detail != "done" {
		t.Fatal(rows)
	}
	p := &chatSession{ID: 1, Lead: "Antigravity", Project: "p", Dir: dir, Thread: parent, AgyProfile: profile, Status: "已完成"}
	store := &chatStore{file: filepath.Join(dir, "agent-sessions.json"), items: []*chatSession{p}, jobs: agentSessions{}}
	dirs := map[string]string{"p": dir}
	for range 2 {
		if err := store.handle(chatCommand{Action: "openAgyChild", ID: 1, Text: child}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.items) != 2 || store.items[0].ParentID != 1 || store.items[0].AgyModel != "gemini-hydrogen" {
		t.Fatal("子代理绑定错误")
	}
	if err := store.handle(chatCommand{Action: "send", ID: store.items[0].ID, SendID: 2, Request: agentRequest{Lead: "Antigravity", Project: "p", Prompt: "follow up", agyProfile: profile}}, dirs); err != nil {
		t.Fatal(err)
	}
	if len(store.queue) != 1 || store.queue[0].Thread != child || !store.queue[0].requireOriginal || len(p.Messages) != 0 {
		t.Fatal("追问未发向原子会话")
	}
}

func TestAgyChildStatus(t *testing.T) {
	const parent = "aaaaaaaa-abcd-4321-abcd-123456789abc"
	const child = "bbbbbbbb-abcd-4321-abcd-123456789abc"
	home := t.TempDir()
	brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	write := func(id, dir, name, body string) {
		path := filepath.Join(brain, id, ".system_generated", dir)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(parent, "subagents", child+".json", `{"conversationId":"`+child+`","state":"SUBAGENT_STATE_ALIVE"}`)
	const call = `{"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-test","tool_calls":[{"name":"run_command"}]}` + "\n"
	for want, tail := range map[string]string{
		"进行中": "",
		"已完成": `{"type":"PLANNER_RESPONSE","status":"DONE","content":"done"}`,
		"失败":  `{"type":"PLANNER_RESPONSE","status":"FAILED"}`,
		"已停止": `{"type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=now sender=system priority=HIGH content=[Notice] All your subagents and background tasks have been stopped due to server restart"}`,
	} {
		write(child, "logs", "transcript.jsonl", call+tail)
		rows := agyChildren(home, parent, "")
		if len(rows) != 1 || rows[0].Status != want || rows[0].Model != "gemini-test" || rows[0].Steps != nil {
			t.Fatalf("want %s, got %+v", want, rows)
		}
	}
}
