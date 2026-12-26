package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRemoteSessionViewsIsolation(t *testing.T) {
	root := t.TempDir()
	state := workspaceState{dirs: map[string]string{"p": root, "q": root}, Projects: []workspaceProject{{ID: "p", Name: "项目甲", FixedContext: "内部规则"}, {ID: "q", Name: "项目乙"}}}
	d := &dashboard{latest: workspacePacket{State: state, Selected: 2, Chats: []chatSession{
		{ID: 1, Project: "p", Title: "检查 token=hidden", Status: "进行中", LastMessageAt: 123, Approval: "内部审批", Partial: "处理中 Bearer hidden", Messages: []chatMessage{
			{User: true, Body: "查看 C:\\Users\\private\\code"},
			{User: true, Maintenance: true, Body: "内部记录"},
			{Body: "内部审批"},
			{Context: true, Body: "结果 /home/private/data api_key=hidden"},
		}},
		{ID: 2, Project: "q", Title: "项目乙", Messages: []chatMessage{{User: true, Body: "其他项目"}}},
		{ID: 3, Project: "p", Title: "已失联", Detached: true},
		{ID: 4, Project: "p", Title: "归档", Status: "已归档"},
		{ID: 5, Project: "p", Title: "子线程", ParentID: 1},
	}}}
	for _, selected := range []string{"", "2", "1"} {
		got := d.remoteSessionViews("p", selected)
		if len(got) != 1 || got[0].ID != "1" || got[0].Project != "项目甲" || got[0].Status != "运行中" {
			t.Fatal(got)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"hidden", "private", "内部", "项目乙", "其他项目", "已失联", "子线程", "归档"} {
			if strings.Contains(string(raw), bad) {
				t.Fatalf("leaked %q: %s", bad, raw)
			}
		}
		if selected == "1" {
			if len(got[0].Messages) != 3 || got[0].Messages[0].Role != "user" || !strings.Contains(got[0].Messages[2].Text, "处理中") {
				t.Fatal(got)
			}
		} else if len(got[0].Messages) != 0 {
			t.Fatal(got)
		}
	}
	if d.latest.Selected != 2 || !strings.Contains(d.latest.Chats[0].Partial, "hidden") {
		t.Fatal("桌面状态被修改")
	}
	delete(d.latest.State.dirs, "p")
	if len(d.remoteSessionViews("p", "1")) != 0 {
		t.Fatal("项目已移除")
	}
}

func TestRemoteSessionViewsSavedHistory(t *testing.T) {
	dir := t.TempDir()
	s := &chatSession{ID: 42, Project: "p", Dir: dir, Status: "已完成"}
	for i := 1; i <= 65; i++ {
		s.append(chatMessage{User: true, Body: "消息", At: int64(i)})
	}
	store := &chatStore{file: filepath.Join(dir, "agent-sessions.json"), items: []*chatSession{s}}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	state := workspaceState{dirs: map[string]string{"p": dir}, Projects: []workspaceProject{{ID: "p", Name: "测试"}}}
	d := &dashboard{history: store.db, latest: workspacePacket{State: state, Chats: store.sessionSummaries(state.dirs, 0, true)}}
	if len(d.latest.Chats[0].Messages) != 0 {
		t.Fatal("未选中会话应按需读取")
	}
	got := d.remoteSessionViews("p", "42")
	if len(got) != 1 || len(got[0].Messages) != historyPageSize {
		t.Fatal(got)
	}
	if got[0].Before != 5 || got[0].HistoryKey == "" {
		t.Fatal(got[0].Before)
	}
	read := func(project, root, id, key string, before int) (any, error) {
		return d.remoteHistory(t.Context(), project, root, id, key, before)
	}
	key := got[0].HistoryKey
	prev, err := read("p", dir, "42", key, 5)
	if err != nil || len(prev.(remoteHistoryPage).Messages) != 5 || prev.(remoteHistoryPage).Before != 0 {
		t.Fatal(prev, err)
	}
	for _, bad := range []struct {
		project, root, id, key string
		before                 int
	}{
		{"q", dir, "42", key, 5}, {"p", "other", "42", key, 5}, {"p", dir, "043", key, 5}, {"p", dir, "42", "stale", 5}, {"p", dir, "42", key, 66}, {"p", dir, "42", key, 0},
	} {
		if _, err = read(bad.project, bad.root, bad.id, bad.key, bad.before); err == nil {
			t.Fatal("读取越界历史", bad)
		}
	}
	d.latest.Chats[0].HistoryKey = "stale"
	if len(d.remoteSessionViews("p", "42")[0].Messages) != 0 {
		t.Fatal("读取了过期历史")
	}
}

