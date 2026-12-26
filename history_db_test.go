package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestSentImages 验证短标题、多图落盘、重载和当前会话的图片访问范围。
func TestSentImages(t *testing.T) {
	dir := t.TempDir()
	store := &chatStore{file: filepath.Join(dir, "agent-sessions.json")}
	const pic = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII="
	q := agentRequest{Project: "p", Lead: "Codex", Prompt: "一二三四五六七八九十\n 123456789", ImageURLs: []string{pic, pic}}
	if err := store.handle(chatCommand{Action: "send", ID: 1, Request: q}, map[string]string{"p": dir}); err != nil {
		t.Fatal(err)
	}
	s := store.find(1)
	if s.Title != "一二三四五六七八九十" {
		t.Fatal(s.Title)
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	s.Messages, s.lazy = nil, true
	if err := store.ensureBody(s); err != nil {
		t.Fatal(err)
	}
	m := s.Messages[0]
	if len(m.ImageIDs) != 2 || len(m.images) != 0 || m.ImageBytes != 2*len(pic) || bytes.Contains(eventBytes("workspace", s), []byte(pic)) {
		t.Fatal("图片摘要缺失或推送含原图")
	}
	d := dashboard{history: store.db, port: "8080", sessionToken: "test", latest: workspacePacket{Selected: 1, Chats: []chatSession{*s}}}
	req := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/chat-image?id="+m.ImageIDs[0], nil)
	req.Header.Set("X-Orvix-Token", "test")
	out := httptest.NewRecorder()
	d.ServeHTTP(out, req)
	if out.Code != 200 || out.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(out.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatal("无法读取原图", out.Code)
	}
	d.latest.Selected = 2
	out = httptest.NewRecorder()
	d.ServeHTTP(out, req)
	if out.Code != 404 {
		t.Fatal("切换后仍可读取上一会话的图片")
	}
	d.latest.Chats[0].Messages = nil
	d.latest.Chats[0].HistoryKey = "paged"
	d.latest.Chats[0].historyDir = dir
	d.latest.Selected = 1
	if d.chatImage(t.Context(), m.ImageIDs[0]) != pic {
		t.Fatal("分页后无法加载当前会话图片")
	}
	d.latest.Selected = 2
	if d.chatImage(t.Context(), m.ImageIDs[0]) != "" {
		t.Fatal("分页后跨会话读取了图片")
	}
}

// TestImageMigration 验证旧图分离、分支复制和最后一条引用删除后的清理。
func TestImageMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "agent-sessions.json")
	db, err := openHistory(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(historySchema + `
DROP TABLE chat_images;
PRAGMA user_version=1;
INSERT INTO sessions VALUES(1,'p','d','{"ID":1,"Project":"p","Dir":"d"}',1);
INSERT INTO messages VALUES(1,0,'{"Body":"历史","ImageIDs":["a","a"],"Images":["image","image"]}');`); err != nil {
		t.Fatal(err)
	}
	st, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()
	s := st.find(1)
	if err := st.ensureBody(s); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 1 || s.Messages[0].ImageBytes != 10 || s.Messages[0].Body != "历史" {
		t.Fatal("旧图迁移失败")
	}
	var raw string
	if err := st.db.QueryRow("SELECT data FROM messages").Scan(&raw); err != nil || bytes.Contains([]byte(raw), []byte("image")) {
		t.Fatal("正文仍含原图", err)
	}
	branch := &chatSession{ID: 2, ForkOf: 1, Messages: s.Messages}
	st.items = append(st.items, branch)
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if err := st.deleteSession(1); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow("SELECT url FROM chat_images WHERE session_id=2 AND id='a'").Scan(&raw); err != nil || raw != "image" {
		t.Fatal("分支图片丢失", err)
	}
	branch.Messages, branch.saved = nil, false
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.db.QueryRow("SELECT count(*) FROM chat_images").Scan(&count); err != nil || count != 0 {
		t.Fatal("残留图片", err)
	}
}

