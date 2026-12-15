package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testDashboard 使用隔离配置，避免修改用户项目。
func testDashboard(t *testing.T) *dashboard {
	return &dashboard{port: "48732", sessionToken: "test-session", app: &App{file: filepath.Join(t.TempDir(), "projects.json"), runs: map[string]*run{}}, clients: map[chan []byte]bool{}, shells: terminalSet{}}
}

// callDashboard 使用测试令牌调用本地接口并核对响应状态。
func callDashboard(t *testing.T, d *dashboard, path string, body any, status int) []byte {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	method := "POST"
	if body == nil {
		method = "GET"
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:"+d.port+path, bytes.NewReader(raw))
	r.Header.Set("X-DevDeck-Token", d.sessionToken)
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatal(path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// TestDashboardAuth 校验令牌换取 Cookie、来源限制以及地址白名单。
func TestDashboardAuth(t *testing.T) {
	d := testDashboard(t)
	request := func(path, origin, host string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://"+host+path, nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		return w
	}
	host := "127.0.0.1:" + d.port
	if request("/?token=bad", "", host, nil).Code != 401 || request("/events", "", host, nil).Code != 401 {
		t.Fatal("未拒绝无效会话")
	}
	w := request("/?token="+d.sessionToken, "", host, nil)
	if w.Code != 302 || w.Header().Get("Location") != "/" || len(w.Result().Cookies()) != 1 {
		t.Fatal("未清理令牌")
	}
	c := w.Result().Cookies()[0]
	if c.Name != "devdeck_session" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatal(c)
	}
	if request("/ui.js", "", host, c).Code != 200 || request("/", "", host, c).Code != 200 {
		t.Fatal("资源不可用")
	}
	if request("/events", "https://example.com", host, c).Code != 403 || request("/events", "", "example.com", c).Code != 403 {
		t.Fatal("来源校验失败")
	}
	for _, url := range []string{"http://localhost:65536", "http://localhost:0", "http://127.0.0.1:80/", "http://localhost:123?x", "https://localhost:80"} {
		callDashboard(t, d, "/api/open-url", object{"url": url}, 400)
	}
}

// TestDashboardEvents 验证首次订阅、增量广播和断线后的完整正文。
func TestDashboardEvents(t *testing.T) {
	d := testDashboard(t)
	d.publish(workspacePacket{Selected: 7, Chats: []chatSession{{ID: 7}}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = "127.0.0.1:" + d.port; d.ServeHTTP(w, r) }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/events", nil)
		req.Header.Set("X-DevDeck-Token", d.sessionToken)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(resp.Body)
		read := func(name string) string {
			t.Helper()
			event, _ := reader.ReadString('\n')
			data, _ := reader.ReadString('\n')
			end, _ := reader.ReadString('\n')
			if event != "event: "+name+"\n" || end != "\n" || !json.Valid([]byte(strings.TrimPrefix(data, "data: "))) {
				t.Fatal(event, data, end)
			}
			return data
		}
		first := read("workspace")
		read("desktop")
		if i == 0 {
			d.publish(workspacePacket{Selected: 7, Delta: "hello"})
			if !strings.Contains(read("delta"), "hello") {
				t.Fatal("缺少增量")
			}
		} else if !strings.Contains(first, "hello") {
			t.Fatal(first)
		}
		resp.Body.Close()
	}
}

// TestDashboardProjects 验证新建草稿、脚本偏好、任务编号和删除。
func TestDashboardProjects(t *testing.T) {
	d := testDashboard(t)
	dir := t.TempDir()
	raw := callDashboard(t, d, "/api/projects/import", object{"dirs": []string{dir}}, 200)
	if !bytes.Contains(raw, []byte(`"needSetup":true`)) {
		t.Fatal(string(raw))
	}
	p := object{"dir": dir, "name": "test", "tasks": []object{{"id": "dev", "command": "npm run dev", "favorite": false}, {"command": "go test", "favorite": true}}, "scripts": object{"dev": object{"id": "dev", "command": "npm run dev"}}}
	raw = callDashboard(t, d, "/api/projects/save", object{"project": p}, 200)
	var result struct{ ID string }
	if json.Unmarshal(raw, &result) != nil || result.ID == "" {
		t.Fatal(string(raw))
	}
	path := "/api/projects/" + result.ID
	raw = callDashboard(t, d, path, nil, 200)
	var detail struct{ Project projectForm }
	if json.Unmarshal(raw, &detail) != nil || len(detail.Project.Tasks) != 2 {
		t.Fatal(string(raw))
	}
	form := detail.Project
	if fav, ok := form.Favorites["script:dev"]; !ok || fav || form.Tasks[1].ID == "" || !form.Favorites["task:"+form.Tasks[1].ID] {
		t.Fatal(string(raw))
	}
	callDashboard(t, d, path+"/delete", object{}, 200)
	callDashboard(t, d, path, nil, 400)
}

// TestDashboardLogs 验证两个分栏独立刷新，其他客户端不受影响。
func TestDashboardLogs(t *testing.T) {
	d := testDashboard(t)
	d.app.projects = []Project{{ID: "p", Tasks: []Task{{ID: "a"}, {ID: "b"}}}}
	for _, k := range []string{"a", "b"} {
		d.app.runs[k] = &run{}
		d.app.runs[k].Write([]byte(k))
	}
	q := desktopRequest{Op: "sync", Watch: "a", Watch2: "b"}
	read := func() desktopSnapshot {
		var s desktopSnapshot
		if err := json.Unmarshal(callDashboard(t, d, "/api/desktop", q, 200), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := read()
	if s.Log == nil || s.Log2 == nil {
		t.Fatal(s)
	}
	q.LogSeq = s.LogSeq
	q.LogSeq2 = s.LogSeq2
	d.app.runs["b"].Write([]byte("2"))
	if s = read(); s.Log != nil || s.Log2 == nil || *s.Log2 != "b2" {
		t.Fatal(s)
	}
	q.LogSeq = 0
	if read().Log == nil {
		t.Fatal("新客户端缺失日志")
	}
}

// TestRoundArchive 验证归档后撤销、重做、损坏保护和淘汰清理。
func TestRoundArchive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.go")
	save := func(s string) treeImage {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		return captureTree(context.Background(), dir)
	}
	a := save("old")
	b := save("new")
	v := compareRound(dir, agentRequest{ID: 1}, a, b)
	rounds := keepRound(nil, v)
	defer v.discard()
	p := v.files["demo.go"]
	if p == nil || p.archive == "" || p.before.data != nil || p.after.data != nil {
		t.Fatal("未释放正文")
	}
	p.verified = true
	for _, expected := range []string{"old", "new"} {
		if err := v.restoreFile("demo.go"); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path)
		if string(data) != expected {
			t.Fatal(string(data))
		}
	}
	if err := os.WriteFile(p.archive, []byte("badbad"), 0600); err != nil {
		t.Fatal(err)
	}
	if v.restoreFile("demo.go") == nil {
		t.Fatal("接受损坏的归档")
	}
	keepRound(rounds, &roundChanges{session: 1})
	if _, err := os.Stat(v.cache); !os.IsNotExist(err) {
		t.Fatal("未清理快照")
	}
}

// TestDashboardLifecycle 在临时项目上验证监听、命令交付和关闭后端口释放。
func TestDashboardLifecycle(t *testing.T) {
	prev, prevURL := deck, dashboardURL
	defer func() { deck = prev; dashboardURL = prevURL }()
	deck = testDashboard(t).app
	stop, err := startDashboard()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	u, err := url.Parse(dashboardURL)
	if err != nil || u.Hostname() != "127.0.0.1" || len(u.Query().Get("token")) != 64 {
		t.Fatal("监听地址或会话令牌无效")
	}
	req, _ := http.NewRequest("POST", "http://"+u.Host+"/api/command", strings.NewReader(`{"Action":"ready"}`))
	req.Header.Set("X-DevDeck-Token", u.Query().Get("token"))
	client := http.Client{Timeout: 5 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
	stop()
	stop = nil
	ln, err := net.Listen("tcp4", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}

// TestEncryptedDrafts 验证用户加密、项目隔离、过期删除和损坏保护。
func TestEncryptedDrafts(t *testing.T) {
	d := testDashboard(t)
	d.app.projects = []Project{{ID: "p", Dir: "original"}, {ID: "q", Dir: "other"}}
	path := filepath.Join(filepath.Dir(d.app.file), "drafts.dpapi")
	api := func(op, p, body string, status int) string {
		return string(callDashboard(t, d, "/api/drafts", object{"Op": op, "Project": p, "ID": 1, "Text": body}, status))
	}
	api("save", "p", "private-note", 200)
	raw, e := os.ReadFile(path)
	if e != nil || len(raw) == 0 || bytes.Contains(raw, []byte("private-note")) {
		t.Fatal("草稿没有加密")
	}
	if !strings.Contains(api("list", "p", "", 200), "private-note") || strings.Contains(api("list", "q", "", 200), "private-note") {
		t.Fatal("项目隔离异常")
	}
	d.app.projects[0].Dir = "moved"
	if strings.Contains(api("list", "p", "", 200), "private-note") {
		t.Fatal("目录变更后草稿串用")
	}
	d.app.projects[0].Dir = "original"
	api("remove", "p", "old", 400)
	api("remove", "p", "private-note", 200)
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("空草稿文件未清理")
	}
	if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	api("save", "p", "new", 400)
	if after, _ := os.ReadFile(path); string(after) != "broken" {
		t.Fatal("损坏原件被覆盖")
	}
}