func TestRemoteLivePages(t *testing.T) {
	s := chatSession{ID: 1, Project: "p", Status: "进行中", Partial: "当前输出", Messages: []chatMessage{
		{User: true, Body: "第一条"},
		{Body: "内部记录"},
		{Context: true, Body: strings.Repeat("A", 40<<10)},
		{User: true, Body: strings.Repeat("B", 40<<10)},
	}}
	d := &dashboard{latest: workspacePacket{State: workspaceState{dirs: map[string]string{"p": "dir"}, Projects: []workspaceProject{{ID: "p", Name: "测试"}}}, Chats: []chatSession{s}}}
	row := d.remoteSessionViews("p", "1")[0]
	if row.Before != 3 || len(row.Messages) != 2 || row.Messages[1].Text != "当前输出" {
		t.Fatal(row.Before, len(row.Messages))
	}
	page, err := d.remoteHistory(t.Context(), "p", "dir", "1", row.HistoryKey, row.Before)
	if err != nil {
		t.Fatal(err)
	}
	p := page.(remoteHistoryPage)
	if p.Before != 0 || len(p.Messages) != 2 || p.Messages[0].Text != "第一条" || len(p.Messages[1].Text) != 40<<10 {
		t.Fatal("分页丢失消息")
	}
	d.latest.Chats[0].LastMessageAt++
	if _, err = d.remoteHistory(t.Context(), "p", "dir", "1", row.HistoryKey, row.Before); err == nil {
		t.Fatal("重用了旧版本历史")
	}
}

func TestRemoteQuestionProjection(t *testing.T) {
	s := chatSession{ID: 1, Lead: "Codex", Project: "p", Status: "待确认", ApprovalID: "request", Approval: "主机原始审批", Interaction: &codexInteraction{Agent: "Codex", Questions: []inputQuestion{{ID: "q", Question: "颜色？"}}}}
	d := &dashboard{latest: workspacePacket{State: workspaceState{dirs: map[string]string{"p": "dir"}, Projects: []workspaceProject{{ID: "p", Name: "测试"}}}, Chats: []chatSession{s}}}
	view := func() remoteSession { return d.remoteSessionViews("p", "1")[0] }
	got := view()
	if got.Version != remoteVersion(&s) || !got.CanControl || got.Writes || got.ApprovalID != "request" || got.Approval == s.Approval || len(got.Questions) != 1 || got.Questions[0] != "颜色？" {
		t.Fatal(got)
	}
	d.latest.Chats[0].Status = "已停止"
	if view().Status != "已停止" {
		t.Fatal("停止不能显示为失败")
	}
	d.latest.Chats[0].Status = "待确认"
	for _, bad := range []*codexInteraction{
		nil, {Agent: "Codex", Questions: []inputQuestion{{ID: "q", Question: "密钥", IsSecret: true}}},
		{Agent: "Codex", TurnPermission: true, Questions: s.Interaction.Questions},
		{Agent: "Codex", FileChange: &fileApproval{}, Questions: s.Interaction.Questions},
	} {
		d.latest.Chats[0].Interaction = bad
		got = view()
		if got.ApprovalID != "" || got.Approval != "" || len(got.Questions) != 0 {
			t.Fatal("泄露不安全审批", got)
		}
	}
}

func TestRemoteSessionViewsBounds(t *testing.T) {
	s := chatSession{ID: 1, Project: "p", Status: "待确认", Partial: strings.Repeat("测", 50000)}
	d := &dashboard{latest: workspacePacket{State: workspaceState{dirs: map[string]string{"p": "root"}, Projects: []workspaceProject{{ID: "p", Name: "项目"}}}, Chats: []chatSession{s}}}
	got := d.remoteSessionViews("p", "1")[0]
	if got.Status != "待回复" || len(got.Messages) != 1 || !utf8.ValidString(got.Messages[0].Text) || len(got.Messages[0].Text) > 64<<10 {
		t.Fatal("消息上限或状态异常")
	}
}
