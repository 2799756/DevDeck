package main

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	w "github.com/lxn/win"
)

type object = map[string]any
type dashboard struct {
	port, sessionToken string
	app                *App
	window             *workbenchWindow
	ops                sync.Mutex
	shells             terminalSet
	extraShells        [4]terminalSet
	mu                 sync.Mutex
	latest             workspacePacket
	ready              <-chan struct{}
	history            *sql.DB
	clients            map[chan []byte]bool
}

// startDashboard 将本地监听器与唯一的会话循环绑定到主进程生命周期。
func startDashboard() (func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var secret [32]byte
	rand.Read(secret[:])
	win := &workbenchWindow{make(chan chatCommand, 32), make(chan workspacePacket, 1), make(chan struct{})}
	d := &dashboard{port: strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), sessionToken: hex.EncodeToString(secret[:]), app: deck, window: win, shells: terminalSet{}, clients: map[chan []byte]bool{}}
	dashboardURL = "http://" + ln.Addr().String() + "/?token=" + d.sessionToken
	updates := make(chan workspaceState, 1)
	deck.mu.Lock()
	workspaceUpdates = updates
	updateWorkbenchLocked("", true)
	deck.mu.Unlock()
	dir := filepath.Dir(deck.file)
	loopDone := make(chan struct{})
	ready := make(chan struct{})
	d.ready = ready
	go func() {
		defer close(loopDone)
		store, e := loadChats(filepath.Join(dir, "agent-sessions.json"))
		d.mu.Lock()
		d.history = store.db
		d.mu.Unlock()
		runWorkspaceLoop(store, e, updates, func() (*workbenchWindow, error) { return win, nil }, nil)
	}()
	var once sync.Once
	go func() {
		defer close(win.done)
		for p := range win.packets {
			d.publish(p)
			once.Do(func() { close(ready) })
		}
	}()
	srv := &http.Server{Handler: d, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			warn(err)
		}
	}()
	return func() {
		srv.Close()
		closeShellWindow()
		d.ops.Lock()
		defer d.ops.Unlock()
		closeWorkbench()
		stopAllManagedJobs()
		d.shells.closeAll()
		for _, group := range d.extraShells {
			group.closeAll()
		}
		<-win.done
		<-loopDone
	}, nil
}

// eventBytes 将单行 JSON 编码为 SSE 帧。
func eventBytes(name string, v any) []byte {
	raw, _ := json.Marshal(v)
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", name, raw)
}

// broadcastLocked 慢客户端断线重连后从最新完整状态恢复。
func (d *dashboard) broadcastLocked(name string, v any) {
	if len(d.clients) == 0 {
		return
	}
	data := eventBytes(name, v)
	for ch := range d.clients {
		select {
		case ch <- data:
		default:
			delete(d.clients, ch)
			close(ch)
		}
	}
}

// publish 合并增量供重连读取，在线客户端仅接收本次变化。
func (d *dashboard) publish(p workspacePacket) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p.Delta != "" {
		d.latest.appendDelta(p.Selected, p.Delta)
		d.broadcastLocked("delta", object{"id": p.Selected, "delta": p.Delta})
	} else {
		d.latest = p
		d.broadcastLocked("workspace", p)
	}
}

// events 注册订阅并在同一锁内取得初始工作区，避免丢失增量。
func (d *dashboard) events(out http.ResponseWriter, r *http.Request) {
	// 页面可以立即打开，首帧等待真实数据，避免空快照覆盖上次选择。
	if d.ready != nil {
		select {
		case <-d.ready:
		case <-r.Context().Done():
			return
		}
	}
	h := out.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	ch := make(chan []byte, 32)
	d.mu.Lock()
	d.clients[ch] = true
	initial := eventBytes("workspace", d.latest)
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.clients, ch); d.mu.Unlock() }()
	ctrl := http.NewResponseController(out)
	send := func(b []byte) bool {
		_ = ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := out.Write(b)
		return err == nil && ctrl.Flush() == nil
	}
	if !send(initial) || !send(eventBytes("desktop", d.app.snapshot(desktopRequest{}))) {
		return
	}
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-ch:
			if !ok || !send(b) {
				return
			}
		case <-tick.C:
			if !send([]byte(": ping\n\n")) {
				return
			}
		}
	}
}

