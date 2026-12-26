package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptStash(t *testing.T) {
	d := dashboard{app: &App{file: filepath.Join(t.TempDir(), "projects.json"), projects: []Project{{ID: "p"}, {ID: "q"}}}}
	request := func(method, key, body string) (any, error) {
		return d.api(httptest.NewRequest(method, "/api/prompts?project="+key, strings.NewReader(body)))
	}
	list, err := request("POST", "p", `{"Text":"第一版","Images":["data:image/png;base64,YQ=="],"Files":["src/app.ts"]}`)
	if err != nil {
		t.Fatal(err)
	}
	key := "&id=" + list.([]map[string]any)[0]["ID"].(string)
	if _, err = request("GET", "q"+key, ""); err == nil {
		t.Fatal("跨项目读取")
	}
	row, err := request("GET", "p"+key, "")
	if err != nil || row.(promptEntry).Text != "第一版" || len(row.(promptEntry).Images) != 1 || len(row.(promptEntry).Files) != 1 {
		t.Fatal(row, err)
	}
	if _, err = request("POST", "p"+key, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = request("GET", "p"+key, ""); err == nil {
		t.Fatal("删除失败")
	}
	if _, err = request("POST", "unknown", `{"Text":"a"}`); err == nil {
		t.Fatal("接受了无效项目")
	}
}

// TestSplitStream 验证慢窗口收到交错文本时，两侧都不丢字。
func TestSplitStream(t *testing.T) {
	w := &workbenchWindow{packets: make(chan workspacePacket, 1)}
	for _, i := range []int{1, 2, 1, 2} {
		w.enqueue(workspacePacket{Selected: i, Delta: "x"})
	}
	d := dashboard{latest: workspacePacket{Chats: []chatSession{{ID: 1}, {ID: 2}}}}
	d.publish(<-w.packets)
	for _, s := range d.latest.Chats {
		if s.Partial != "xx" {
			t.Fatalf("会话 %d 正文=%q", s.ID, s.Partial)
		}
	}
}

func TestSplitObserve(t *testing.T) {
	store := chatStore{observed: []int{2}}
	for i := 1; i <= 3; i++ {
		store.items = append(store.items, &chatSession{ID: i, Project: "p", Dir: "dir", Partial: "正文", Status: "进行中"})
	}
	rows := store.sessionSummaries(map[string]string{"p": "dir"}, 1, true)
	if len(rows) != 3 || rows[0].Partial == "" || rows[1].Partial == "" || rows[2].Partial != "" {
		t.Fatal("分屏可见性异常", len(rows))
	}
}

func TestObserveSubtask(t *testing.T) {
	store := chatStore{observed: []int{2}}
	for i := 1; i <= 3; i++ {
		store.items = append(store.items, &chatSession{ID: i, Project: "p", Dir: "dir", ParentID: 4, Status: "待确认", ApprovalID: "req", Approval: "审批内容"})
	}
	rows := store.sessionSummaries(map[string]string{"p": "dir"}, 5, true)
	if len(rows) != 3 || rows[1].ApprovalID != "req" || rows[0].Approval != "" || rows[2].Approval != "" {
		t.Fatal("只应推送正在查看的子线程审批")
	}
	store.observed = nil
	if store.sessionSummaries(map[string]string{"p": "dir"}, 5, true)[1].Approval != "" {
		t.Fatal("关闭预览后仍在推送子线程审批")
	}
}
