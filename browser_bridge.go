package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// browserMCPConfig 保存单轮对话透传给外部 CLI 的内置浏览器 MCP 连接参数，绝不写入日志或磁盘历史。
type browserMCPConfig struct {
	SecretOnly  bool
	URL         string
	Token       string
	ServiceURLs []string
}

// browserExecutor 抽象内置浏览器调用通道，便于主进程连接 --ui-shell 与单元测试注入模拟实现。
type browserExecutor interface {
	call(ctx context.Context, req browserShellReq) (json.RawMessage, error)
	state() browserSnapshotState
	saveScreenshot(base64PNG string) (string, error)
	forbiddenOrigin() string
}

// browserBridge 在主进程内管理与 --ui-shell 的双向浏览器 RPC、状态缓存与截图落盘。
type browserBridge struct {
	mu            sync.Mutex
	seq           uint64
	pending       map[uint64]chan shellOutbound
	latest        browserSnapshotState
	origin        string
	screenshotDir string
	shotSeq       atomic.Uint64
	onEvent       func(name string, payload any)
	sendFn        func(shellDirective) error
}

var (
	browserRuntimeMu sync.RWMutex
	browserRuntime   *browserBridge
	browserMCPURL    string
	browserMCPSecret string
	browserMCPApp    *App
)

// newBrowserBridge 初始化主进程侧内置浏览器桥接实例。
func newBrowserBridge(origin string, onEvent func(name string, payload any)) *browserBridge {
	return &browserBridge{
		pending:       make(map[uint64]chan shellOutbound),
		latest:        browserSnapshotState{Tabs: []browserTabState{}},
		origin:        origin,
		screenshotDir: filepath.Join(os.TempDir(), "devdeck-browser"),
		onEvent:       onEvent,
		sendFn:        sendShellDirective,
	}
}

// sendShellDirective 向当前运行的 --ui-shell 子进程写入控制帧。
func sendShellDirective(d shellDirective) error {
	shellHostMu.Lock()
	p := activeProc
	shellHostMu.Unlock()
	if p == nil {
		return fmt.Errorf("内置浏览器仅在 DevDeck 桌面窗口中可用，请先打开 DevDeck 窗口")
	}
	return p.send(d)
}

// registerBrowserRuntime 绑定当前运行中的仪表盘桥接与本地 MCP 端点。
func registerBrowserRuntime(b *browserBridge, mcpURL, token string, app *App) {
	browserRuntimeMu.Lock()
	browserRuntime = b
	browserMCPURL = mcpURL
	browserMCPSecret = token
	browserMCPApp = app
	browserRuntimeMu.Unlock()
}

// unregisterBrowserRuntime 在仪表盘停止时解绑内置浏览器桥接。
func unregisterBrowserRuntime(b *browserBridge) {
	browserRuntimeMu.Lock()
	if browserRuntime == b {
		browserRuntime = nil
		browserMCPURL = ""
		browserMCPSecret = ""
		browserMCPApp = nil
	}
	browserRuntimeMu.Unlock()
}

// handleBrowserShellLine 将 --ui-shell 标准输出行交给当前主进程桥接实例。
func handleBrowserShellLine(line []byte) {
	browserRuntimeMu.RLock()
	b := browserRuntime
	browserRuntimeMu.RUnlock()
	if b != nil {
		b.handleShellFrame(line)
	}
}

// notifyBrowserShellClosed 在 --ui-shell 意外退出或关闭时立即唤醒所有等待中的浏览器请求。
func notifyBrowserShellClosed() {
	browserRuntimeMu.RLock()
	b := browserRuntime
	browserRuntimeMu.RUnlock()
	if b != nil {
		b.onShellClosed()
	}
}