// matches 使用固定时间比较验证会话。
func (d *dashboard) matches(token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(d.sessionToken)) == 1
}

// chatImage 仅允许读取当前会话的图片，分页时按会话和图片编号查询落盘引用。
func (d *dashboard) chatImage(ctx context.Context, id string) string {
	d.mu.Lock()
	db, selected := d.history, d.latest.Selected
	var messages []chatMessage
	var follows []followEntry
	var paged *chatSession
	for _, s := range d.latest.Chats {
		if s.ID == selected {
			messages, follows = s.Messages, s.Follows
			if s.HistoryKey != "" {
				paged = &s
			}
			break
		}
	}
	d.mu.Unlock()
	if paged != nil && db != nil {
		var url string
		if db.QueryRowContext(ctx, `SELECT i.url FROM chat_images i JOIN sessions s ON s.id=i.session_id WHERE i.session_id=? AND i.id=? AND s.project=? AND s.dir=?`, selected, id, paged.Project, paged.historyDir).Scan(&url) == nil {
			return url
		}
	}
	for n := 0; n < len(messages)+len(follows); n++ {
		var m chatImages
		if n < len(messages) {
			m = messages[n].chatImages
		} else {
			m = follows[n-len(messages)].chatImages
		}
		for i, key := range m.ImageIDs {
			if key != id {
				continue
			}
			if i < len(m.images) {
				return m.images[i]
			}
			var url string
			if db != nil && db.QueryRowContext(ctx, "SELECT url FROM chat_images WHERE session_id=? AND id=?", selected, id).Scan(&url) == nil {
				return url
			}
			return ""
		}
	}
	return ""
}

// ServeHTTP 统一验证主机、来源和会话，再分发静态资源与本地接口。
func (d *dashboard) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	h := out.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Type", "application/json; charset=utf-8")
	fail := func(code int, msg string) {
		out.WriteHeader(code)
		_ = json.NewEncoder(out).Encode(object{"error": msg})
	}
	host := "127.0.0.1:" + d.port
	local := "localhost:" + d.port
	origins := r.Header.Values("Origin")
	if r.Host != host && r.Host != local || len(origins) > 1 || len(origins) == 1 && origins[0] != "http://"+host && origins[0] != "http://"+local {
		fail(403, "来源无效")
		return
	}
	path := r.URL.Path
	if path == "/" && r.Method == "GET" && d.matches(r.URL.Query().Get("token")) {
		http.SetCookie(out, &http.Cookie{Name: "devdeck_session", Value: d.sessionToken, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		h.Del("Content-Type")
		http.Redirect(out, r, "/", http.StatusFound)
		return
	}
	cookie, e := r.Cookie("devdeck_session")
	if (e != nil || !d.matches(cookie.Value)) && !d.matches(r.Header.Get("X-DevDeck-Token")) {
		if path == "/" {
			h.Set("Content-Type", "text/html; charset=utf-8")
			out.WriteHeader(401)
			io.WriteString(out, "请按 Ctrl+Alt+D 重新打开 DevDeck。")
		} else {
			fail(401, "会话已失效")
		}
		return
	}
	if path == "/api/chat-preview" && r.Method == "GET" {
		if !d.serveChatPreview(out, r) {
			fail(404, "图片已失效或不可访问")
		}
		return
	}
	if path == "/api/chat-image" && r.Method == "GET" {
		head, data, _ := strings.Cut(d.chatImage(r.Context(), r.URL.Query().Get("id")), ",")
		if head != "data:image/png;base64" && head != "data:image/jpeg;base64" {
			fail(404, "图片不可用")
			return
		}
		h.Set("Content-Type", strings.TrimSuffix(strings.TrimPrefix(head, "data:"), ";base64"))
		io.Copy(out, base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
		return
	}
	switch path {
	case "/", "/ui.js", "/ui.css", "/mascot.png", "/wallpaper.jpg", "/events":
		if r.Method != "GET" {
			fail(405, "请求方法无效")
			return
		}
		if path == "/events" {
			d.events(out, r)
			return
		}
		d.serveAsset(out, path)
		return
	}
	limit := int64(8 << 20)
	if r.URL.Path == "/api/command" {
		limit = 24 << 20
	}
	r.Body = http.MaxBytesReader(out, r.Body, limit)
	v, err := d.api(r)
	if err != nil {
		fail(400, err.Error())
		return
	}
	_ = json.NewEncoder(out).Encode(v)
}

var loopbackURL = regexp.MustCompile(`^http://(?:localhost|127\.0\.0\.1):([1-9][0-9]{0,4})$`)

// decodeBody 拒绝截断、空值及多段请求体。
func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	if dec.Decode(&v) != nil || v == nil || dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("请求格式无效")
	}
	return nil
}

