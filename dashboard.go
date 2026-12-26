package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	w "github.com/lxn/win"
)

type object = map[string]any
type dashboard struct {
	remote             remoteServer
	remoteChanges      map[chan struct{}]bool
	port, sessionToken string
	app                *App
	window             *workbenchWindow
	cfgMu              sync.Mutex
	shellMu            sync.Mutex
	shells             terminalSet
	extraShells        [4]terminalSet
	mu                 sync.Mutex
	latest             workspacePacket
	ready              <-chan struct{}
	history            *sql.DB
	clients            map[chan []byte]bool
	pendingNotices     []hostNotice
	dirtyPending       atomic.Bool
	browser            *browserBridge
	browserMCP         *browserMCPServer
}

// startDashboard 将本地监听器与唯一的会话循环绑定到主进程生命周期。
func startDashboard() (func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var secret [32]byte
	rand.Read(secret[:])
	var mcpSecret [32]byte
	rand.Read(mcpSecret[:])
	mcpToken := hex.EncodeToString(mcpSecret[:])
	win := &workbenchWindow{make(chan chatCommand, 32), make(chan workspacePacket, 1), make(chan struct{})}
	// 工作台接通后立即后台加载模型，复用菜单请求的去重逻辑。
	win.commands <- chatCommand{Action: "models"}
	d := &dashboard{port: strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), sessionToken: hex.EncodeToString(secret[:]), app: deck, window: win, shells: terminalSet{}, clients: map[chan []byte]bool{}}
	d.browser = newBrowserBridge("http://"+ln.Addr().String()+"/", d.broadcastEvent)
	d.browserMCP = newBrowserMCPServer(d.browser, mcpToken)
	registerBrowserRuntime(d.browser, "http://"+ln.Addr().String()+"/api/browser-mcp", mcpToken, d.app)
	registerHostNoticeSink(d.publishHostNotice)
	d.app.SetDirtyCallback(d.notifyDirty)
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
			once.Do(func() {
				close(ready)
				go d.remote.restoreOnStartup(d)
			})
		}
	}()
	srv := &http.Server{Handler: d, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			warn(err)
		}
	}()
	return func() {
		d.remote.close()
		registerHostNoticeSink(nil)
		unregisterBrowserRuntime(d.browser)
		srv.Close()
		closeShellWindow()
		d.app.SetDirtyCallback(nil)
		d.cfgMu.Lock()
		defer d.cfgMu.Unlock()
		closeWorkbench()
		stopAllManagedJobs()
		d.shellMu.Lock()
		d.shells.closeAll()
		for _, group := range d.extraShells {
			group.closeAll()
		}
		d.shellMu.Unlock()
		<-win.done
		<-loopDone
	}, nil
}

// eventBytes 将单行 JSON 编码为 SSE 帧。
func eventBytes(name string, v any) []byte {
	var buf bytes.Buffer
	if delta, ok := v.(chatDelta); ok {
		buf.Grow(len(delta.Delta) + 64)
	}
	buf.WriteString("event: " + name + "\ndata: ")
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		buf.WriteByte('\n')
	}
	buf.WriteByte('\n')
	return buf.Bytes()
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

// broadcastEvent 持锁向所有在线 SSE 客户端广播自定义事件。
func (d *dashboard) broadcastEvent(name string, v any) {
	d.mu.Lock()
	d.broadcastLocked(name, v)
	d.mu.Unlock()
}

// publishHostNotice 推送宿主提示到工作台；尚无在线客户端时暂存，供首次连接立即展示。
func (d *dashboard) publishHostNotice(n hostNotice) bool {
	if strings.TrimSpace(n.Message) == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.clients) > 0 {
		d.broadcastLocked("host-notice", n)
		return true
	}
	for _, existing := range d.pendingNotices {
		if existing == n {
			return true
		}
	}
	if len(d.pendingNotices) >= 8 {
		d.pendingNotices = d.pendingNotices[1:]
	}
	d.pendingNotices = append(d.pendingNotices, n)
	return true
}

