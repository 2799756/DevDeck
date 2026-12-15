package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProfileTemplate 验证模板往返、敏感字段隔离及异常文件拦截。
func TestProfileTemplate(t *testing.T) {
	d := t.TempDir()
	file := filepath.Join(d, "template.json")
	p := agentProfile{Name: "local-id", Home: "private-path", Role: "private-role", Model: "sonnet", Claude: true, Disabled: true}
	for _, include := range []bool{false, true} {
		if result := finishDialog("export", file, p, include); result.Error != "" {
			t.Fatal(result.Error)
		}
		data, err := os.ReadFile(file)
		if err != nil || strings.Contains(string(data), p.Name) || strings.Contains(string(data), p.Home) || strings.Contains(string(data), p.Role) != include {
			t.Fatal("导出字段错误", err)
		}
		out := finishDialog("import", file, agentProfile{}, false)
		if out.Template == nil || out.Template.Provider != "Claude Code" || out.Template.Model != "sonnet" || out.Template.Timeout != 30 || out.Template.Limit != 3 {
			t.Fatal(out.Error)
		}
	}
	for _, bad := range []string{`{"Version":1,"Provider":"Codex","Limit":1,"Timeout":5,"Home":"injected"}`, `{"Version":1,"Provider":"Claude Code","Limit":1,"Timeout":5,"Effort":"invalid"}`, `{"Version":2}`, strings.Repeat("x", 65537)} {
		if err := os.WriteFile(file, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readTemplate(file); err == nil {
			t.Fatal("未拦截无效模板")
		}
	}
	if !finishDialog("folder", "", p, false).Canceled {
		t.Fatal("取消时不应重置表单")
	}
}

// TestStopSpecificTurn 验证停止只针对本次请求及所选任务。
func TestStopSpecificTurn(t *testing.T) {
	d := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	other, stop := context.WithCancel(t.Context())
	defer stop()
	s := &chatSession{ID: 1, Project: "p", Dir: d, SendID: 22, Status: "进行中"}
	store := chatStore{items: []*chatSession{s}, jobs: agentSessions{1: {cancel: cancel}, 2: {cancel: stop}}}
	run := func(seq int64) error {
		return store.handle(chatCommand{Action: "stop", SendID: seq, ID: 1}, map[string]string{"p": d})
	}
	if run(21) == nil || ctx.Err() != nil {
		t.Fatal("旧停止命令影响新任务")
	}
	if run(22) != nil || ctx.Err() == nil || other.Err() != nil {
		t.Fatal("停止范围错误")
	}
	store.update(agentEvent{ID: 1, Done: true, Stage: "已停止"})
	if s.Status != "已停止" {
		t.Fatal("取消被计为成功")
	}
	store.update(agentEvent{ID: 1, Agent: "Codex", Done: true, Failed: true, Body: "429 private-message"})
	if !strings.Contains(s.Diagnosis, "频率") || strings.Contains(s.Diagnosis, "private-message") {
		t.Fatal("诊断信息未分类或泄露原文")
	}
}