// api 将会话命令与串行桌面操作分离，避免阻塞审批和流式输出。
func (d *dashboard) api(r *http.Request) (any, error) {
	ok := object{"ok": true}
	if r.Method == "GET" {
		switch r.URL.Path {
		case "/api/chat/history":
			return d.historyPage(r)
		case "/api/settings":
			return settingsResponse(), nil
		case "/api/diagnostic-report":
			d.app.mu.Lock()
			count := len(d.app.projects)
			d.app.mu.Unlock()
			d.mu.Lock()
			defer d.mu.Unlock()
			return buildDiagnosticReport(currentSettings(), count, len(d.latest.Chats), d.latest.MissingCLI), nil
		case "/api/git/statuses":
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			d.app.mu.Lock()
			projects := d.app.projects
			d.app.mu.Unlock()
			result := map[string]gitRemoteStatus{}
			for _, p := range projects {
				if ctx.Err() == nil {
					result[p.ID] = readGitQuickStatus(ctx, p.Dir)
				} else {
					result[p.ID] = gitRemoteStatus{}
				}
			}
			return result, nil
		case "/api/files/list", "/api/files/read", "/api/files/path", "/api/git/status", "/api/git/worktrees", "/api/git/pr":
			return d.projectResource(r)
		}
		return d.projectGET(r)
	}
	if r.Method != "POST" {
		return nil, fmt.Errorf("请求方法无效")
	}
	switch r.URL.Path {
	case "/api/git/commit-suggest", "/api/git/worktrees", "/api/git/op", "/api/git/conflict", "/api/git/pr", "/api/projects/open-file", "/api/projects/reveal-file":
		return d.projectResource(r)
	case "/api/chat/open-local", "/api/chat/reveal-local":
		var q struct{ Path string }
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		// 定位文件只选中目标，即使是程序也不执行。
		if r.URL.Path == "/api/chat/reveal-local" {
			path, err := chatLocalPath(q.Path)
			if err != nil {
				return nil, err
			}
			return ok, revealLocalFile(path)
		}
		return ok, openChatLocalFile(q.Path)
	case "/api/command", "/api/privacy/cleanup":
		var q chatCommand
		if r.URL.Path == "/api/privacy/cleanup" {
			var cleanup struct{ Target string }
			if err := decodeBody(r, &cleanup); err != nil {
				return nil, err
			}
			switch cleanup.Target {
			case "archived":
				q.Action = "pruneArchived"
			default:
				return nil, fmt.Errorf("未知清理目标")
			}
		} else if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		select {
		case d.window.commands <- q:
			return ok, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-d.window.done:
			return nil, fmt.Errorf("工作台已关闭")
		}
	case "/api/open-url":
		var q struct{ URL string }
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		m := loopbackURL.FindStringSubmatch(q.URL)
		if m == nil {
			return nil, fmt.Errorf("仅允许本地 HTTP 端口")
		}
		if _, err := strconv.ParseUint(m[1], 10, 16); err != nil {
			return nil, fmt.Errorf("端口无效")
		}
		return ok, openURL(q.URL)
	case "/api/dialog/instance":
		var q struct {
			Kind, Name string
			WithRole   bool
		}
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		var chosen agentProfile
		if q.Kind == "export" {
			d.mu.Lock()
			for _, p := range d.latest.Configs {
				if p.Name == q.Name {
					chosen = p
					break
				}
			}
			d.mu.Unlock()
			if chosen.Name == "" {
				return nil, fmt.Errorf("实例已被移除")
			}
		}
		res := make(chan profilePath, 1)
		select {
		case profileDialogs <- profileDialogRequest{q.Kind, res}:
			w.PostMessage(wnd, profileDialogMsg, 0, 0)
		default:
			return nil, fmt.Errorf("选择器繁忙")
		}
		select {
		case reply := <-res:
			if reply.err != nil {
				return nil, reply.err
			}
			return finishDialog(q.Kind, reply.path, chosen, q.WithRole), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	case "/api/dialog/folders":
		var q struct {
			Title string
			Multi bool
		}
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		res := make(chan []string, 1)
		select {
		case folders <- folderRequest{q.Title, q.Multi, res}:
			w.PostMessage(wnd, folderMsg, 0, 0)
		default:
			return nil, fmt.Errorf("目录选择器繁忙")
		}
		select {
		case dirs := <-res:
			return object{"dirs": append([]string{}, dirs...)}, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	d.ops.Lock()
	defer d.ops.Unlock()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.URL.Path == "/api/settings" {
		return d.saveSettings(r)
	}
	if r.URL.Path != "/api/desktop" {
		return d.projectPOST(r)
	}
	var q desktopRequest
	if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	if q.Slot > 4 {
		return nil, fmt.Errorf("未知终端编号")
	}
	group := d.shells
	if q.Slot > 0 {
		index := q.Slot - 1
		if d.extraShells[index] == nil {
			d.extraShells[index] = terminalSet{}
		}
		group = d.extraShells[index]
	}
	var err error
	switch q.Op {
	case "redact":
		return object{"text": redactExcerpt(q.Text)}, nil
	case "input", "stopShell", "endShell", "clearShell":
		err = group.command(d.app, q)
	default:
		err = d.app.desktopAction(q)
	}
	if err != nil {
		return nil, err
	}
	s := d.app.snapshot(q)
	s.Slot = q.Slot
	s.WorktreeDir = q.WorktreeDir
	s.ShellSeq = q.ShellSeq
	group.snapshot(d.app, q.Console, s)
	if q.Op == "theme" {
		d.refresh(true)
	}
	return s, nil
}

// refresh 广播不含日志和终端内容的任务状态并回收失效终端。
func (d *dashboard) refresh(workspace bool) {
	if workspace && d.app == deck {
		deck.mu.Lock()
		updateWorkbenchLocked("", false)
		deck.mu.Unlock()
	}
	s := d.app.snapshot(desktopRequest{})
	d.shells.snapshot(d.app, "", s)
	for _, group := range d.extraShells {
		group.snapshot(d.app, "", s)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broadcastLocked("desktop", s)
}

// shellOptions 避免每次桌面采样都搜索系统路径。
var shellOptions = sync.OnceValue(detectShellOptions)

// settingsResponse 返回配置与本机能力。
func settingsResponse() object {
	return object{"settings": currentSettings(), "autostartSupported": true, "shells": shellOptions()}
}

// saveSettings 串行保存配置，写盘失败时恢复原启动选项。
func (d *dashboard) saveSettings(r *http.Request) (any, error) {
	defaults := defaultGlobalSettings()
	input := &defaults
	if err := decodeBody(r, &input); err != nil {
		return nil, err
	}
	if input == nil {
		return nil, fmt.Errorf("设置必须为对象")
	}
	s, err := normalizeSettings(*input)
	if err != nil {
		return nil, err
	}
	old := currentSettings()
	changed := old.General.Autostart != s.General.Autostart
	var exe string
	if changed {
		exe, err = os.Executable()
		if err != nil {
			return nil, err
		}
		if err = syncWindowsAutostart(s.General.Autostart, exe); err != nil {
			return nil, err
		}
	}
	s, err = saveGlobalSettings(filepath.Join(filepath.Dir(d.app.file), "settings.json"), s)
	if err != nil {
		if changed {
			err = errors.Join(err, syncWindowsAutostart(old.General.Autostart, exe))
		}
		return nil, err
	}
	storeSettings(s)
	syncShellTheme(desktopDark.Load())
	d.refresh(true)
	return settingsResponse(), nil
}

// projectResource 仅使用已保存的项目根目录访问文件和仓库。
func (d *dashboard) projectResource(r *http.Request) (any, error) {
	var q struct {
		Project, Path, Op, TargetDir, Branch, Title, Body, Base, WorktreeDir string
		Stamp                                                                string
		Result                                                               *string
		Resolution                                                           *treeResolution
		Line                                                                 int
		NewBranch, Draft                                                     bool
	}
	if r.Method == "GET" {
		q.Project = r.URL.Query().Get("project")
		q.Path = r.URL.Query().Get("path")
		q.WorktreeDir = r.URL.Query().Get("worktreeDir")
	} else if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	p, err := d.findProject(q.Project)
	if err != nil {
		return nil, err
	}
	if !validDir(p.Dir) {
		return nil, fmt.Errorf("项目目录不可用")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if q.WorktreeDir != "" && r.URL.Path != "/api/git/worktrees" {
		p.Dir, err = registeredWorktree(p.Dir, q.WorktreeDir)
		if err != nil {
			return nil, err
		}
	}
	switch r.URL.Path {
	case "/api/files/list":
		rows, err := listProjectDir(p.Dir, q.Path)
		if err == nil {
			markProjectFileStatus(ctx, filepath.Join(p.Dir, q.Path), rows)
		}
		return rows, err
	case "/api/files/read":
		return readProjectFilePreview(p.Dir, projectLinkPath(p.Dir, q.Path))
	case "/api/files/path":
		path, err := projectFilePath(p, projectLinkPath(p.Dir, q.Path))
		return object{"Path": path}, err
	case "/api/projects/reveal-file":
		return object{"ok": true}, revealProjectFile(p, projectLinkPath(p.Dir, q.Path))
	case "/api/projects/open-file":
		return object{"ok": true}, openFileAtLine(p, projectLinkPath(p.Dir, q.Path), q.Line)
	case "/api/git/status":
		return readGitQuickStatus(ctx, p.Dir), nil
	case "/api/git/worktrees":
		if r.Method == "GET" {
			return listGitWorktrees(ctx, p.Dir)
		}
		switch q.Op {
		case "preview":
			return previewParallel(ctx, p.Dir, q.TargetDir, q.Resolution)
		case "create":
			return createGitWorktree(ctx, p.Dir, q.TargetDir, q.Branch, q.NewBranch)
		case "remove":
			return object{"ok": true}, removeGitWorktree(ctx, p.Dir, q.TargetDir)
		}
	case "/api/git/commit-suggest":
		return suggestCommit(ctx, p.Dir)
	case "/api/git/conflict":
		return gitConflict(ctx, p.Dir, q.Path, q.Stamp, q.Result)
	case "/api/git/op":
		output, err := applyGitBatchOrRemote(ctx, p.Dir, q.Op, q.Path)
		if err != nil {
			return nil, err
		}
		return object{"output": output, "status": readGitQuickStatus(ctx, p.Dir)}, nil
	case "/api/git/pr":
		if r.Method == "GET" {
			return readGitPRStatus(ctx, p.Dir), nil
		}
		return createGitPR(ctx, p.Dir, q.Title, q.Body, q.Base, q.Draft)
	}
	return nil, fmt.Errorf("不支持的项目操作")
}