// notifyDirty 合并短时间内的进程状态变动，通过 /events 推送轻量 desktop-dirty 信号。
func (d *dashboard) notifyDirty() {
	if !d.dirtyPending.CompareAndSwap(false, true) {
		return
	}
	time.AfterFunc(80*time.Millisecond, func() {
		d.dirtyPending.Store(false)
		d.mu.Lock()
		d.broadcastLocked("desktop-dirty", object{"at": time.Now().UnixMilli()})
		d.mu.Unlock()
	})
}

type chatDelta struct {
	Delta string `json:"delta"`
	ID    int    `json:"id"`
}

func (d *dashboard) publishDeltaLocked(id int, delta string) {
	d.latest.appendDelta(id, delta)
	d.broadcastLocked("delta", chatDelta{Delta: delta, ID: id})
}

// publish 合并增量供重连读取，在线客户端仅接收本次变化。
func (d *dashboard) publish(p workspacePacket) {
	d.mu.Lock()
	for ch := range d.remoteChanges {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	defer d.mu.Unlock()
	if p.Delta != "" {
		d.publishDeltaLocked(p.Selected, p.Delta)
		for id, delta := range p.otherDeltas {
			d.publishDeltaLocked(id, delta)
		}
	} else {
		d.latest = p
		d.broadcastLocked("workspace", p)
	}
}

func eventSender(out http.ResponseWriter) func([]byte) bool {
	h := out.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	ctrl := http.NewResponseController(out)
	return func(b []byte) bool {
		_ = ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := out.Write(b)
		return err == nil && ctrl.Flush() == nil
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
	send := eventSender(out)
	ch := make(chan []byte, 32)
	d.mu.Lock()
	d.clients[ch] = true
	initial := eventBytes("workspace", d.latest)
	pending := d.pendingNotices
	d.pendingNotices = nil
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.clients, ch); d.mu.Unlock() }()
	restorePending := func(from int) {
		if from >= len(pending) {
			return
		}
		d.mu.Lock()
		d.pendingNotices = append(append([]hostNotice(nil), pending[from:]...), d.pendingNotices...)
		d.mu.Unlock()
	}
	if !send(initial) || !send(eventBytes("desktop", d.app.snapshot(desktopRequest{}))) {
		restorePending(0)
		return
	}
	if d.browser != nil && !send(eventBytes("browser", d.browser.state())) {
		restorePending(0)
		return
	}
	for i, n := range pending {
		if !send(eventBytes("host-notice", n)) {
			restorePending(i)
			return
		}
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

// parseLogStreamTasks 解析 tasks 参数，支持单个/多个任务编号或 all 聚合流。
func parseLogStreamTasks(raw string) ([]string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "all") {
		return nil, true
	}
	var ids []string
	for part := range strings.SplitSeq(raw, ",") {
		if id := strings.TrimSpace(part); id != "" {
			if strings.EqualFold(id, "all") {
				return nil, true
			}
			ids = append(ids, id)
		}
	}
	return ids, len(ids) == 0
}

// serveLogStream 以 120ms 合帧 SSE 增量推送结构化日志，不争抢任何业务写锁。
func (d *dashboard) serveLogStream(out http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	taskIDs, all := parseLogStreamTasks(q.Get("tasks"))
	since, _ := strconv.ParseUint(strings.TrimSpace(q.Get("since")), 10, 64)
	prev := q.Get("prev") == "1" || strings.EqualFold(q.Get("prev"), "true")

	send := eventSender(out)

	var sub *logSubscriber
	if !prev {
		var unsub func()
		sub, unsub = d.app.SubscribeLogs(taskIDs, all)
		defer unsub()
	}

	entries, hasPrev, truncated, lastID, highWater, hasMore := d.app.logEntriesSnapshotBounded(taskIDs, all, since, prev)
	if !prev {
		if since > 0 {
			for _, id := range sub.takeResetsUpTo(highWater) {
				if !send(eventBytes("log-reset", object{"taskId": id})) {
					return
				}
			}
		} else {
			sub.discardResetsUpTo(highWater)
		}
	}
	if entries == nil {
		entries = []LogEntry{}
	}
	if !send(eventBytes("log-snapshot", object{
		"entries":   entries,
		"hasPrev":   hasPrev,
		"truncated": truncated,
		"lastId":    lastID,
	})) {
		return
	}

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	// 历史快照只保留心跳，nil 通道不会唤醒订阅循环。
	var subCh <-chan struct{}
	if sub != nil {
		subCh = sub.ch
	}
	var flushTimer *time.Timer
	var flushCh <-chan time.Time
	armFlush := func() {
		if flushTimer == nil {
			flushTimer = time.NewTimer(120 * time.Millisecond)
			flushCh = flushTimer.C
		}
		// 合帧窗口激活期间暂挂订阅监听，避免高频日志写入空转唤醒 SSE 协程。
		subCh = nil
	}
	defer func() {
		if flushTimer != nil {
			flushTimer.Stop()
		}
	}()
	if sub != nil && hasMore {
		armFlush()
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-subCh:
			armFlush()
		case <-flushCh:
			flushTimer = nil
			flushCh = nil
			select {
			case <-sub.ch:
			default:
			}
			subCh = sub.ch
			for _, id := range sub.takeResets() {
				if !send(eventBytes("log-reset", object{"taskId": id})) {
					return
				}
			}
			batch, _, _, nextID, _, more := d.app.logEntriesSnapshotBounded(taskIDs, all, lastID, false)
			if len(batch) > 0 {
				lastID = nextID
				if !send(eventBytes("log-append", object{
					"entries": batch,
					"lastId":  lastID,
				})) {
					return
				}
			}
			if more {
				armFlush()
			}
		case <-ping.C:
			if !send([]byte(": ping\n\n")) {
				return
			}
		}
	}
}