// currentBrowserMCP 返回当前项目可用的内置浏览器 MCP 连接参数与正在运行的本地服务地址。
func currentBrowserMCP(projectID string) *browserMCPConfig {
	browserRuntimeMu.RLock()
	url := browserMCPURL
	token := browserMCPSecret
	app := browserMCPApp
	browserRuntimeMu.RUnlock()
	if url == "" || token == "" {
		return nil
	}
	cfg := &browserMCPConfig{URL: url, Token: token}
	if app != nil && projectID != "" && projectID != standaloneChat {
		snap := app.snapshot(desktopRequest{})
		seen := map[int]bool{}
		for _, task := range snap.Tasks[projectID] {
			if task.Info.PID == 0 {
				continue
			}
			for _, port := range task.Info.Ports {
				if port > 0 && !seen[port] {
					seen[port] = true
					cfg.ServiceURLs = append(cfg.ServiceURLs, fmt.Sprintf("http://localhost:%d (%s)", port, task.Name))
				}
			}
		}
	}
	return cfg
}

// setBrowserAgentOverlay 更新预览浏览器中的 Agent 调试浮动状态条，轮次结束时负责清理。
func setBrowserAgentOverlay(active bool, label string) {
	browserRuntimeMu.RLock()
	b := browserRuntime
	browserRuntimeMu.RUnlock()
	if b == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = b.call(ctx, browserShellReq{Op: "setAgentState", Active: active, Label: label})
}

func (b *browserBridge) forbiddenOrigin() string {
	return b.origin
}

func (b *browserBridge) state() browserSnapshotState {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.latest
	out.Tabs = append([]browserTabState(nil), b.latest.Tabs...)
	return out
}

// call 向 --ui-shell 发送单次浏览器操作并等待结果或上下文超时。
func (b *browserBridge) call(ctx context.Context, req browserShellReq) (json.RawMessage, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan shellOutbound, 1)
	b.mu.Lock()
	b.seq++
	id := b.seq
	b.pending[id] = ch
	sendFn := b.sendFn
	b.mu.Unlock()

	cleanup := func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}

	if err := sendFn(shellDirective{Op: "browser", ID: id, Payload: payload}); err != nil {
		cleanup()
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	select {
	case <-ctx.Done():
		cleanup()
		return nil, fmt.Errorf("内置浏览器操作超时：%w", ctx.Err())
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("内置浏览器窗口已关闭")
		}
		if resp.Error != "" {
			return nil, fmt.Errorf("%s", resp.Error)
		}
		return resp.Result, nil
	}
}

// handleShellFrame 解析 --ui-shell 回传的 RPC 响应与异步事件。
func (b *browserBridge) handleShellFrame(line []byte) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" || trimmed[0] != '{' {
		return
	}
	var msg shellOutbound
	if json.Unmarshal([]byte(trimmed), &msg) != nil {
		return
	}
	switch msg.Kind {
	case "resp":
		b.mu.Lock()
		ch := b.pending[msg.ID]
		delete(b.pending, msg.ID)
		b.mu.Unlock()
		if ch != nil {
			ch <- msg
			close(ch)
		}
	case "event":
		switch msg.Event {
		case "state":
			var st browserSnapshotState
			if json.Unmarshal(msg.Result, &st) == nil {
				if st.Tabs == nil {
					st.Tabs = []browserTabState{}
				}
				b.mu.Lock()
				b.latest = st
				cb := b.onEvent
				b.mu.Unlock()
				if cb != nil {
					cb("browser", st)
				}
			}
		case "picked":
			var el browserPickedElement
			if json.Unmarshal(msg.Result, &el) == nil && !el.Cancelled {
				b.mu.Lock()
				cb := b.onEvent
				b.mu.Unlock()
				if cb != nil {
					cb("browser-picked", el)
				}
			}
		}
	}
}

func (b *browserBridge) onShellClosed() {
	b.mu.Lock()
	for id, ch := range b.pending {
		delete(b.pending, id)
		close(ch)
	}
	b.latest = browserSnapshotState{Tabs: []browserTabState{}}
	cb := b.onEvent
	b.mu.Unlock()
	if cb != nil {
		cb("browser", browserSnapshotState{Tabs: []browserTabState{}})
	}
}

