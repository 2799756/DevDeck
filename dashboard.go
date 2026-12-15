package main

import (
	"bytes"

	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	w "github.com/lxn/win"
)

type object = map[string]any
type dashboard struct {
	draftMu            sync.Mutex
	port, sessionToken string
	app                *App
	window             *workbenchWindow
	ops                sync.Mutex
	shells             terminalSet
	extraShells        [2]terminalSet
	mu                 sync.Mutex
	latest             workspacePacket
	clients            map[chan []byte]bool
}

// startDashboard 将本地监听器与唯一的会话循环绑定到托盘生命周期。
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
	go func() {
		defer close(loopDone)
		store, e := loadChats(filepath.Join(dir, "agent-sessions.json"))
		runWorkspaceLoop(store, e, updates, func() (*workbenchWindow, error) { return win, nil }, nil)
	}()
	ready := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(win.done)
		for p := range win.packets {
			d.publish(p)
			once.Do(func() { close(ready) })
		}
	}()
	<-ready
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
		http.Redirect(out, r, "/", 302)
		return
	}
	cookie, e := r.Cookie("devdeck_session")
	if (e != nil || !d.matches(cookie.Value)) && !d.matches(r.Header.Get("X-DevDeck-Token")) {
		if path == "/" {
			h.Set("Content-Type", "text/html; charset=utf-8")
			out.WriteHeader(401)
			io.WriteString(out, "请从系统托盘或按 Ctrl+Alt+D 重新打开 DevDeck。")
		} else {
			fail(401, "会话已失效")
		}
		return
	}
	if path == "/" || path == "/ui.js" || path == "/events" {
		if r.Method != "GET" {
			fail(405, "请求方法无效")
			return
		}
		if path == "/events" {
			d.events(out, r)
			return
		}
		js, err := workbenchFiles.ReadFile("workbench/assets/ui.js")
		if err != nil {
			fail(500, "缺少工作台资源")
			return
		}
		if path == "/ui.js" {
			h.Set("Content-Type", "application/javascript; charset=utf-8")
			out.Write(js)
			return
		}
		html, err := workbenchFiles.ReadFile("workbench/assets/index.html")
		if err != nil {
			fail(500, "缺少工作台页面")
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		out.Write(bytes.Replace(html, []byte("/*BUNDLE*/"), js, 1))
		return
	}
	r.Body = http.MaxBytesReader(out, r.Body, 8<<20)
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
		return d.projectGET(r)
	}
	if r.Method != "POST" {
		return nil, fmt.Errorf("请求方法无效")
	}
	switch r.URL.Path {
	case "/api/drafts":
		var q struct {
			Op, Project, Text string
			ID                int
		}
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		return d.draftAPI(q.Op, q.Project, q.ID, q.Text)
	case "/api/command":
		var q chatCommand
		if err := decodeBody(r, &q); err != nil {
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
	if r.URL.Path != "/api/desktop" {
		return d.projectPOST(r)
	}
	var q desktopRequest
	if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	if q.Slot > 2 {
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
	case "input", "endShell":
		err = group.command(d.app, q)
	default:
		err = d.app.desktopAction(q)
	}
	if err != nil {
		return nil, err
	}
	s := d.app.snapshot(q)
	s.Slot = q.Slot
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