// serveLogExport 导出指定任务当前或上次运行的纯文本日志文件。
func (d *dashboard) serveLogExport(out http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	taskID := strings.TrimSpace(q.Get("task"))
	prev := q.Get("prev") == "1" || strings.EqualFold(q.Get("prev"), "true")
	name, content, ok := d.app.ExportLogs(taskID, prev)
	if !ok {
		out.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(out).Encode(object{"error": "暂无可导出的日志"})
		return
	}
	h := out.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, _ = io.WriteString(out, content)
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

// ServeHTTP 统一验证主机、来源和会话，再分发静态资源、日志流与本地接口。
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
	if path == "/api/browser-mcp" {
		if d.browserMCP == nil {
			fail(503, "内置浏览器 MCP 服务未就绪")
			return
		}
		d.browserMCP.ServeHTTP(out, r)
		return
	}
	if path == "/" && r.Method == "GET" && d.matches(r.URL.Query().Get("token")) {
		http.SetCookie(out, &http.Cookie{Name: "orvix_session", Value: d.sessionToken, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		h.Del("Content-Type")
		http.Redirect(out, r, "/", http.StatusFound)
		return
	}
	cookie, e := r.Cookie("orvix_session")
	if (e != nil || !d.matches(cookie.Value)) && !d.matches(r.Header.Get("X-Orvix-Token")) {
		if path == "/" {
			h.Set("Content-Type", "text/html; charset=utf-8")
			out.WriteHeader(401)
			io.WriteString(out, "请按 Ctrl+Alt+D 重新打开 Orvix。")
		} else {
			fail(401, "会话已失效")
		}
		return
	}
	if path == "/api/logs/stream" {
		if r.Method != "GET" {
			fail(405, "请求方法无效")
			return
		}
		d.serveLogStream(out, r)
		return
	}
	if path == "/api/logs/export" {
		if r.Method != "GET" {
			fail(405, "请求方法无效")
			return
		}
		d.serveLogExport(out, r)
		return
	}
	if path == "/api/projects/env-file" {
		d.handleProjectEnvFile(out, r)
		return
	}
	if path == "/api/projects/reorder" {
		r.Body = http.MaxBytesReader(out, r.Body, 1<<20)
		d.cfgMu.Lock()
		defer d.cfgMu.Unlock()
		d.handleProjectReorder(out, r)
		return
	}
	if path == "/api/agy-children" && r.Method == "GET" {
		id, _ := strconv.Atoi(r.URL.Query().Get("session"))
		d.mu.Lock()
		var parent, profile string
		for _, s := range d.latest.Chats {
			if id > 0 && s.ID == id && s.Lead == "Antigravity" {
				parent, profile = s.agySession, s.AgyProfile
				break
			}
		}
		d.mu.Unlock()
		home := agyProfileHome(filepath.Dir(d.app.file), profile)
		children := agyChildren(home, parent, r.URL.Query().Get("child"))
		_ = json.NewEncoder(out).Encode(children)
		return
	}
	if path == "/api/chat-demo" && r.Method == "GET" {
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		if !d.serveChatPreview(out, r) {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			out.WriteHeader(http.StatusNotFound)
			io.WriteString(out, "无法预览，请检查文件是否存在、位于当前会话目录或临时目录内，且不超过 12 MiB。")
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
	case "/", "/heic.js", "/ui.js", "/ui.css", "/mascot.png", "/wallpaper.jpg", "/events":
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
	if r.URL.Path == "/api/command" || r.URL.Path == "/api/prompts" {
		// 图片采用 Base64，另为文本附件的 JSON 转义和命令字段留出空间。
		limit = maxEncodedImages + 52<<20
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

// collectShellSlotsLocked 汇总当前项目在 5 个槽位上的活跃终端元数据，供前端恢复标签页状态。
func (d *dashboard) collectShellSlotsLocked(projectID, worktreeDir string) []shellSlotMeta {
	if projectID == "" {
		return nil
	}
	var slots []shellSlotMeta
	if m, ok := d.shells.slotMeta(projectID, worktreeDir, 0); ok {
		slots = append(slots, m)
	}
	for i, group := range d.extraShells {
		if m, ok := group.slotMeta(projectID, worktreeDir, uint8(i+1)); ok {
			slots = append(slots, m)
		}
	}
	return slots
}

// handleDesktop 按操作粒度分锁处理桌面任务与终端请求，避免慢操作阻塞只读同步与日志查看。
func (d *dashboard) handleDesktop(r *http.Request) (any, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	var q desktopRequest
	if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	if q.Slot > 4 {
		return nil, fmt.Errorf("未知终端编号")
	}
	if q.Op == "redact" {
		return object{"text": redactExcerpt(q.Text)}, nil
	}

	var err error
	switch q.Op {
	case "input", "stopShell", "endShell", "clearShell":
		d.shellMu.Lock()
		group := d.shells
		if q.Slot > 0 {
			idx := q.Slot - 1
			if d.extraShells[idx] == nil {
				d.extraShells[idx] = terminalSet{}
			}
			group = d.extraShells[idx]
		}
		err = group.command(d.app, q)
		d.shellMu.Unlock()
	case "start":
		// 启动带依赖服务时在锁外等待上游就绪，仅在单个进程启停瞬时持任务锁，避免阻塞停止/清空。
		err = d.app.desktopActionContext(r.Context(), q)
	case "stop", "restart", "clear", "appendLog":
		if q.Task != "" {
			mu := d.app.taskLock(q.Task)
			mu.Lock()
			err = d.app.desktopActionContext(r.Context(), q)
			mu.Unlock()
		} else {
			err = d.app.desktopActionContext(r.Context(), q)
		}
	case "favoriteService", "unfavoriteService", "theme":
		d.cfgMu.Lock()
		err = d.app.desktopActionContext(r.Context(), q)
		d.cfgMu.Unlock()
	default:
		err = d.app.desktopActionContext(r.Context(), q)
	}
	if err != nil {
		return nil, err
	}

	s := d.app.snapshot(q)
	s.Slot = q.Slot
	s.WorktreeDir = q.WorktreeDir
	s.ShellSeq = q.ShellSeq

	d.shellMu.Lock()
	group := d.shells
	if q.Slot > 0 {
		idx := q.Slot - 1
		if d.extraShells[idx] == nil {
			d.extraShells[idx] = terminalSet{}
		}
		group = d.extraShells[idx]
	}
	group.snapshot(d.app, q.Console, s)
	slotProject := q.Console
	if slotProject == "" {
		slotProject = q.Project
	}
	s.ShellSlots = d.collectShellSlotsLocked(slotProject, q.WorktreeDir)
	d.shellMu.Unlock()

	if q.Op == "theme" {
		d.refresh(true)
	}
	return s, nil
}

// api 将会话命令、细粒度桌面操作与配置写操作分离，避免全局锁互相阻塞。
func (d *dashboard) api(r *http.Request) (any, error) {
	if r.URL.Path == "/api/remote" {
		return d.remote.manage(d, r)
	}
	if r.URL.Path == "/api/automations" && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		return d.automations(r)
	}
	if r.URL.Path == "/api/prompts" && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		return d.promptStash(r)
	}
	if r.URL.Path == "/api/plan" && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		return d.projectPlan(r)
	}
	ok := object{"ok": true}
	if r.Method == "GET" {
		switch r.URL.Path {
		case "/api/chat/history":
			return d.historyPage(r)
		case "/api/browser/state":
			if d.browser == nil {
				return browserSnapshotState{Tabs: []browserTabState{}}, nil
			}
			return d.browser.state(), nil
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
	case "/api/desktop":
		return d.handleDesktop(r)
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
		return ok, openChatLocalFile(r.Context(), q.Path)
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
		if q.Action == "cancelTreeSetup" {
			if cancel, ok := treeCancels.Load(treeSend{q.ID, q.SendID}); ok {
				cancel.(context.CancelFunc)()
			}
			return ok, nil
		}
		if q.Action == "applyTree" {
			q.treeReply = make(chan treeApplyResult, 1)
		}
		select {
		case d.window.commands <- q:
			if q.treeReply != nil {
				select {
				case result := <-q.treeReply:
					return result, result.err
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-d.window.done:
					return nil, fmt.Errorf("工作台已关闭")
				}
			}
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
	case "/api/browser/action":
		return d.handleBrowserAction(r)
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
		path, err := requestAgentDialog(r.Context(), q.Kind)
		if err != nil {
			return nil, err
		}
		return finishDialog(q.Kind, path, chosen, q.WithRole), nil
	case "/api/settings/open-data-dir":
		dir, err := filepath.Abs(filepath.Dir(d.app.file))
		if err != nil {
			return nil, fmt.Errorf("解析配置目录失败：%w", err)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, fmt.Errorf("准备配置目录失败：%w", err)
		}
		return ok, openDirInExplorer(dir)
	case "/api/dialog/folders":
		var q struct {
			Title string
			Multi bool
		}
		if err := decodeBody(r, &q); err != nil {
			return nil, err
		}
		dirs, err := requestFolders(r.Context(), q.Title, q.Multi)
		if err != nil {
			return nil, err
		}
		return object{"dirs": append([]string{}, dirs...)}, nil
	}
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.URL.Path == "/api/settings" {
		return d.saveSettings(r)
	}
	return d.projectPOST(r)
}

// refresh 广播不含日志和终端内容的任务状态并回收失效终端。
func (d *dashboard) refresh(workspace bool) {
	if workspace && d.app == deck {
		deck.mu.Lock()
		updateWorkbenchLocked("", false)
		deck.mu.Unlock()
	}
	s := d.app.snapshot(desktopRequest{})
	d.shellMu.Lock()
	d.shells.snapshot(d.app, "", s)
	for _, group := range d.extraShells {
		group.snapshot(d.app, "", s)
	}
	d.shellMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broadcastLocked("desktop", s)
}

// shellOptions 避免每次桌面采样都搜索系统路径。
var shellOptions = sync.OnceValue(detectShellOptions)

// settingsResponse 返回配置与本机能力。
func settingsResponse() object {
	list, _ := availableOpeners()
	return object{"settings": currentSettings(), "autostartSupported": true, "shells": shellOptions(), "openers": list}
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
	if wnd != 0 && snipKeys(old) != snipKeys(s) {
		w.PostMessage(wnd, snipSettingsMsg, 0, 0)
	}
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
	timeout := 30 * time.Second
	if r.URL.Path == "/api/git/worktrees" {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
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
