package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestConfigAndScriptSync 验证加载旧配置、脚本同步后密文存储和任务标识稳定。
func TestConfigAndScriptSync(t *testing.T) {
	dir := t.TempDir()
	a := &App{file: filepath.Join(dir, "projects.json"), runs: map[string]*run{}}
	if err := decodeProjects([]byte(`[{"id":"p","env":"TOKEN=test-secret","tasks":[{"id":"cmd","command":"echo private-command"}]}]`), &a.projects); err != nil {
		t.Fatal(err)
	}
	a.projects[0].Dir = dir
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"start"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.syncAndSaveScripts(); !ok || err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.file)
	if err != nil || bytes.Contains(data, []byte("test-secret")) || bytes.Contains(data, []byte("private-command")) {
		t.Fatal("配置保护失败", err)
	}
	var list []Project
	if err = decodeProjects(data, &list); err != nil {
		t.Fatal(err)
	}
	if list[0].Env != "TOKEN=test-secret" || list[0].Scripts["dev"].ID == "" || list[0].Scripts["dev"].ID != a.projects[0].Scripts["dev"].ID {
		t.Fatal("配置读取不一致")
	}
	if err = decodeProjects([]byte(`{"dpapiV1":"AAAA"}`), &list); err == nil {
		t.Fatal("接受了损坏的配置")
	}
}

// TestSplitErrorHint 跨块关键词在被淘汰后只保留本次运行的历史标记。
func TestSplitErrorHint(t *testing.T) {
	r := new(run)
	r.Write([]byte("Excep"))
	r.Write([]byte("tion\n"))
	if r.lastHint == 0 || !r.hasErr {
		t.Fatal("漏报跨块异常")
	}
	r.Write(bytes.Repeat([]byte("x"), maxLogBytes))
	if r.lastHint != 0 || !r.hasErr {
		t.Fatal("当前缓冲区仍显示过期异常")
	}
}

// TestDeltaDelivery 验证慢窗口在首次快照前后都能无损合并增量。
func TestDeltaDelivery(t *testing.T) {
	w := &workbenchWindow{packets: make(chan workspacePacket, 1)}
	w.enqueue(workspacePacket{Selected: 1, State: workspaceState{Activate: true}, Chats: []chatSession{{ID: 1, Partial: "A"}}})
	w.enqueue(workspacePacket{Selected: 1, Delta: "B"})
	if p := <-w.packets; !p.State.Activate || p.Chats[0].Partial != "AB" {
		t.Fatal(p)
	}
	w.enqueue(workspacePacket{Selected: 1, Delta: "C"})
	w.enqueue(workspacePacket{Selected: 1, Delta: "D"})
	if p := <-w.packets; p.Delta != "CD" || p.Chats != nil {
		t.Fatal(p)
	}
}

// TestUsageProjectOrigin 验证会话重新关联后仍按调用时的项目统计。
func TestUsageProjectOrigin(t *testing.T) {
	s := &chatSession{ID: 1, Project: "a", Dir: "old", Stats: []callStat{{}}}
	store := &chatStore{items: []*chatSession{s}}
	store.update(agentEvent{ID: 1, Stat: &callStat{Agent: "Codex"}})
	s.Project, s.Dir = "b", "new"
	rows := store.usageRows(map[string]string{"a": "old", "b": "new"})
	if len(rows) != 2 || rows[0].Project != "" || rows[1].Project != "a" {
		t.Fatal(rows)
	}
}