// TestSQLiteMigration 验证迁移回滚、原文件留存、用量导入、级联删除与重新打开。
func TestSQLiteMigration(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "agent-sessions.json")
	if err := os.Mkdir(file+".d", 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, data string) {
		if err := os.WriteFile(filepath.Join(file+".d", name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("version", "1")
	put("parallelism", "5")
	original := "{\"ID\":2,\"Project\":\"p\",\"Status\":\"已归档\"}\n[{\"Body\":\"正文\"}]"
	put("2.jsonl", original)
	put("1.jsonl", "{\"ID\":1}\nbroken")
	if err := os.WriteFile(filepath.Join(dir, "usage-daily.json"), []byte(`[{"Date":"2026-01-01","Calls":7}]`), 0600); err != nil {
		t.Fatal(err)
	}
	bad, err := loadChats(file)
	if err == nil {
		t.Fatal("损坏正文应回滚")
	}
	var version int
	if err := bad.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 0 {
		t.Fatal("迁移未回滚", err)
	}
	bad.db.Close()
	put("1.jsonl", "{\"ID\":1}\n[]")
	st, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 2 || !st.find(2).lazy || st.capacity() != 5 || len(st.usage.rows) != 1 || st.usage.rows[0].Calls != 7 {
		t.Fatal("导入结果错误")
	}
	if err := st.ensureBody(st.find(2)); err != nil || st.find(2).Messages[0].Body != "正文" {
		t.Fatal(err)
	}
	if err := st.handle(chatCommand{Action: "delete", ID: 2}, nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.db.QueryRow("SELECT count(*) FROM messages").Scan(&count); err != nil || count != 0 {
		t.Fatal("残留正文", err)
	}
	st.db.Close()
	next, err := loadChats(file)
	if err != nil {
		t.Fatal(err)
	}
	defer next.db.Close()
	if next.find(2) != nil || next.usage.rows[0].Calls != 7 {
		t.Fatal("发生重复导入")
	}
	if raw, err := os.ReadFile(filepath.Join(file+".d", "2.jsonl")); err != nil || string(raw) != original {
		t.Fatal("旧数据被覆盖")
	}
}

// TestDeleteIdleSession 校验直接删除只能作用于确认时的空闲轮次。
func TestDeleteIdleSession(t *testing.T) {
	s := &chatSession{ID: 7, SendID: 4, Status: "等待中"}
	store := chatStore{items: []*chatSession{s}}
	cmd := chatCommand{Action: "delete", ID: 7, SendID: 4}
	if store.handle(cmd, nil) == nil {
		t.Fatal("删除了排队会话")
	}
	s.Status = "已完成"
	s.SendID++
	if store.handle(cmd, nil) == nil {
		t.Fatal("删除了已更新的会话")
	}
	cmd.SendID = s.SendID
	if err := store.handle(cmd, nil); err != nil || store.find(7) != nil {
		t.Fatal("空闲会话无法直接删除", err)
	}
}

// TestHistoryPage 验证索引读取、分页边界、版本隔离及实时状态回退。
func TestHistoryPage(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 42, Project: "p", Dir: dir, Status: "已完成"}
	for i := 1; i <= 125; i++ {
		s.append(chatMessage{Label: "用户", Body: "消息", At: int64(i), User: true})
	}
	store := &chatStore{file: filepath.Join(dir, "agent-sessions.json"), items: []*chatSession{s}, limit: 3}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store.db.Close()
	loaded, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.db.Close()
	list, err := loaded.workspaceList(dirs, 42, true)
	if err != nil || len(list) != 1 || list[0].HistoryCount != 125 || len(list[0].Messages) != 0 || !loaded.find(42).lazy {
		t.Fatal("选中不应加载全部历史", err)
	}
	d := &dashboard{history: loaded.db, latest: workspacePacket{Chats: list, Selected: 42}}
	key := list[0].HistoryKey
	read := func(key, before string) (historyWindow, error) {
		return d.historyPage(httptest.NewRequest("GET", "/api/chat/history?id=42&key="+key+"&before="+before, nil))
	}
	for before, start := range map[string]int{"125": 65, "65": 5, "5": 0} {
		page, e := read(key, before)
		want := 60
		if start == 0 {
			want = 5
		}
		if e != nil || page.Start != start || len(page.Messages) != want || page.Messages[0].At != int64(start+1) {
			t.Fatal(before, e, page.Start, len(page.Messages))
		}
	}
	if _, err = read("stale", "125"); err == nil {
		t.Fatal("接受了过期版本")
	}
	if _, err = read(key, "126"); err == nil {
		t.Fatal("接受了越界位置")
	}
	list[0].historyDir = filepath.Join(dir, "other")
	if _, err = read(key, "125"); err == nil {
		t.Fatal("接受了错误目录")
	}
	live := loaded.find(42)
	live.Status = "进行中"
	list, err = loaded.workspaceList(dirs, 42, true)
	if err != nil || list[0].HistoryKey != "" || len(list[0].Messages) != 125 {
		t.Fatal("未恢复实时正文", err)
	}
}

// 同一轮次原位更新时，消息条数和末条时间可能不变，旧页面不能混入新版正文。
func TestHistoryPageCommitVersion(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 42, Project: "p", Dir: dir, Status: "已完成"}
	s.append(chatMessage{Body: "原始记录", At: 1})
	store := &chatStore{file: filepath.Join(dir, "agent-sessions.json"), items: []*chatSession{s}}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	// 模拟未带版本号的旧库，首次读取和首次改写都应正常。
	if _, err := store.db.Exec("UPDATE sessions SET header=json_remove(header,'$.HistoryKey')"); err != nil {
		t.Fatal(err)
	}
	store.db.Close()
	store, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	s = store.find(42)
	if err := store.ensureBody(s); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{history: store.db}
	d.latest.Chats = store.sessionSummaries(dirs, 42, true)
	read := func() (historyWindow, error) {
		return d.historyPage(httptest.NewRequest("GET", "/api/chat/history?id=42&before=1&key="+d.latest.Chats[0].HistoryKey, nil))
	}
	if p, err := read(); err != nil || p.Messages[0].Body != "原始记录" {
		t.Fatal("无法读取旧版正文", err)
	}
	s.Messages[0].Body = "更新记录"
	s.saved = false
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil {
		t.Fatal("旧页面读到了新版本的正文")
	}
	d.latest.Chats = store.sessionSummaries(dirs, 42, true)
	if p, err := read(); err != nil || p.Messages[0].Body != "更新记录" {
		t.Fatal("刷新后未读到新版正文", err)
	}
}
