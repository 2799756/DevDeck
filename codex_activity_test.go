package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestCodexActivityFiles 验证多文件拆分、脱敏、跨操作历史和容量限制。
func TestCodexActivityFiles(t *testing.T) {
	dir := t.TempDir()
	items := []reportedChange{
		{Path: "a.go", Diff: "@@ -1 +1,2 @@\n-before\n+after\n+password=value\n"},
		{Path: "b.go", Diff: "a\nb"},
		{Path: ".env", Diff: "value"},
		{Path: "../c", Diff: "value"},
	}
	for i := range items {
		items[i].Kind.Type = "update"
	}
	items[1].Kind.Type = "delete"
	files := codexActivityFiles(dir, items)
	if len(files) != 2 || files[0].Added != 2 || files[0].Deleted != 1 || strings.Contains(files[0].Patch, "value") || files[1].Deleted != 2 || files[1].Patch != "-a\n-b\n" {
		t.Fatal(files)
	}
	items[0].Diff = "+second"
	rows := []agentActivity{{Files: files}, {Files: codexActivityFiles(dir, items[:1])}}
	if !strings.Contains(rows[0].Files[0].Patch, "before") || rows[1].Files[0].Patch != "+second\n" {
		t.Fatal(rows)
	}
	limitActivityFiles(rows, 10)
	if len(rows[0].Files) != 2 || !strings.Contains(rows[0].Files[0].Patch, "已清理") || rows[1].Files[0].Patch != "+second\n" {
		t.Fatal(rows)
	}
	items[0].Diff = strings.Repeat("字", 20000)
	if p := codexActivityFiles(dir, items[:1])[0].Patch; p != items[0].Diff+"\n" {
		t.Fatal(len(p))
	}
	items[0].Diff = strings.Repeat("字", maxFilePreviewBytes/3+1)
	p := codexActivityFiles(dir, items[:1])[0].Patch
	if !utf8.ValidString(p) || !strings.Contains(p, "截断") {
		t.Fatal(len(p))
	}
}

// TestLongChatRetention 验证长轮次优先保留编辑，长会话不会在第六十条消息时丢掉开头。
func TestLongChatRetention(t *testing.T) {
	var s chatSession
	s.Activities = []agentActivity{{ID: "edit", Files: []activityFile{{Path: "a.go"}}}}
	for range 150 {
		s.Activities = trimActivities(append(s.Activities, agentActivity{Kind: "command", Status: "done"}))
		s.append(chatMessage{Body: "正文"})
	}
	if len(s.Activities) != 120 || s.Activities[0].ID != "edit" || len(s.Messages) != 150 {
		t.Fatal(len(s.Activities), len(s.Messages))
	}
}
