package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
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

// TestDashboardWallpaper 验证自定义背景优先，文件损坏时恢复内置图。
func TestDashboardWallpaper(t *testing.T) {
	d := testDashboard(t)
	path := filepath.Join(filepath.Dir(d.app.file), "wallpaper.jpg")
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.serveAsset(w, "/wallpaper.jpg")
	if !bytes.Equal(w.Body.Bytes(), data.Bytes()) {
		t.Fatal("未使用自定义背景")
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	d.serveAsset(w, "/wallpaper.jpg")
	want, err := workbenchFiles.ReadFile("workbench/assets/wallpaper.jpg")
	if err != nil || !bytes.Equal(w.Body.Bytes(), want) {
		t.Fatal("未恢复内置背景")
	}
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
	if logo := request("/mascot.png", "", host, c); logo.Code != 200 || logo.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(logo.Body.String(), "\x89PNG") {
		t.Fatal("无法加载工作台图标")
	}
	if bg := request("/wallpaper.jpg", "", host, c); bg.Code != 200 || bg.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatal("无法加载工作台背景")
	}
	if c.Name != "devdeck_session" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatal(c)
	}
	page := request("/", "", host, c)
	css := request("/ui.css", "", host, c)
	if css.Code != 200 || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") || !strings.Contains(css.Body.String(), "/wallpaper.jpg") ||
		!strings.Contains(page.Body.String(), `href="/ui.css"`) || !strings.Contains(page.Body.String(), `src="/ui.js"`) {
		t.Fatal("工作台静态资源引用异常")
	}
	if request("/ui.js", "", host, c).Code != 200 || page.Code != 200 {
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
	// 模拟历史尚未就绪，页面仍立即可用，取消订阅不会发送空快照。
	ready := make(chan struct{})
	d.ready = ready
	if !bytes.Contains(callDashboard(t, d, "/", nil, 200), []byte("<html")) {
		t.Fatal("加载期间工作台页面不可用")
	}
	waitCtx, stop := context.WithCancel(context.Background())
	stop()
	out := httptest.NewRecorder()
	d.events(out, httptest.NewRequestWithContext(waitCtx, "GET", "/events", nil))
	if out.Body.Len() != 0 {
		t.Fatal("启动时发出了空快照")
	}
	d.publish(workspacePacket{Selected: 7, Chats: []chatSession{{ID: 7}}})
	close(ready)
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
	// 每个会话保留八轮，第九轮才会淘汰最早的快照。
	for range 8 {
		rounds = keepRound(rounds, &roundChanges{session: 1})
	}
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

// TestDashboardSettings 验证设置持久化、主题和诊断脱敏。
func TestDashboardSettings(t *testing.T) {
	d := testDashboard(t)
	old, dark := currentSettings(), desktopDark.Load()
	defer func() { storeSettings(old); desktopDark.Store(dark) }()
	s := defaultGlobalSettings()
	s.Appearance.Theme = "dark"
	s.Git.CommitTemplate = "private-marker"
	callDashboard(t, d, "/api/settings", s, 200)
	var res struct {
		Settings           globalSettings
		AutostartSupported bool
		Shells             []shellOption
	}
	raw := callDashboard(t, d, "/api/settings", nil, 200)
	if json.Unmarshal(raw, &res) != nil || !res.AutostartSupported || len(res.Shells) != 3 || res.Settings.Appearance.Theme != "dark" || !desktopDark.Load() {
		t.Fatal(string(raw))
	}
	s.Appearance.Theme = "bad"
	callDashboard(t, d, "/api/settings", s, 400)
	saved, err := loadGlobalSettings(filepath.Join(filepath.Dir(d.app.file), "settings.json"))
	if err != nil || saved.Appearance.Theme != "dark" {
		t.Fatal(err)
	}
	if bytes.Contains(callDashboard(t, d, "/api/diagnostic-report", nil, 200), []byte("private-marker")) {
		t.Fatal("诊断包含自定义内容")
	}
}

// TestDashboardFiles 验证预览、目录列表和路径边界。
func TestDashboardFiles(t *testing.T) {
	d := testDashboard(t)
	dir := t.TempDir()
	d.app.projects = []Project{{ID: "p", Dir: dir}}
	writePreviewFixture(t, dir, "src/main.go", "package main")
	for path, expected := range map[string]string{"list?project=p": "src", "read?project=p&path=src/main.go": "package main"} {
		raw := callDashboard(t, d, "/api/files/"+path, nil, 200)
		if !bytes.Contains(raw, []byte(expected)) {
			t.Fatal(string(raw))
		}
	}
	callDashboard(t, d, "/api/files/read?project=p&path=../private", nil, 400)
	callDashboard(t, d, "/api/files/path?project=p&path=../private", nil, 400)
	full := filepath.Join(dir, "src", "main.go")
	callDashboard(t, d, "/api/files/read?project=p&path="+url.QueryEscape(full), nil, 200)
	raw := callDashboard(t, d, "/api/files/path?project=p&path=src/main.go", nil, 200)
	var resolved struct{ Path string }
	if err := json.Unmarshal(raw, &resolved); err != nil || resolved.Path != full {
		t.Fatalf("项目路径解析失败 %s: %v", raw, err)
	}
	callDashboard(t, d, "/api/projects/p/rules", nil, 200)
	callDashboard(t, d, "/api/projects/open-file", object{"project": "p", "path": "../private"}, 400)
}

// TestDashboardGit 仅在临时仓库核验状态和批量暂存。
func TestDashboardGit(t *testing.T) {
	d := testDashboard(t)
	dir := worktreeFixture(t)
	d.app.projects = []Project{{ID: "p", Dir: dir}}
	writePreviewFixture(t, dir, "new.go", "package main")
	var status gitRemoteStatus
	if json.Unmarshal(callDashboard(t, d, "/api/git/status?project=p", nil, 200), &status) != nil || !status.IsRepo || status.Dirty == 0 {
		t.Fatal(status)
	}
	var res struct{ Status gitRemoteStatus }
	if json.Unmarshal(callDashboard(t, d, "/api/git/op", object{"project": "p", "op": "stageAll"}, 200), &res) != nil || res.Status.Staged != 1 {
		t.Fatal(res)
	}
	callDashboard(t, d, "/api/git/statuses", nil, 200)
	callDashboard(t, d, "/api/git/worktrees?project=p", nil, 200)
	callDashboard(t, d, "/api/git/op", object{"project": "p", "op": "invalid"}, 400)
}

// TestDashboardShellSlots 检查五个终端的输出隔离和越界拒绝。
func TestDashboardShellSlots(t *testing.T) {
	d := testDashboard(t)
	dir := t.TempDir()
	d.app.projects = []Project{{ID: "p", Dir: dir}}
	q := desktopRequest{Project: "p", Console: "p", Op: "sync"}
	for q.Slot = 0; q.Slot < 5; q.Slot++ {
		callDashboard(t, d, "/api/desktop", q, 200)
		group := d.shells
		if q.Slot > 0 {
			group = d.extraShells[q.Slot-1]
		}
		r := &run{}
		r.Write([]byte("sample"))
		group["p"] = &projectShell{app: &App{runs: map[string]*run{"p": r}}, dir: dir, shellKind: "powershell"}
	}
	callDashboard(t, d, "/api/desktop", q, 400)
	q.Op = "clearShell"
	q.Slot = 4
	var s desktopSnapshot
	if json.Unmarshal(callDashboard(t, d, "/api/desktop", q, 200), &s) != nil || s.Output != "" || s.ShellKind != "powershell" || s.Slot != 4 || d.shells["p"].app.Logs("p") != "sample" {
		t.Fatal(s)
	}
}