// saveScreenshot 将内置浏览器截屏保存到系统临时目录，供聊天区 /api/chat-preview 预览并限制总量。
func (b *browserBridge) saveScreenshot(base64PNG string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64PNG))
	if err != nil || len(data) < 8 {
		return "", fmt.Errorf("截图数据无效")
	}
	if len(data) > 12<<20 {
		return "", fmt.Errorf("截图文件超过 12 MiB 限制")
	}
	if err := os.MkdirAll(b.screenshotDir, 0700); err != nil {
		return "", fmt.Errorf("创建截图临时目录失败：%w", err)
	}
	seq := b.shotSeq.Add(1)
	name := fmt.Sprintf("shot-%d-%d.png", time.Now().UnixMilli(), seq)
	path := filepath.Join(b.screenshotDir, name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		return "", fmt.Errorf("写入截图文件失败：%w", err)
	}
	b.pruneScreenshots(40)
	return path, nil
}

func (b *browserBridge) pruneScreenshots(keep int) {
	entries, err := os.ReadDir(b.screenshotDir)
	if err != nil || len(entries) <= keep {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	var list []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".png") {
			continue
		}
		if info, err := e.Info(); err == nil {
			list = append(list, item{name: e.Name(), mod: info.ModTime()})
		}
	}
	if len(list) <= keep {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.Before(list[j].mod) })
	for _, old := range list[:len(list)-keep] {
		_ = os.Remove(filepath.Join(b.screenshotDir, old.name))
	}
}

// handleBrowserAction 处理前端内置浏览器工具栏的操作请求（导航、标签、拾取、日志与一键截图）。
func (d *dashboard) handleBrowserAction(r *http.Request) (any, error) {
	if d.browser == nil {
		return nil, fmt.Errorf("内置浏览器未就绪")
	}
	var q struct {
		Op         string `json:"op"`
		TabID      string `json:"tabId"`
		URL        string `json:"url"`
		NewTab     bool   `json:"newTab"`
		OnlyErrors bool   `json:"onlyErrors"`
		Clear      bool   `json:"clear"`
		FullPage   bool   `json:"fullPage"`
	}
	if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	switch q.Op {
	case "openExternal":
		clean, err := validateBrowserURL(q.URL, "")
		if err != nil || clean == "about:blank" {
			return nil, fmt.Errorf("请输入有效的 http 或 https 网址")
		}
		return object{"ok": true}, openURL(clean)
	case "screenshot":
		raw, err := d.browser.call(r.Context(), browserShellReq{Op: "screenshot", TabID: q.TabID, FullPage: q.FullPage})
		if err != nil {
			return nil, err
		}
		var shot struct {
			Data  string `json:"data"`
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
			return nil, fmt.Errorf("截图返回无效数据")
		}
		savedPath, err := d.browser.saveScreenshot(shot.Data)
		if err != nil {
			return nil, err
		}
		return object{
			"dataUrl": "data:image/png;base64," + shot.Data,
			"path":    savedPath,
			"url":     shot.URL,
			"title":   shot.Title,
		}, nil
	case "openPane", "closePane", "open", "navigate", "newTab", "selectTab", "closeTab",
		"back", "forward", "reload", "stop", "devtools", "startPicker", "stopPicker", "logs", "clearLogs", "status":
		req := browserShellReq{
			Op:         q.Op,
			TabID:      q.TabID,
			URL:        q.URL,
			NewTab:     q.NewTab,
			OnlyErrors: q.OnlyErrors,
			Clear:      q.Clear,
		}
		if q.Op == "open" || q.Op == "navigate" || (q.Op == "newTab" && strings.TrimSpace(q.URL) != "") {
			clean, err := validateBrowserURL(q.URL, d.browser.forbiddenOrigin())
			if err != nil {
				return nil, err
			}
			req.URL = clean
		}
		raw, err := d.browser.call(r.Context(), req)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return d.browser.state(), nil
		}
		var parsed any
		if json.Unmarshal(raw, &parsed) != nil {
			return d.browser.state(), nil
		}
		return parsed, nil
	default:
		return nil, fmt.Errorf("不支持的内置浏览器操作")
	}
}
