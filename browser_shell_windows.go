//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
)

const (
	shellBrowserMsg   = 0x802b
	maxBrowserTabs    = 8
	maxBrowserLogs    = 200
	defaultBrowserW   = 1280
	defaultBrowserH   = 800
	previewBrowserArg = "--disable-extensions --disable-sync --disable-component-update " +
		"--disable-default-apps --disable-translate " +
		"--disable-features=msEdgeSmartScreen,Translate,OptimizationHints,MediaRouter"
)

// browserTabState 描述单个内置浏览器标签页的公开状态。
type browserTabState struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	Loading      bool   `json:"loading"`
	CanGoBack    bool   `json:"canGoBack"`
	CanGoForward bool   `json:"canGoForward"`
}

// browserConsoleEntry 记录内置浏览器标签页的控制台日志或未捕获异常。
type browserConsoleEntry struct {
	Level string `json:"level"`
	Text  string `json:"text"`
	URL   string `json:"url,omitempty"`
	Line  int    `json:"line,omitempty"`
	At    int64  `json:"at"`
}

// browserNetworkEntry 记录内置浏览器标签页的网络请求与失败状态。
type browserNetworkEntry struct {
	ID         string `json:"id,omitempty"`
	Method     string `json:"method"`
	URL        string `json:"url"`
	Status     int    `json:"status"`
	StatusText string `json:"statusText,omitempty"`
	MimeType   string `json:"mimeType,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	ErrorText  string `json:"errorText,omitempty"`
	Failed     bool   `json:"failed"`
	At         int64  `json:"at"`
}

// browserPickedElement 描述用户在内置浏览器中点选的页面元素上下文。
type browserPickedElement struct {
	URL       string  `json:"url"`
	Tag       string  `json:"tag"`
	Selector  string  `json:"selector"`
	Role      string  `json:"role,omitempty"`
	Text      string  `json:"text,omitempty"`
	HTML      string  `json:"html,omitempty"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Width     float64 `json:"width"`
	Height    float64 `json:"height"`
	Cancelled bool    `json:"cancelled,omitempty"`
}

// browserSnapshotState 汇总推送给主进程与前端的内置浏览器状态。
type browserSnapshotState struct {
	Open          bool              `json:"open"`
	Tabs          []browserTabState `json:"tabs"`
	ActiveTabID   string            `json:"activeTabId"`
	AgentBusy     bool              `json:"agentBusy"`
	AgentLabel    string            `json:"agentLabel,omitempty"`
	PickerActive  bool              `json:"pickerActive"`
	ConsoleErrors int               `json:"consoleErrors"`
	NetworkErrors int               `json:"networkErrors"`
}

// shellOutbound 是 --ui-shell 通过标准输出发回主进程的响应或异步事件。
type shellOutbound struct {
	Kind   string          `json:"kind"` // "resp" | "event"
	ID     uint64          `json:"id,omitempty"`
	Event  string          `json:"event,omitempty"` // "state" | "picked"
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// browserShellReq 承载主进程发往 --ui-shell 的浏览器操作参数。
type browserShellReq struct {
	Op          string  `json:"op"`
	TabID       string  `json:"tabId,omitempty"`
	URL         string  `json:"url,omitempty"`
	NewTab      bool    `json:"newTab,omitempty"`
	Ref         string  `json:"ref,omitempty"`
	Selector    string  `json:"selector,omitempty"`
	X           float64 `json:"x,omitempty"`
	Y           float64 `json:"y,omitempty"`
	HasXY       bool    `json:"hasXY,omitempty"`
	DoubleClick bool    `json:"doubleClick,omitempty"`
	RightClick  bool    `json:"rightClick,omitempty"`
	Text        string  `json:"text,omitempty"`
	Clear       bool    `json:"clear,omitempty"`
	Submit      bool    `json:"submit,omitempty"`
	Key         string  `json:"key,omitempty"`
	Direction   string  `json:"direction,omitempty"`
	DeltaX      float64 `json:"deltaX,omitempty"`
	DeltaY      float64 `json:"deltaY,omitempty"`
	FullPage    bool    `json:"fullPage,omitempty"`
	Expression  string  `json:"expression,omitempty"`
	OnlyErrors  bool    `json:"onlyErrors,omitempty"`
	Active      bool    `json:"active,omitempty"`
	Label       string  `json:"label,omitempty"`
	Method      string  `json:"method,omitempty"`
	ParamsJSON  string  `json:"paramsJson,omitempty"`
	Visible     bool    `json:"visible,omitempty"`
	Left        int32   `json:"left,omitempty"`
	Top         int32   `json:"top,omitempty"`
	Right       int32   `json:"right,omitempty"`
	Bottom      int32   `json:"bottom,omitempty"`
	PaneOpen    bool    `json:"paneOpen,omitempty"`
}

var (
	shellStdoutMu sync.Mutex
	// previewEnvVtbl 等 COM 回调表在子进程内仅初始化一次，避免重复分配回调槽位。
	browserVtblOnce   sync.Once
	browserEnvVtbl    [4]uintptr
	browserCtrlVtbl   [4]uintptr
	browserNavBegVtbl [4]uintptr
	browserNavEndVtbl [4]uintptr
	browserSrcVtbl    [4]uintptr
	browserTitleVtbl  [4]uintptr
	browserNewWinVtbl [4]uintptr
	browserCDPCallTbl [4]uintptr
	browserCDPEvtTbl  [4]uintptr
)

// writeShellOutbound 以单行 JSON 向主进程写入响应或状态事件。
func writeShellOutbound(msg shellOutbound) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	shellStdoutMu.Lock()
	_, _ = os.Stdout.Write(append(raw, '\n'))
	shellStdoutMu.Unlock()
}

// validateBrowserURL 规范化内置浏览器地址，拦截危险协议及当前宿主机工作台自身端口。
func validateBrowserURL(raw, forbiddenOrigin string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("请输入网址")
	}
	if strings.EqualFold(s, "about:blank") {
		return "about:blank", nil
	}
	if !strings.Contains(s, "://") {
		lower := strings.ToLower(s)
		if strings.HasPrefix(lower, "localhost") || strings.HasPrefix(lower, "127.0.0.1") || strings.HasPrefix(lower, "[::1]") || strings.HasPrefix(lower, ":") {
			if strings.HasPrefix(s, ":") {
				s = "http://127.0.0.1" + s
			} else {
				s = "http://" + s
			}
		} else if strings.Contains(s, ":") && !strings.ContainsAny(s, " /") {
			return "", fmt.Errorf("仅支持 http 或 https 网址")
		} else {
			s = "https://" + s
		}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("仅支持有效的 http 或 https 网址")
	}
	if forbiddenOrigin != "" {
		if f, err := url.Parse(forbiddenOrigin); err == nil && f.Port() != "" {
			if strings.EqualFold(u.Scheme, f.Scheme) && u.Port() == f.Port() && isLoopbackHost(u.Hostname()) && isLoopbackHost(f.Hostname()) {
				return "", fmt.Errorf("出于安全限制，内置浏览器不能打开当前运行中的 DevDeck 工作台自身端口")
			}
		}
	}
	return u.String(), nil
}

// browserComHandler 统一封装绑定到 browserShell 的 COM 回调对象。
type browserComHandler struct {
	vtbl   *[4]uintptr
	shell  *browserShell
	tab    *browserTab
	callID uint64
	event  string
	pinner runtime.Pinner
}

// pin 固定回调对象内存地址，供 COM 异步回传期间安全持有。
func (h *browserComHandler) pin() *browserComHandler {
	h.pinner.Pin(h)
	return h
}

// unpin 释放回调对象的内存固定。
func (h *browserComHandler) unpin() {
	h.pinner.Unpin()
}

type browserPendingOp struct {
	id  uint64
	req browserShellReq
	fn  func()
}

type browserPendingCDP struct {
	handler *browserComHandler
	done    func(hr int32, resultJSON string)
}

type browserTab struct {
	id           string
	shell        *browserShell
	controller   *shellComObj
	controller2  *shellComObj
	webview      *shellComObj
	url          string
	title        string
	loading      bool
	canGoBack    bool
	canGoForward bool
	ready        bool
	closing      bool
	pendingURL   string
	navWaiters   []func(error)
	readyWaiters []func(error)

	handlers  []*browserComHandler
	receivers []*shellComObj

	consoleLogs []browserConsoleEntry
	networkLogs []browserNetworkEntry
	pendingReq  map[string]browserNetworkEntry
}

// browserShell 管理 --ui-shell 内嵌的独立 WebView2 多标签浏览器与 CDP 调试引擎。
type browserShell struct {
	ui            *uiShell
	hostHWND      w.HWND
	env           *shellComObj
	envLoading    bool
	envHandler    *browserComHandler
	envWaiters    []func(error)
	savedEnvArgs  string
	hasSavedEnv   bool
	tabs          []*browserTab
	activeTabID   string
	nextTabSeq    int
	nextCallSeq   uint64
	cdpCalls      map[uint64]*browserPendingCDP
	paneOpen      bool
	layoutVisible bool
	layoutRect    w.RECT
	hostHidden    bool
	offscreen     bool
	agentBusy     bool
	agentLabel    string
	pickerActive  bool
	queueMu       sync.Mutex
	queue         []browserPendingOp
}

// newBrowserShell 在无边框壳窗口上创建独立子容器，用于承载右侧内嵌 WebView2 浏览器。
func newBrowserShell(ui *uiShell) *browserShell {
	initBrowserVtbls()
	b := &browserShell{
		ui:       ui,
		cdpCalls: make(map[uint64]*browserPendingCDP),
	}
	inst := w.GetModuleHandle(nil)
	clsName := u("DevDeck.BrowserHost.01")
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: clsName,
		LpfnWndProc:   syscall.NewCallback(browserHostWndProc),
		HCursor:       w.LoadCursor(0, w.MAKEINTRESOURCE(32512)),
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	w.RegisterClassEx(&cls)
	b.hostHWND = w.CreateWindowEx(
		0, clsName, u(""),
		w.WS_CHILD|w.WS_CLIPCHILDREN,
		0, 0, defaultBrowserW, defaultBrowserH,
		ui.hwnd, 0, inst, nil,
	)
	return b
}

func browserHostWndProc(h w.HWND, msg uint32, a uintptr, b unsafe.Pointer) uintptr {
	switch msg {
	case w.WM_ERASEBKGND:
		if currentShell != nil && a != 0 {
			var rc w.RECT
			w.GetClientRect(h, &rc)
			col := uintptr(currentShell.backgroundGray()) * 0x010101
			brush, _, _ := procCreateSolidBrushSh.Call(col)
			if brush != 0 {
				procFillRectShell.Call(a, uintptr(unsafe.Pointer(&rc)), brush)
				w.DeleteObject(w.HGDIOBJ(brush))
				return 1
			}
		}
	}
	return w.DefWindowProc(h, msg, a, uintptr(b))
}

func initBrowserVtbls() {
	browserVtblOnce.Do(func() {
		qi := syscall.NewCallback(func(this *browserComHandler, riid uintptr, ppv **browserComHandler) uintptr {
			if ppv != nil {
				*ppv = this
			}
			return 0
		})
		ref := syscall.NewCallback(func(this *browserComHandler) uintptr { return 1 })
		browserEnvVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserEnvCompleted)}
		browserCtrlVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserCtrlCompleted)}
		browserNavBegVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserNavStarting)}
		browserNavEndVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserNavCompleted)}
		browserSrcVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserSourceChanged)}
		browserTitleVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserTitleChanged)}
		browserNewWinVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserNewWindow)}
		browserCDPCallTbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserCDPCompleted)}
		browserCDPEvtTbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onBrowserCDPEvent)}
	})
}

// enqueue 将来自主进程管道或前端桥接的浏览器请求投递到 Win32 STA UI 线程执行。
func (b *browserShell) enqueue(id uint64, req browserShellReq) {
	if b == nil || b.ui == nil || b.ui.hwnd == 0 {
		if id != 0 {
			writeShellOutbound(shellOutbound{Kind: "resp", ID: id, Error: "内置浏览器宿主未就绪"})
		}
		return
	}
	b.queueMu.Lock()
	b.queue = append(b.queue, browserPendingOp{id: id, req: req})
	b.queueMu.Unlock()
	w.PostMessage(b.ui.hwnd, shellBrowserMsg, 0, 0)
}

// postUI 将任意闭包安全投递回 Win32 STA UI 线程执行，避免后台定时器跨线程调用 COM。
func (b *browserShell) postUI(fn func()) {
	if b == nil || b.ui == nil || b.ui.hwnd == 0 || fn == nil {
		return
	}
	b.queueMu.Lock()
	b.queue = append(b.queue, browserPendingOp{fn: fn})
	b.queueMu.Unlock()
	w.PostMessage(b.ui.hwnd, shellBrowserMsg, 0, 0)
}

// drainQueue 在 STA UI 线程依次处理所有排队的浏览器操作。
func (b *browserShell) drainQueue() {
	if b == nil {
		return
	}
	b.queueMu.Lock()
	ops := b.queue
	b.queue = nil
	b.queueMu.Unlock()
	for _, op := range ops {
		if op.fn != nil {
			op.fn()
			continue
		}
		b.handleOp(op.id, op.req)
	}
}

// respond 向主进程返回单次浏览器 RPC 结果。
func (b *browserShell) respond(id uint64, res any, err error) {
	if id == 0 {
		return
	}
	msg := shellOutbound{Kind: "resp", ID: id}
	if err != nil {
		msg.Error = err.Error()
	} else if res != nil {
		raw, mErr := json.Marshal(res)
		if mErr != nil {
			msg.Error = mErr.Error()
		} else {
			msg.Result = raw
		}
	}
	writeShellOutbound(msg)
}

// snapshot 构造当前内置浏览器的完整公开状态快照。
func (b *browserShell) snapshot() browserSnapshotState {
	st := browserSnapshotState{
		Open:         b.paneOpen,
		Tabs:         make([]browserTabState, 0, len(b.tabs)),
		ActiveTabID:  b.activeTabID,
		AgentBusy:    b.agentBusy,
		AgentLabel:   b.agentLabel,
		PickerActive: b.pickerActive,
	}
	for _, tab := range b.tabs {
		st.Tabs = append(st.Tabs, browserTabState{
			ID:           tab.id,
			URL:          tab.url,
			Title:        tab.title,
			Loading:      tab.loading,
			CanGoBack:    tab.canGoBack,
			CanGoForward: tab.canGoForward,
		})
		if tab.id == b.activeTabID {
			for _, c := range tab.consoleLogs {
				if c.Level == "error" {
					st.ConsoleErrors++
				}
			}
			for _, n := range tab.networkLogs {
				if n.Failed {
					st.NetworkErrors++
				}
			}
		}
	}
	return st
}

// emitState 异步向主进程广播最新的浏览器标签和调试状态。
func (b *browserShell) emitState() {
	raw, err := json.Marshal(b.snapshot())
	if err != nil {
		return
	}
	writeShellOutbound(shellOutbound{Kind: "event", Event: "state", Result: raw})
}

// emitPicked 向主进程上报用户在内置浏览器中点选的页面元素。
func (b *browserShell) emitPicked(el browserPickedElement) {
	raw, err := json.Marshal(el)
	if err != nil {
		return
	}
	writeShellOutbound(shellOutbound{Kind: "event", Event: "picked", Result: raw})
}

// ensureEnv 惰性初始化使用独立数据目录的预览 WebView2 环境。
func (b *browserShell) ensureEnv(done func(error)) {
	if b.env != nil {
		done(nil)
		return
	}
	b.envWaiters = append(b.envWaiters, done)
	if b.envLoading {
		return
	}
	if b.ui.createEnvProc == 0 || b.ui.cacheDir == "" {
		b.finishEnv(fmt.Errorf("WebView2 环境入口未初始化"))
		return
	}
	b.envLoading = true
	b.savedEnvArgs, b.hasSavedEnv = os.LookupEnv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", previewBrowserArg)
	dataDir := filepath.Join(b.ui.cacheDir, "DevDeck", "WebView2Browser")
	b.envHandler = (&browserComHandler{vtbl: &browserEnvVtbl, shell: b}).pin()
	hr, _, _ := syscall.SyscallN(b.ui.createEnvProc, 1, 0, uintptr(unsafe.Pointer(u(dataDir))), 0, uintptr(unsafe.Pointer(b.envHandler)))
	if int32(hr) < 0 {
		b.restoreEnvArgs()
		b.finishEnv(fmt.Errorf("创建内置浏览器环境失败: 0x%x", uint32(hr)))
	}
}

func (b *browserShell) restoreEnvArgs() {
	if b.hasSavedEnv {
		_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", b.savedEnvArgs)
	} else {
		_ = os.Unsetenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")
	}
}

func (b *browserShell) finishEnv(err error) {
	b.envLoading = false
	waiters := b.envWaiters
	b.envWaiters = nil
	for _, fn := range waiters {
		fn(err)
	}
}

func onBrowserEnvCompleted(this *browserComHandler, hr uintptr, env *shellComObj) uintptr {
	b := this.shell
	b.restoreEnvArgs()
	if int32(hr) < 0 || env == nil {
		b.finishEnv(fmt.Errorf("初始化内置浏览器环境失败: 0x%x", uint32(hr)))
		return 0
	}
	syscall.SyscallN(env.vtbl[1], uintptr(unsafe.Pointer(env))) // AddRef
	b.env = env
	b.finishEnv(nil)
	return 0
}

// findTab 按编号查找标签页，未指定时返回当前活动标签页。
func (b *browserShell) findTab(id string) *browserTab {
	if id == "" {
		id = b.activeTabID
	}
	for _, tab := range b.tabs {
		if tab.id == id {
			return tab
		}
	}
	return nil
}

// createTab 创建新的 WebView2 浏览器标签页，并在控制器就绪后回调。
func (b *browserShell) createTab(initialURL string, done func(*browserTab, error)) {
	if len(b.tabs) >= maxBrowserTabs {
		done(nil, fmt.Errorf("最多同时打开 %d 个内置浏览器标签页", maxBrowserTabs))
		return
	}
	b.ensureEnv(func(err error) {
		if err != nil {
			done(nil, err)
			return
		}
		b.nextTabSeq++
		tab := &browserTab{
			id:         fmt.Sprintf("tab-%d", b.nextTabSeq),
			shell:      b,
			title:      "新标签页",
			url:        initialURL,
			pendingURL: initialURL,
			pendingReq: make(map[string]browserNetworkEntry),
		}
		tab.readyWaiters = append(tab.readyWaiters, func(e error) {
			done(tab, e)
		})
		b.tabs = append(b.tabs, tab)
		b.activeTabID = tab.id
		h := (&browserComHandler{vtbl: &browserCtrlVtbl, shell: b, tab: tab}).pin()
		tab.handlers = append(tab.handlers, h)
		r, _, _ := syscall.SyscallN(b.env.vtbl[3], uintptr(unsafe.Pointer(b.env)), uintptr(b.hostHWND), uintptr(unsafe.Pointer(h)))
		if int32(r) < 0 {
			b.removeTabRef(tab.id)
			tab.finishReady(fmt.Errorf("创建浏览器标签页失败: 0x%x", uint32(r)))
			return
		}
		b.emitState()
	})
}

func (tab *browserTab) finishReady(err error) {
	if err == nil {
		tab.ready = true
	}
	waiters := tab.readyWaiters
	tab.readyWaiters = nil
	for _, fn := range waiters {
		fn(err)
	}
}

func (tab *browserTab) finishNav(err error) {
	waiters := tab.navWaiters
	tab.navWaiters = nil
	for _, fn := range waiters {
		fn(err)
	}
}

func onBrowserCtrlCompleted(this *browserComHandler, hr uintptr, ctrl *shellComObj) uintptr {
	b := this.shell
	tab := this.tab
	if tab == nil || tab.closing {
		if ctrl != nil {
			syscall.SyscallN(ctrl.vtbl[24], uintptr(unsafe.Pointer(ctrl)))
		}
		return 0
	}
	if int32(hr) < 0 || ctrl == nil {
		b.removeTabRef(tab.id)
		tab.finishReady(fmt.Errorf("初始化浏览器标签页失败: 0x%x", uint32(hr)))
		b.emitState()
		return 0
	}
	ctrlPtr := uintptr(unsafe.Pointer(ctrl))
	syscall.SyscallN(ctrl.vtbl[1], ctrlPtr) // AddRef
	tab.controller = ctrl

	var ctrl2 *shellComObj
	r, _, _ := syscall.SyscallN(ctrl.vtbl[0], ctrlPtr, uintptr(unsafe.Pointer(&iidController2)), uintptr(unsafe.Pointer(&ctrl2)))
	if int32(r) >= 0 && ctrl2 != nil {
		tab.controller2 = ctrl2
		tab.applyTheme()
	}

	var wv *shellComObj
	r, _, _ = syscall.SyscallN(ctrl.vtbl[25], ctrlPtr, uintptr(unsafe.Pointer(&wv)))
	if int32(r) < 0 || wv == nil {
		tab.closeCOM()
		b.removeTabRef(tab.id)
		tab.finishReady(fmt.Errorf("无法获取内置浏览器 WebView 实例"))
		b.emitState()
		return 0
	}
	wvPtr := uintptr(unsafe.Pointer(wv))
	syscall.SyscallN(wv.vtbl[1], wvPtr) // AddRef
	tab.webview = wv

	// 调试预览页保留开发者工具与默认右键菜单，并禁用 WebMessage 通道避免页面误判为桌面主壳。
	var st *shellComObj
	r, _, _ = syscall.SyscallN(wv.vtbl[3], wvPtr, uintptr(unsafe.Pointer(&st)))
	if int32(r) >= 0 && st != nil {
		stPtr := uintptr(unsafe.Pointer(st))
		syscall.SyscallN(st.vtbl[6], stPtr, 0)  // put_IsWebMessageEnabled(false)
		syscall.SyscallN(st.vtbl[10], stPtr, 0) // put_IsStatusBarEnabled(false)
		syscall.SyscallN(st.vtbl[12], stPtr, 1) // put_AreDevToolsEnabled(true)
		syscall.SyscallN(st.vtbl[14], stPtr, 1) // put_AreDefaultContextMenusEnabled(true)
		syscall.SyscallN(st.vtbl[2], stPtr)     // Release
	}

	var tok uint64
	reg := func(vtbl *[4]uintptr, slot int) {
		h := (&browserComHandler{vtbl: vtbl, shell: b, tab: tab}).pin()
		tab.handlers = append(tab.handlers, h)
		syscall.SyscallN(wv.vtbl[slot], wvPtr, uintptr(unsafe.Pointer(h)), uintptr(unsafe.Pointer(&tok)))
	}
	reg(&browserNavBegVtbl, 7)  // AddNavigationStarting
	reg(&browserSrcVtbl, 11)    // AddSourceChanged
	reg(&browserNavEndVtbl, 15) // AddNavigationCompleted
	reg(&browserNewWinVtbl, 44) // AddNewWindowRequested
	reg(&browserTitleVtbl, 46)  // AddDocumentTitleChanged

	tab.attachCDPObservers()
	b.syncLayout()

	if tab.pendingURL != "" && tab.pendingURL != "about:blank" {
		target := tab.pendingURL
		tab.pendingURL = ""
		tab.loading = true
		syscall.SyscallN(wv.vtbl[5], wvPtr, uintptr(unsafe.Pointer(u(target))))
	}
	tab.finishReady(nil)
	b.emitState()
	return 0
}

// attachCDPObservers 订阅标签页的 Console、异常、Network 和元素拾取绑定事件。
func (tab *browserTab) attachCDPObservers() {
	if tab.webview == nil {
		return
	}
	wvPtr := uintptr(unsafe.Pointer(tab.webview))
	events := []string{
		"Runtime.consoleAPICalled",
		"Runtime.exceptionThrown",
		"Log.entryAdded",
		"Network.requestWillBeSent",
		"Network.responseReceived",
		"Network.loadingFailed",
		"Runtime.bindingCalled",
	}
	for _, ev := range events {
		var recv *shellComObj
		r, _, _ := syscall.SyscallN(tab.webview.vtbl[42], wvPtr, uintptr(unsafe.Pointer(u(ev))), uintptr(unsafe.Pointer(&recv)))
		if int32(r) < 0 || recv == nil {
			continue
		}
		tab.receivers = append(tab.receivers, recv)
		h := (&browserComHandler{vtbl: &browserCDPEvtTbl, shell: tab.shell, tab: tab, event: ev}).pin()
		tab.handlers = append(tab.handlers, h)
		var tok uint64
		syscall.SyscallN(recv.vtbl[3], uintptr(unsafe.Pointer(recv)), uintptr(unsafe.Pointer(h)), uintptr(unsafe.Pointer(&tok)))
	}
	tab.callCDP("Runtime.enable", "{}", nil)
	tab.callCDP("Log.enable", "{}", nil)
	tab.callCDP("Network.enable", "{}", nil)
	tab.callCDP("Page.enable", "{}", nil)
	tab.callCDP("Runtime.addBinding", `{"name":"__devdeckPick"}`, nil)
}

// callCDP 在当前标签页上异步调用 WebView2 原生 Chrome DevTools Protocol 方法。
func (tab *browserTab) callCDP(method, paramsJSON string, done func(hr int32, resultJSON string)) {
	if tab == nil || tab.webview == nil || tab.closing {
		if done != nil {
			done(-1, "")
		}
		return
	}
	if paramsJSON == "" {
		paramsJSON = "{}"
	}
	b := tab.shell
	b.nextCallSeq++
	callID := b.nextCallSeq
	h := (&browserComHandler{vtbl: &browserCDPCallTbl, shell: b, tab: tab, callID: callID}).pin()
	b.cdpCalls[callID] = &browserPendingCDP{handler: h, done: done}
	r, _, _ := syscall.SyscallN(
		tab.webview.vtbl[36], // CallDevToolsProtocolMethod
		uintptr(unsafe.Pointer(tab.webview)),
		uintptr(unsafe.Pointer(u(method))),
		uintptr(unsafe.Pointer(u(paramsJSON))),
		uintptr(unsafe.Pointer(h)),
	)
	if int32(r) < 0 {
		delete(b.cdpCalls, callID)
		h.unpin()
		if done != nil {
			done(int32(r), "")
		}
	}
}

func onBrowserCDPCompleted(this *browserComHandler, hr uintptr, resPtr *uint16) uintptr {
	b := this.shell
	pending := b.cdpCalls[this.callID]
	delete(b.cdpCalls, this.callID)
	this.unpin()
	if pending == nil || pending.done == nil {
		return 0
	}
	res := ""
	if resPtr != nil {
		res = windows.UTF16PtrToString(resPtr)
	}
	pending.done(int32(hr), res)
	return 0
}

func onBrowserCDPEvent(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	tab := this.tab
	if tab == nil || tab.closing || args == nil {
		return 0
	}
	var jsonPtr *uint16
	syscall.SyscallN(args.vtbl[3], uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&jsonPtr)))
	if jsonPtr == nil {
		return 0
	}
	raw := windows.UTF16PtrToString(jsonPtr)
	windows.CoTaskMemFree(unsafe.Pointer(jsonPtr))
	tab.handleCDPEvent(this.event, raw)
	return 0
}

// handleCDPEvent 解析控制台日志、网络状态和用户元素拾取回调，保持有界队列。
func (tab *browserTab) handleCDPEvent(event, raw string) {
	now := time.Now().UnixMilli()
	switch event {
	case "Runtime.consoleAPICalled":
		var p struct {
			Type string `json:"type"`
			Args []struct {
				Type        string `json:"type"`
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"args"`
			StackTrace *struct {
				CallFrames []struct {
					URL        string `json:"url"`
					LineNumber int    `json:"lineNumber"`
				} `json:"callFrames"`
			} `json:"stackTrace"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			return
		}
		parts := make([]string, 0, len(p.Args))
		for _, a := range p.Args {
			switch {
			case a.Value != nil:
				if s, ok := a.Value.(string); ok {
					parts = append(parts, s)
				} else if b, err := json.Marshal(a.Value); err == nil {
					parts = append(parts, string(b))
				}
			case a.Description != "":
				parts = append(parts, a.Description)
			default:
				parts = append(parts, a.Type)
			}
		}
		level := strings.ToLower(p.Type)
		if level == "warning" {
			level = "warn"
		} else if level == "assert" {
			level = "error"
		}
		entry := browserConsoleEntry{Level: level, Text: activityText(strings.Join(parts, " "), 1024), At: now}
		if p.StackTrace != nil && len(p.StackTrace.CallFrames) > 0 {
			entry.URL = p.StackTrace.CallFrames[0].URL
			entry.Line = p.StackTrace.CallFrames[0].LineNumber + 1
		}
		tab.appendConsole(entry)
		if level == "error" && tab.id == tab.shell.activeTabID {
			tab.shell.emitState()
		}
	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
				Exception  *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			return
		}
		msg := p.ExceptionDetails.Text
		if p.ExceptionDetails.Exception != nil && p.ExceptionDetails.Exception.Description != "" {
			msg = p.ExceptionDetails.Exception.Description
		}
		tab.appendConsole(browserConsoleEntry{
			Level: "error",
			Text:  activityText(msg, 1024),
			URL:   p.ExceptionDetails.URL,
			Line:  p.ExceptionDetails.LineNumber + 1,
			At:    now,
		})
		if tab.id == tab.shell.activeTabID {
			tab.shell.emitState()
		}
	case "Log.entryAdded":
		var p struct {
			Entry struct {
				Level      string `json:"level"`
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
			} `json:"entry"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			return
		}
		level := strings.ToLower(p.Entry.Level)
		if level == "warning" {
			level = "warn"
		}
		tab.appendConsole(browserConsoleEntry{
			Level: level,
			Text:  activityText(p.Entry.Text, 1024),
			URL:   p.Entry.URL,
			Line:  p.Entry.LineNumber,
			At:    now,
		})
		if level == "error" && tab.id == tab.shell.activeTabID {
			tab.shell.emitState()
		}
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL    string `json:"url"`
				Method string `json:"method"`
			} `json:"request"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.RequestID == "" {
			return
		}
		if strings.HasPrefix(p.Request.URL, "data:") {
			return
		}
		if len(tab.pendingReq) > 256 {
			clear(tab.pendingReq)
		}
		tab.pendingReq[p.RequestID] = browserNetworkEntry{
			ID:     p.RequestID,
			Method: p.Request.Method,
			URL:    activityText(p.Request.URL, 512),
			At:     now,
		}
	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Response  struct {
				URL        string `json:"url"`
				Status     int    `json:"status"`
				StatusText string `json:"statusText"`
				MimeType   string `json:"mimeType"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.RequestID == "" {
			return
		}
		entry, ok := tab.pendingReq[p.RequestID]
		delete(tab.pendingReq, p.RequestID)
		if !ok {
			if strings.HasPrefix(p.Response.URL, "data:") {
				return
			}
			entry = browserNetworkEntry{ID: p.RequestID, Method: "GET", URL: activityText(p.Response.URL, 512), At: now}
		} else {
			entry.DurationMs = max(0, now-entry.At)
		}
		entry.Status = p.Response.Status
		entry.StatusText = p.Response.StatusText
		entry.MimeType = p.Response.MimeType
		entry.Failed = p.Response.Status >= 400
		tab.appendNetwork(entry)
		if entry.Failed && tab.id == tab.shell.activeTabID {
			tab.shell.emitState()
		}
	case "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
			ErrorText string `json:"errorText"`
			Canceled  bool   `json:"canceled"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.RequestID == "" || p.Canceled {
			return
		}
		entry, ok := tab.pendingReq[p.RequestID]
		delete(tab.pendingReq, p.RequestID)
		if !ok {
			return
		}
		entry.DurationMs = max(0, now-entry.At)
		entry.ErrorText = activityText(p.ErrorText, 256)
		entry.Failed = true
		tab.appendNetwork(entry)
		if tab.id == tab.shell.activeTabID {
			tab.shell.emitState()
		}
	case "Runtime.bindingCalled":
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.Name != "__devdeckPick" || !tab.shell.pickerActive {
			return
		}
		var el browserPickedElement
		if json.Unmarshal([]byte(p.Payload), &el) != nil {
			return
		}
		tab.shell.pickerActive = false
		if el.URL == "" {
			el.URL = tab.url
		}
		tab.shell.emitState()
		if !el.Cancelled {
			tab.shell.emitPicked(el)
		}
	}
}

func (tab *browserTab) appendConsole(e browserConsoleEntry) {
	if len(tab.consoleLogs) >= maxBrowserLogs {
		copy(tab.consoleLogs, tab.consoleLogs[1:])
		tab.consoleLogs[len(tab.consoleLogs)-1] = e
		return
	}
	tab.consoleLogs = append(tab.consoleLogs, e)
}

func (tab *browserTab) appendNetwork(e browserNetworkEntry) {
	if len(tab.networkLogs) >= maxBrowserLogs {
		copy(tab.networkLogs, tab.networkLogs[1:])
		tab.networkLogs[len(tab.networkLogs)-1] = e
		return
	}
	tab.networkLogs = append(tab.networkLogs, e)
}

// refreshMeta 从 WebView2 同步地址、标题与前进后退可用状态。
func (tab *browserTab) refreshMeta() {
	if tab == nil || tab.webview == nil || tab.closing {
		return
	}
	wvPtr := uintptr(unsafe.Pointer(tab.webview))
	var ptr *uint16
	if r, _, _ := syscall.SyscallN(tab.webview.vtbl[4], wvPtr, uintptr(unsafe.Pointer(&ptr))); int32(r) >= 0 && ptr != nil {
		tab.url = windows.UTF16PtrToString(ptr)
		windows.CoTaskMemFree(unsafe.Pointer(ptr))
	}
	ptr = nil
	if r, _, _ := syscall.SyscallN(tab.webview.vtbl[48], wvPtr, uintptr(unsafe.Pointer(&ptr))); int32(r) >= 0 && ptr != nil {
		title := strings.TrimSpace(windows.UTF16PtrToString(ptr))
		windows.CoTaskMemFree(unsafe.Pointer(ptr))
		if title != "" {
			tab.title = title
		} else if tab.url != "" && tab.url != "about:blank" {
			tab.title = tab.url
		} else {
			tab.title = "新标签页"
		}
	}
	var back, fwd int32
	syscall.SyscallN(tab.webview.vtbl[38], wvPtr, uintptr(unsafe.Pointer(&back)))
	syscall.SyscallN(tab.webview.vtbl[39], wvPtr, uintptr(unsafe.Pointer(&fwd)))
	tab.canGoBack = back != 0
	tab.canGoForward = fwd != 0
}

func onBrowserNavStarting(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	tab := this.tab
	if tab == nil || tab.closing || args == nil {
		return 0
	}
	var uriPtr *uint16
	syscall.SyscallN(args.vtbl[3], uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&uriPtr)))
	uri := ""
	if uriPtr != nil {
		uri = windows.UTF16PtrToString(uriPtr)
		windows.CoTaskMemFree(unsafe.Pointer(uriPtr))
	}
	if _, err := validateBrowserURL(uri, tab.shell.ui.origin); err != nil {
		syscall.SyscallN(args.vtbl[8], uintptr(unsafe.Pointer(args)), 1) // put_Cancel(true)
		tab.finishNav(err)
		return 0
	}
	tab.loading = true
	if uri != "" {
		tab.url = uri
	}
	tab.shell.emitState()
	return 0
}

func onBrowserNavCompleted(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	tab := this.tab
	if tab == nil || tab.closing {
		return 0
	}
	tab.loading = false
	tab.refreshMeta()
	var ok int32 = 1
	var status uint32
	if args != nil {
		syscall.SyscallN(args.vtbl[3], uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&ok)))
		syscall.SyscallN(args.vtbl[4], uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&status)))
	}
	if ok == 0 {
		tab.finishNav(fmt.Errorf("页面加载未完成（错误码 %d）", status))
	} else {
		tab.finishNav(nil)
	}
	if tab.shell.agentBusy && tab.id == tab.shell.activeTabID {
		tab.applyAgentOverlay(true, tab.shell.agentLabel, nil)
	}
	tab.shell.emitState()
	return 0
}

func onBrowserSourceChanged(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	if this.tab != nil && !this.tab.closing {
		this.tab.refreshMeta()
		this.tab.shell.emitState()
	}
	return 0
}

func onBrowserTitleChanged(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	if this.tab != nil && !this.tab.closing {
		this.tab.refreshMeta()
		this.tab.shell.emitState()
	}
	return 0
}

func onBrowserNewWindow(this *browserComHandler, sender uintptr, args *shellComObj) uintptr {
	b := this.shell
	if b == nil || args == nil {
		return 0
	}
	var uriPtr *uint16
	syscall.SyscallN(args.vtbl[3], uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&uriPtr)))
	uri := ""
	if uriPtr != nil {
		uri = windows.UTF16PtrToString(uriPtr)
		windows.CoTaskMemFree(unsafe.Pointer(uriPtr))
	}
	syscall.SyscallN(args.vtbl[6], uintptr(unsafe.Pointer(args)), 1) // put_Handled(true)
	clean, err := validateBrowserURL(uri, b.ui.origin)
	if err != nil || clean == "about:blank" {
		return 0
	}
	if len(b.tabs) < maxBrowserTabs {
		b.createTab(clean, func(*browserTab, error) {})
	} else if tab := b.findTab(""); tab != nil && tab.webview != nil {
		syscall.SyscallN(tab.webview.vtbl[5], uintptr(unsafe.Pointer(tab.webview)), uintptr(unsafe.Pointer(u(clean))))
	}
	return 0
}

// applyTheme 同步预览标签页的背景色，防止切换深浅色主题时闪烁。
func (tab *browserTab) applyTheme() {
	if tab.controller2 == nil || tab.shell == nil || tab.shell.ui == nil {
		return
	}
	gray := tab.shell.ui.backgroundGray()
	col := packWebViewColor(0xFF, gray, gray, gray)
	syscall.SyscallN(tab.controller2.vtbl[27], uintptr(unsafe.Pointer(tab.controller2)), uintptr(col))
}

func (b *browserShell) applyTheme() {
	if b == nil {
		return
	}
	for _, tab := range b.tabs {
		tab.applyTheme()
	}
	if b.hostHWND != 0 {
		w.InvalidateRect(b.hostHWND, nil, true)
	}
}

// notifyParentMoved 通知活动标签页宿主窗口坐标变化，保持页面下拉框定位准确。
func (b *browserShell) notifyParentMoved() {
	if b == nil {
		return
	}
	if tab := b.findTab(""); tab != nil && tab.controller != nil {
		syscall.SyscallN(tab.controller.vtbl[23], uintptr(unsafe.Pointer(tab.controller)))
	}
}

// onHostHidden 在主窗口最小化或隐藏时同步挂起或恢复预览浏览器渲染。
func (b *browserShell) onHostHidden(hidden bool) {
	if b == nil {
		return
	}
	b.hostHidden = hidden
	b.syncLayout()
}

// syncLayout 按前端汇报的矩形更新原生子容器与各标签页的可见性和尺寸。
func (b *browserShell) syncLayout() {
	if b == nil || b.hostHWND == 0 || b.ui == nil || b.ui.hwnd == 0 {
		return
	}
	var client w.RECT
	w.GetClientRect(b.ui.hwnd, &client)

	showVisible := b.paneOpen && b.layoutVisible && !b.hostHidden && b.ui.splash == 0 &&
		b.layoutRect.Right-b.layoutRect.Left >= 80 && b.layoutRect.Bottom-b.layoutRect.Top >= 80 &&
		len(b.tabs) > 0

	if showVisible {
		b.offscreen = false
		rc := b.layoutRect
		if rc.Left < 0 {
			rc.Left = 0
		}
		if rc.Top < 0 {
			rc.Top = 0
		}
		if rc.Right > client.Right {
			rc.Right = client.Right
		}
		if rc.Bottom > client.Bottom {
			rc.Bottom = client.Bottom
		}
		width := max(int32(80), rc.Right-rc.Left)
		height := max(int32(80), rc.Bottom-rc.Top)
		w.SetWindowPos(b.hostHWND, w.HWND_TOP, rc.Left, rc.Top, width, height, w.SWP_NOACTIVATE|w.SWP_SHOWWINDOW)
		inner := w.RECT{Left: 0, Top: 0, Right: width, Bottom: height}
		for _, tab := range b.tabs {
			if tab.controller == nil {
				continue
			}
			active := tab.id == b.activeTabID
			if active {
				syscall.SyscallN(tab.controller.vtbl[6], uintptr(unsafe.Pointer(tab.controller)), uintptr(unsafe.Pointer(&inner)))
				syscall.SyscallN(tab.controller.vtbl[4], uintptr(unsafe.Pointer(tab.controller)), 1)
			} else {
				syscall.SyscallN(tab.controller.vtbl[4], uintptr(unsafe.Pointer(tab.controller)), 0)
			}
		}
		return
	}

	// Agent 正在执行且需要截图/快照时，保留离屏合成尺寸；平时彻底隐藏以节省资源。
	if b.agentBusy && len(b.tabs) > 0 {
		b.offscreen = true
		width, height := int32(defaultBrowserW), int32(defaultBrowserH)
		if b.layoutRect.Right-b.layoutRect.Left >= 320 && b.layoutRect.Bottom-b.layoutRect.Top >= 240 {
			width = b.layoutRect.Right - b.layoutRect.Left
			height = b.layoutRect.Bottom - b.layoutRect.Top
		}
		w.SetWindowPos(b.hostHWND, w.HWND_BOTTOM, -4000, -4000, width, height, w.SWP_NOACTIVATE|w.SWP_SHOWWINDOW)
		inner := w.RECT{Left: 0, Top: 0, Right: width, Bottom: height}
		for _, tab := range b.tabs {
			if tab.controller == nil {
				continue
			}
			if tab.id == b.activeTabID {
				syscall.SyscallN(tab.controller.vtbl[6], uintptr(unsafe.Pointer(tab.controller)), uintptr(unsafe.Pointer(&inner)))
				syscall.SyscallN(tab.controller.vtbl[4], uintptr(unsafe.Pointer(tab.controller)), 1)
			} else {
				syscall.SyscallN(tab.controller.vtbl[4], uintptr(unsafe.Pointer(tab.controller)), 0)
			}
		}
		return
	}

	b.offscreen = false
	w.ShowWindow(b.hostHWND, w.SW_HIDE)
	for _, tab := range b.tabs {
		if tab.controller != nil {
			syscall.SyscallN(tab.controller.vtbl[4], uintptr(unsafe.Pointer(tab.controller)), 0)
		}
	}
}

func (tab *browserTab) closeCOM() {
	tab.closing = true
	tab.finishReady(fmt.Errorf("标签页已关闭"))
	tab.finishNav(fmt.Errorf("标签页已关闭"))
	for _, recv := range tab.receivers {
		if recv != nil {
			syscall.SyscallN(recv.vtbl[2], uintptr(unsafe.Pointer(recv)))
		}
	}
	tab.receivers = nil
	if tab.controller != nil {
		syscall.SyscallN(tab.controller.vtbl[24], uintptr(unsafe.Pointer(tab.controller))) // Close
		syscall.SyscallN(tab.controller.vtbl[2], uintptr(unsafe.Pointer(tab.controller)))  // Release
		tab.controller = nil
	}
	if tab.controller2 != nil {
		syscall.SyscallN(tab.controller2.vtbl[2], uintptr(unsafe.Pointer(tab.controller2)))
		tab.controller2 = nil
	}
	if tab.webview != nil {
		syscall.SyscallN(tab.webview.vtbl[2], uintptr(unsafe.Pointer(tab.webview)))
		tab.webview = nil
	}
	for _, h := range tab.handlers {
		h.unpin()
	}
	tab.handlers = nil
}

func (b *browserShell) removeTabRef(id string) {
	next := make([]*browserTab, 0, len(b.tabs))
	for _, t := range b.tabs {
		if t.id != id {
			next = append(next, t)
		}
	}
	b.tabs = next
	if b.activeTabID == id {
		if len(b.tabs) > 0 {
			b.activeTabID = b.tabs[len(b.tabs)-1].id
		} else {
			b.activeTabID = ""
		}
	}
}

// release 在壳子进程退出时按序释放全部标签页、环境与子容器窗口。
func (b *browserShell) release() {
	if b == nil {
		return
	}
	for id, pending := range b.cdpCalls {
		delete(b.cdpCalls, id)
		pending.handler.unpin()
	}
	for _, tab := range b.tabs {
		tab.closeCOM()
	}
	b.tabs = nil
	b.activeTabID = ""
	if b.env != nil {
		syscall.SyscallN(b.env.vtbl[2], uintptr(unsafe.Pointer(b.env)))
		b.env = nil
	}
	if b.envHandler != nil {
		b.envHandler.unpin()
		b.envHandler = nil
	}
	if b.hostHWND != 0 {
		w.DestroyWindow(b.hostHWND)
		b.hostHWND = 0
	}
}

// handleOp 分发单个内置浏览器控制指令。
func (b *browserShell) handleOp(id uint64, req browserShellReq) {
	switch req.Op {
	case "layout":
		b.layoutVisible = req.Visible
		b.layoutRect = w.RECT{Left: req.Left, Top: req.Top, Right: req.Right, Bottom: req.Bottom}
		b.paneOpen = req.PaneOpen || (b.paneOpen && req.Visible)
		b.syncLayout()
		b.respond(id, b.snapshot(), nil)
	case "status":
		b.respond(id, b.snapshot(), nil)
	case "closePane":
		b.paneOpen = false
		b.layoutVisible = false
		b.pickerActive = false
		b.syncLayout()
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "openPane":
		b.paneOpen = true
		b.syncLayout()
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "open", "navigate":
		clean, err := validateBrowserURL(req.URL, b.ui.origin)
		if err != nil {
			b.respond(id, nil, err)
			return
		}
		b.paneOpen = true
		tab := b.findTab(req.TabID)
		if req.NewTab || tab == nil {
			b.createTab(clean, func(created *browserTab, createErr error) {
				if createErr != nil {
					b.respond(id, nil, createErr)
					return
				}
				b.waitTabNavigate(created, id)
			})
			return
		}
		b.activeTabID = tab.id
		b.syncLayout()
		tab.loading = true
		tab.url = clean
		b.emitState()
		syscall.SyscallN(tab.webview.vtbl[5], uintptr(unsafe.Pointer(tab.webview)), uintptr(unsafe.Pointer(u(clean))))
		b.waitTabNavigate(tab, id)
	case "newTab":
		target := "about:blank"
		if strings.TrimSpace(req.URL) != "" {
			clean, err := validateBrowserURL(req.URL, b.ui.origin)
			if err != nil {
				b.respond(id, nil, err)
				return
			}
			target = clean
		}
		b.paneOpen = true
		b.createTab(target, func(created *browserTab, err error) {
			if err != nil {
				b.respond(id, nil, err)
				return
			}
			b.respond(id, b.snapshot(), nil)
		})
	case "selectTab":
		tab := b.findTab(req.TabID)
		if tab == nil {
			b.respond(id, nil, fmt.Errorf("标签页不存在"))
			return
		}
		b.activeTabID = tab.id
		b.pickerActive = false
		b.syncLayout()
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "closeTab":
		tab := b.findTab(req.TabID)
		if tab == nil {
			b.respond(id, b.snapshot(), nil)
			return
		}
		tab.closeCOM()
		b.removeTabRef(tab.id)
		b.pickerActive = false
		b.syncLayout()
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "back", "forward", "reload", "stop", "devtools":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有活动标签页"))
			return
		}
		wvPtr := uintptr(unsafe.Pointer(tab.webview))
		switch req.Op {
		case "back":
			syscall.SyscallN(tab.webview.vtbl[40], wvPtr)
		case "forward":
			syscall.SyscallN(tab.webview.vtbl[41], wvPtr)
		case "reload":
			tab.loading = true
			syscall.SyscallN(tab.webview.vtbl[31], wvPtr)
		case "stop":
			tab.loading = false
			syscall.SyscallN(tab.webview.vtbl[43], wvPtr)
		case "devtools":
			syscall.SyscallN(tab.webview.vtbl[51], wvPtr)
		}
		tab.refreshMeta()
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "setAgentState":
		b.agentBusy = req.Active
		b.agentLabel = strings.TrimSpace(req.Label)
		if b.agentBusy && b.agentLabel == "" {
			b.agentLabel = "Thinking..."
		}
		b.syncLayout()
		if tab := b.findTab(req.TabID); tab != nil && tab.webview != nil {
			tab.applyAgentOverlay(b.agentBusy, b.agentLabel, nil)
		}
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "startPicker":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("请先打开一个网页再点选元素"))
			return
		}
		b.pickerActive = true
		b.emitState()
		tab.evalJS(browserPickerStartScript, func(_ any, err error) {
			if err != nil {
				b.pickerActive = false
				b.emitState()
			}
			b.respond(id, b.snapshot(), err)
		})
	case "stopPicker":
		b.pickerActive = false
		if tab := b.findTab(req.TabID); tab != nil && tab.webview != nil {
			tab.evalJS(browserPickerStopScript, nil)
		}
		b.emitState()
		b.respond(id, b.snapshot(), nil)
	case "logs":
		tab := b.findTab(req.TabID)
		if tab == nil {
			b.respond(id, map[string]any{"console": []any{}, "network": []any{}}, nil)
			return
		}
		consoleOut := make([]browserConsoleEntry, 0, len(tab.consoleLogs))
		for _, c := range tab.consoleLogs {
			if !req.OnlyErrors || c.Level == "error" || c.Level == "warn" {
				consoleOut = append(consoleOut, c)
			}
		}
		netOut := make([]browserNetworkEntry, 0, len(tab.networkLogs))
		for _, n := range tab.networkLogs {
			if !req.OnlyErrors || n.Failed {
				netOut = append(netOut, n)
			}
		}
		if req.Clear {
			tab.consoleLogs = nil
			tab.networkLogs = nil
			b.emitState()
		}
		b.respond(id, map[string]any{
			"tabId":   tab.id,
			"url":     tab.url,
			"console": consoleOut,
			"network": netOut,
		}, nil)
	case "clearLogs":
		if tab := b.findTab(req.TabID); tab != nil {
			tab.consoleLogs = nil
			tab.networkLogs = nil
			b.emitState()
		}
		b.respond(id, b.snapshot(), nil)
	case "snapshot":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		tab.evalJS(browserSnapshotScript, func(val any, err error) {
			b.respond(id, val, err)
		})
	case "eval":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		tab.evalJS(req.Expression, func(val any, err error) {
			b.respond(id, map[string]any{"value": val}, err)
		})
	case "screenshot":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页"))
			return
		}
		params := `{"format":"png"}`
		if req.FullPage {
			params = `{"format":"png","captureBeyondViewport":true}`
		}
		tab.callCDP("Page.captureScreenshot", params, func(hr int32, resJSON string) {
			if hr < 0 {
				b.respond(id, nil, fmt.Errorf("截图失败 (0x%x)", uint32(hr)))
				return
			}
			var out struct {
				Data string `json:"data"`
			}
			if json.Unmarshal([]byte(resJSON), &out) != nil || out.Data == "" {
				b.respond(id, nil, fmt.Errorf("截图未返回图像数据"))
				return
			}
			b.respond(id, map[string]any{"data": out.Data, "url": tab.url, "title": tab.title}, nil)
		})
	case "click":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		b.execClick(tab, id, req)
	case "type":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		b.execType(tab, id, req)
	case "key":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		b.dispatchKeyCombo(tab, req.Key, func(err error) {
			tab.refreshMeta()
			b.respond(id, map[string]any{"ok": err == nil, "url": tab.url, "title": tab.title}, err)
		})
	case "scroll":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页，请先调用 browser_open"))
			return
		}
		b.execScroll(tab, id, req)
	case "cdp":
		tab := b.findTab(req.TabID)
		if tab == nil || tab.webview == nil {
			b.respond(id, nil, fmt.Errorf("当前没有已打开的网页"))
			return
		}
		tab.callCDP(req.Method, req.ParamsJSON, func(hr int32, resJSON string) {
			if hr < 0 {
				b.respond(id, nil, fmt.Errorf("CDP 调用失败 (0x%x)", uint32(hr)))
				return
			}
			b.respond(id, json.RawMessage(resJSON), nil)
		})
	default:
		b.respond(id, nil, fmt.Errorf("不支持的浏览器指令: %s", req.Op))
	}
}

// waitTabNavigate 等待标签页导航结束或超时返回，确保打开后即可继续快照和交互。
func (b *browserShell) waitTabNavigate(tab *browserTab, id uint64) {
	if !tab.loading {
		tab.refreshMeta()
		b.respond(id, b.tabOpenSummary(tab), nil)
		return
	}
	var once sync.Once
	finish := func(err error) {
		once.Do(func() {
			tab.refreshMeta()
			if err != nil {
				b.respond(id, nil, err)
				return
			}
			b.respond(id, b.tabOpenSummary(tab), nil)
		})
	}
	tab.navWaiters = append(tab.navWaiters, finish)
	// 页面长轮询或外部资源缓慢时最多等待 10 秒，超时回调切回 STA 线程读取状态。
	time.AfterFunc(10*time.Second, func() {
		b.postUI(func() {
			finish(nil)
		})
	})
}

func (b *browserShell) tabOpenSummary(tab *browserTab) map[string]any {
	errCount := 0
	for _, c := range tab.consoleLogs {
		if c.Level == "error" {
			errCount++
		}
	}
	return map[string]any{
		"tabId":         tab.id,
		"url":           tab.url,
		"title":         tab.title,
		"loading":       tab.loading,
		"consoleErrors": errCount,
	}
}

// evalJS 通过 CDP Runtime.evaluate 执行表达式并按 JSON 值回传。
func (tab *browserTab) evalJS(expr string, done func(any, error)) {
	params, err := json.Marshal(map[string]any{
		"expression":    expr,
		"awaitPromise":  true,
		"returnByValue": true,
	})
	if err != nil {
		if done != nil {
			done(nil, err)
		}
		return
	}
	tab.callCDP("Runtime.evaluate", string(params), func(hr int32, resJSON string) {
		if done == nil {
			return
		}
		if hr < 0 {
			done(nil, fmt.Errorf("脚本执行失败 (0x%x)", uint32(hr)))
			return
		}
		var out struct {
			Result struct {
				Type        string `json:"type"`
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"result"`
			ExceptionDetails *struct {
				Text      string `json:"text"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if err := json.Unmarshal([]byte(resJSON), &out); err != nil {
			done(nil, fmt.Errorf("解析页面脚本结果失败"))
			return
		}
		if out.ExceptionDetails != nil {
			msg := out.ExceptionDetails.Text
			if out.ExceptionDetails.Exception != nil && out.ExceptionDetails.Exception.Description != "" {
				msg = out.ExceptionDetails.Exception.Description
			}
			done(nil, fmt.Errorf("页面脚本异常: %s", activityText(msg, 512)))
			return
		}
		if out.Result.Value != nil {
			done(out.Result.Value, nil)
		} else if out.Result.Type == "undefined" {
			done(nil, nil)
		} else {
			done(out.Result.Description, nil)
		}
	})
}

// applyAgentOverlay 在预览页内绘制不影响点击的浮动 Thinking 状态条与目标高亮框。
func (tab *browserTab) applyAgentOverlay(active bool, label string, rect map[string]any) {
	if tab == nil || tab.webview == nil || tab.closing {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"active": active,
		"label":  label,
		"rect":   rect,
	})
	expr := "(" + browserAgentOverlayScript + ")(" + string(payload) + ")"
	tab.evalJS(expr, nil)
}

func (b *browserShell) execClick(tab *browserTab, id uint64, req browserShellReq) {
	doClickAt := func(x, y float64, rect map[string]any, desc string) {
		if b.agentBusy {
			tab.applyAgentOverlay(true, "Clicking...", rect)
		}
		button := "left"
		buttons := 1
		if req.RightClick {
			button = "right"
			buttons = 2
		}
		clicks := 1
		if req.DoubleClick {
			clicks = 2
		}
		moveParams, _ := json.Marshal(map[string]any{"type": "mouseMoved", "x": x, "y": y})
		downParams, _ := json.Marshal(map[string]any{"type": "mousePressed", "x": x, "y": y, "button": button, "buttons": buttons, "clickCount": clicks})
		upParams, _ := json.Marshal(map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": button, "buttons": 0, "clickCount": clicks})
		tab.callCDP("Input.dispatchMouseEvent", string(moveParams), func(_ int32, _ string) {
			tab.callCDP("Input.dispatchMouseEvent", string(downParams), func(_ int32, _ string) {
				tab.callCDP("Input.dispatchMouseEvent", string(upParams), func(hr int32, _ string) {
					if hr < 0 {
						b.respond(id, nil, fmt.Errorf("派发点击事件失败"))
						return
					}
					time.AfterFunc(120*time.Millisecond, func() {
						b.postUI(func() {
							tab.refreshMeta()
							b.respond(id, map[string]any{
								"ok":     true,
								"x":      x,
								"y":      y,
								"target": desc,
								"url":    tab.url,
								"title":  tab.title,
							}, nil)
						})
					})
				})
			})
		})
	}
	if req.HasXY && req.Ref == "" && req.Selector == "" {
		doClickAt(req.X, req.Y, map[string]any{"x": req.X - 12, "y": req.Y - 12, "w": 24, "h": 24}, fmt.Sprintf("(%.0f, %.0f)", req.X, req.Y))
		return
	}
	b.resolveTarget(tab, req.Ref, req.Selector, false, func(x, y float64, rect map[string]any, desc string, err error) {
		if err != nil {
			b.respond(id, nil, err)
			return
		}
		doClickAt(x, y, rect, desc)
	})
}

func (b *browserShell) execType(tab *browserTab, id uint64, req browserShellReq) {
	runInsert := func(desc string) {
		afterClear := func() {
			insertParams, _ := json.Marshal(map[string]any{"text": req.Text})
			tab.callCDP("Input.insertText", string(insertParams), func(hr int32, _ string) {
				if hr < 0 {
					b.respond(id, nil, fmt.Errorf("输入文本失败"))
					return
				}
				if req.Submit {
					b.dispatchKeyCombo(tab, "Enter", func(err error) {
						tab.refreshMeta()
						b.respond(id, map[string]any{"ok": err == nil, "target": desc, "url": tab.url, "title": tab.title}, err)
					})
					return
				}
				tab.refreshMeta()
				b.respond(id, map[string]any{"ok": true, "target": desc, "url": tab.url, "title": tab.title}, nil)
			})
		}
		if req.Clear {
			b.dispatchKeyCombo(tab, "Control+A", func(_ error) {
				b.dispatchKeyCombo(tab, "Backspace", func(_ error) {
					afterClear()
				})
			})
			return
		}
		afterClear()
	}
	if req.Ref == "" && req.Selector == "" {
		runInsert("activeElement")
		return
	}
	b.resolveTarget(tab, req.Ref, req.Selector, true, func(x, y float64, rect map[string]any, desc string, err error) {
		if err != nil {
			b.respond(id, nil, err)
			return
		}
		if b.agentBusy {
			tab.applyAgentOverlay(true, "Typing...", rect)
		}
		downParams, _ := json.Marshal(map[string]any{"type": "mousePressed", "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1})
		upParams, _ := json.Marshal(map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": "left", "buttons": 0, "clickCount": 1})
		tab.callCDP("Input.dispatchMouseEvent", string(downParams), func(_ int32, _ string) {
			tab.callCDP("Input.dispatchMouseEvent", string(upParams), func(_ int32, _ string) {
				runInsert(desc)
			})
		})
	})
}

func (b *browserShell) execScroll(tab *browserTab, id uint64, req browserShellReq) {
	payload, _ := json.Marshal(map[string]any{
		"ref":       req.Ref,
		"selector":  req.Selector,
		"direction": req.Direction,
		"deltaX":    req.DeltaX,
		"deltaY":    req.DeltaY,
	})
	tab.evalJS("("+browserScrollScript+")("+string(payload)+")", func(val any, err error) {
		b.respond(id, val, err)
	})
}

func (b *browserShell) resolveTarget(tab *browserTab, ref, selector string, focus bool, done func(x, y float64, rect map[string]any, desc string, err error)) {
	payload, _ := json.Marshal(map[string]any{"ref": ref, "selector": selector, "focus": focus})
	tab.evalJS("("+browserResolveScript+")("+string(payload)+")", func(val any, err error) {
		if err != nil {
			done(0, 0, nil, "", err)
			return
		}
		m, ok := val.(map[string]any)
		if !ok {
			done(0, 0, nil, "", fmt.Errorf("未找到目标元素"))
			return
		}
		if eMsg, _ := m["error"].(string); eMsg != "" {
			done(0, 0, nil, "", fmt.Errorf("%s", eMsg))
			return
		}
		x, _ := m["x"].(float64)
		y, _ := m["y"].(float64)
		desc, _ := m["desc"].(string)
		rect, _ := m["rect"].(map[string]any)
		done(x, y, rect, desc, nil)
	})
}

type cdpKeySpec struct {
	key       string
	code      string
	vk        int
	text      string
	modifiers int
}

// parseCDPKey 解析单键或修饰键组合（如 Control+K、Shift+Tab、Enter、Escape）。
func parseCDPKey(raw string) cdpKeySpec {
	parts := strings.Split(strings.TrimSpace(raw), "+")
	spec := cdpKeySpec{}
	mainKey := ""
	for _, p := range parts {
		t := strings.TrimSpace(p)
		switch strings.ToLower(t) {
		case "alt":
			spec.modifiers |= 1
		case "ctrl", "control":
			spec.modifiers |= 2
		case "meta", "cmd", "command":
			spec.modifiers |= 4
		case "shift":
			spec.modifiers |= 8
		default:
			if t != "" {
				mainKey = t
			}
		}
	}
	if mainKey == "" {
		mainKey = strings.TrimSpace(raw)
	}
	switch strings.ToLower(mainKey) {
	case "enter", "return":
		spec.key, spec.code, spec.vk, spec.text = "Enter", "Enter", 13, "\r"
	case "escape", "esc":
		spec.key, spec.code, spec.vk = "Escape", "Escape", 27
	case "tab":
		spec.key, spec.code, spec.vk = "Tab", "Tab", 9
	case "backspace":
		spec.key, spec.code, spec.vk = "Backspace", "Backspace", 8
	case "delete", "del":
		spec.key, spec.code, spec.vk = "Delete", "Delete", 46
	case "space", " ":
		spec.key, spec.code, spec.vk, spec.text = " ", "Space", 32, " "
	case "arrowup", "up":
		spec.key, spec.code, spec.vk = "ArrowUp", "ArrowUp", 38
	case "arrowdown", "down":
		spec.key, spec.code, spec.vk = "ArrowDown", "ArrowDown", 40
	case "arrowleft", "left":
		spec.key, spec.code, spec.vk = "ArrowLeft", "ArrowLeft", 37
	case "arrowright", "right":
		spec.key, spec.code, spec.vk = "ArrowRight", "ArrowRight", 39
	case "home":
		spec.key, spec.code, spec.vk = "Home", "Home", 36
	case "end":
		spec.key, spec.code, spec.vk = "End", "End", 35
	case "pageup":
		spec.key, spec.code, spec.vk = "PageUp", "PageUp", 33
	case "pagedown":
		spec.key, spec.code, spec.vk = "PageDown", "PageDown", 34
	default:
		if len(mainKey) == 1 {
			ch := mainKey[0]
			spec.key = mainKey
			if ch >= 'a' && ch <= 'z' {
				spec.vk = int(ch - 'a' + 'A')
				spec.code = "Key" + string(rune(spec.vk))
			} else if ch >= 'A' && ch <= 'Z' {
				spec.vk = int(ch)
				spec.code = "Key" + string(ch)
			} else if ch >= '0' && ch <= '9' {
				spec.vk = int(ch)
				spec.code = "Digit" + string(ch)
			}
			if spec.modifiers&(1|2|4) == 0 {
				spec.text = mainKey
			}
		} else if strings.HasPrefix(strings.ToUpper(mainKey), "F") {
			if n, err := strconv.Atoi(mainKey[1:]); err == nil && n >= 1 && n <= 12 {
				spec.key = "F" + strconv.Itoa(n)
				spec.code = spec.key
				spec.vk = 111 + n
			}
		} else {
			spec.key = mainKey
		}
	}
	return spec
}

func (b *browserShell) dispatchKeyCombo(tab *browserTab, key string, done func(error)) {
	spec := parseCDPKey(key)
	if spec.key == "" {
		done(fmt.Errorf("按键名称无效"))
		return
	}
	down := map[string]any{
		"type":                  "rawKeyDown",
		"key":                   spec.key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.vk,
		"modifiers":             spec.modifiers,
	}
	if spec.text != "" {
		down["type"] = "keyDown"
		down["text"] = spec.text
		down["unmodifiedText"] = spec.text
	}
	up := map[string]any{
		"type":                  "keyUp",
		"key":                   spec.key,
		"code":                  spec.code,
		"windowsVirtualKeyCode": spec.vk,
		"modifiers":             spec.modifiers,
	}
	downJSON, _ := json.Marshal(down)
	upJSON, _ := json.Marshal(up)
	tab.callCDP("Input.dispatchKeyEvent", string(downJSON), func(hr int32, _ string) {
		if hr < 0 {
			done(fmt.Errorf("按键派发失败"))
			return
		}
		tab.callCDP("Input.dispatchKeyEvent", string(upJSON), func(hr2 int32, _ string) {
			if hr2 < 0 {
				done(fmt.Errorf("按键抬起失败"))
				return
			}
			done(nil)
		})
	})
}

const browserSnapshotScript = `(() => {
  const refs = Object.create(null);
  let seq = 0;
  const maxNodes = 220;
  const interactiveTags = new Set(['A','BUTTON','INPUT','TEXTAREA','SELECT','SUMMARY','OPTION']);
  const interactiveRoles = new Set(['button','link','textbox','searchbox','checkbox','radio','switch','tab','menuitem','option','combobox','listbox','slider','spinbutton']);
  const headingRoles = new Set(['heading','dialog','alert','status','navigation','main']);
  const clean = s => String(s || '').replace(/\s+/g, ' ').trim();
  const isVisible = el => {
    if (!el || el.nodeType !== 1) return false;
    if (el.hasAttribute('data-devdeck-overlay') || el.closest('[data-devdeck-overlay]')) return false;
    const cs = getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden' || Number(cs.opacity) === 0) return false;
    const r = el.getBoundingClientRect();
    return r.width > 1 && r.height > 1;
  };
  const labelFor = el => {
    const aria = clean(el.getAttribute('aria-label'));
    if (aria) return aria;
    const by = el.getAttribute('aria-labelledby');
    if (by) {
      const txt = by.split(/\s+/).map(id => clean(document.getElementById(id)?.innerText)).filter(Boolean).join(' ');
      if (txt) return txt;
    }
    if (el.id) {
      const lb = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
      if (lb) {
        const txt = clean(lb.innerText);
        if (txt) return txt;
      }
    }
    const parentLabel = el.closest('label');
    if (parentLabel && el.tagName === 'INPUT') {
      const txt = clean(parentLabel.innerText);
      if (txt) return txt;
    }
    return clean(el.getAttribute('placeholder') || el.getAttribute('title') || el.getAttribute('alt') || el.innerText || el.value).slice(0, 120);
  };
  const lines = [];
  const items = [];
  const walk = root => {
    if (!root || seq >= maxNodes) return;
    const children = root.children || [];
    for (const el of children) {
      if (seq >= maxNodes) break;
      if (el.hasAttribute && el.hasAttribute('data-devdeck-overlay')) continue;
      if (isVisible(el)) {
        const tag = el.tagName;
        const role = clean(el.getAttribute('role')).toLowerCase();
        const tabIdx = el.getAttribute('tabindex');
        const interactive = interactiveTags.has(tag) || interactiveRoles.has(role) || el.isContentEditable || (tabIdx !== null && tabIdx !== '-1');
        const heading = /^H[1-4]$/.test(tag) || headingRoles.has(role);
        if (interactive || heading) {
          const ref = 'e' + (++seq);
          refs[ref] = el;
          const name = labelFor(el);
          const kind = role || (tag === 'INPUT' ? ('input:' + (el.type || 'text')) : tag.toLowerCase());
          const attrs = [];
          if (document.activeElement === el) attrs.push('focused');
          if (el.disabled || el.getAttribute('aria-disabled') === 'true') attrs.push('disabled');
          if (el.checked || el.getAttribute('aria-checked') === 'true') attrs.push('checked');
          if (el.getAttribute('aria-expanded') === 'true') attrs.push('expanded');
          if (el.getAttribute('aria-selected') === 'true') attrs.push('selected');
          if ((tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') && el.type !== 'password') {
            const v = clean(el.value);
            if (v) attrs.push('value="' + v.slice(0, 80) + '"');
          }
          if (tag === 'A' && el.getAttribute('href')) {
            attrs.push('href="' + clean(el.getAttribute('href')).slice(0, 80) + '"');
          }
          const r = el.getBoundingClientRect();
          items.push({ ref, kind, name, attrs, x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) });
          lines.push('- [' + ref + '] ' + kind + (name ? ' "' + name + '"' : '') + (attrs.length ? ' (' + attrs.join(', ') + ')' : ''));
        }
      }
      if (el.shadowRoot) walk(el.shadowRoot);
      walk(el);
    }
  };
  walk(document.body || document.documentElement);
  window.__devdeckRefs = refs;
  const cloneText = clean((document.body?.innerText || '')).slice(0, 2600);
  const header = 'Page: ' + clean(document.title || '(无标题)') + ' (' + location.href + ') [' + window.innerWidth + 'x' + window.innerHeight + ']';
  const tree = [header, ...lines, '', 'Visible text:', cloneText].join('\n').slice(0, 16000);
  return { url: location.href, title: document.title || '', viewport: { width: window.innerWidth, height: window.innerHeight }, count: items.length, tree };
})()`

const browserResolveScript = `(opts) => {
  const refs = window.__devdeckRefs || {};
  let el = null;
  if (opts.ref) {
    el = refs[opts.ref] || null;
    if (!el || !el.isConnected) return { error: '元素引用 ' + opts.ref + ' 已失效，请重新调用 browser_snapshot 获取最新引用' };
  } else if (opts.selector) {
    try { el = document.querySelector(opts.selector); } catch (e) { return { error: 'CSS 选择器无效: ' + opts.selector }; }
    if (!el) return { error: '未匹配到选择器: ' + opts.selector };
  } else {
    return { error: '请提供 ref 或 selector' };
  }
  el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
  const r = el.getBoundingClientRect();
  if (r.width <= 0 || r.height <= 0) return { error: '目标元素当前不可见或尺寸为 0' };
  if (opts.focus && typeof el.focus === 'function') {
    try { el.focus({ preventScroll: true }); } catch {}
  }
  const desc = el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + (el.innerText ? ' "' + String(el.innerText).replace(/\s+/g, ' ').trim().slice(0, 48) + '"' : '');
  return {
    x: r.left + r.width / 2,
    y: r.top + r.height / 2,
    rect: { x: r.left, y: r.top, w: r.width, h: r.height },
    desc
  };
}`

const browserScrollScript = `(opts) => {
  const refs = window.__devdeckRefs || {};
  let target = null;
  if (opts.ref) target = refs[opts.ref] || null;
  else if (opts.selector) target = document.querySelector(opts.selector);
  const dx = Number(opts.deltaX) || 0;
  let dy = Number(opts.deltaY) || 0;
  if (!dx && !dy) {
    const step = Math.round(window.innerHeight * 0.72);
    switch ((opts.direction || 'down').toLowerCase()) {
      case 'up': dy = -step; break;
      case 'top': dy = -1e7; break;
      case 'bottom': dy = 1e7; break;
      default: dy = step; break;
    }
  }
  if (target && target !== document.body && target !== document.documentElement) {
    target.scrollBy({ left: dx, top: dy, behavior: 'instant' });
    return { ok: true, scrollLeft: Math.round(target.scrollLeft), scrollTop: Math.round(target.scrollTop), scrollHeight: Math.round(target.scrollHeight) };
  }
  window.scrollBy({ left: dx, top: dy, behavior: 'instant' });
  return { ok: true, scrollX: Math.round(window.scrollX), scrollY: Math.round(window.scrollY), scrollHeight: Math.round(document.documentElement.scrollHeight) };
}`

const browserAgentOverlayScript = `(state) => {
  const attr = 'data-devdeck-overlay';
  let host = document.querySelector('div[' + attr + '="agent"]');
  if (!state || !state.active) {
    if (host) host.remove();
    return true;
  }
  if (!host) {
    host = document.createElement('div');
    host.setAttribute(attr, 'agent');
    host.style.cssText = 'position:fixed;inset:0;pointer-events:none;z-index:2147483647;';
    const shadow = host.attachShadow({ mode: 'closed' });
    shadow.innerHTML = '<style>' +
      '@keyframes ddPulse{0%,100%{opacity:.35;transform:scale(.85)}50%{opacity:1;transform:scale(1.05)}}' +
      '.box{position:fixed;border:2px solid #2563eb;border-radius:6px;background:rgba(37,99,235,.08);box-shadow:0 0 0 2px rgba(37,99,235,.18);transition:all .14s ease;display:none;}' +
      '.pillWrap{position:fixed;display:flex;align-items:center;gap:8px;transition:all .16s ease;}' +
      '.pill{background:rgba(15,17,21,.9);color:#f8fafc;border:1px solid rgba(255,255,255,.14);border-radius:999px;padding:4px 12px;font:500 12px/18px "Segoe UI Variable Text","Segoe UI","Noto Sans SC","Microsoft YaHei UI",system-ui,sans-serif;box-shadow:0 6px 20px rgba(0,0,0,.28);backdrop-filter:blur(8px);white-space:nowrap;}' +
      '.dots{display:grid;grid-template-columns:repeat(2,5px);gap:3px;}' +
      '.dots i{width:5px;height:5px;border-radius:50%;background:#1e293b;box-shadow:0 0 0 1px rgba(255,255,255,.55);animation:ddPulse 1.1s infinite ease-in-out;}' +
      '.dots i:nth-child(2){animation-delay:.18s}.dots i:nth-child(3){animation-delay:.36s}.dots i:nth-child(4){animation-delay:.54s}' +
      '</style><div class="box"></div><div class="pillWrap"><span class="pill"></span><span class="dots"><i></i><i></i><i></i><i></i></span></div>';
    host.__ddShadow = shadow;
    (document.documentElement || document.body).appendChild(host);
  }
  const shadow = host.__ddShadow;
  const pill = shadow.querySelector('.pill');
  const wrap = shadow.querySelector('.pillWrap');
  const box = shadow.querySelector('.box');
  pill.textContent = state.label || 'Thinking...';
  const r = state.rect;
  if (r && r.w > 0 && r.h > 0) {
    box.style.display = 'block';
    box.style.left = Math.max(0, r.x - 2) + 'px';
    box.style.top = Math.max(0, r.y - 2) + 'px';
    box.style.width = (r.w + 4) + 'px';
    box.style.height = (r.h + 4) + 'px';
    const px = Math.min(Math.max(12, r.x + r.w - 110), Math.max(12, window.innerWidth - 150));
    const py = Math.min(Math.max(12, r.y + r.h + 8), Math.max(12, window.innerHeight - 40));
    wrap.style.left = px + 'px';
    wrap.style.top = py + 'px';
    wrap.style.right = 'auto';
  } else {
    box.style.display = 'none';
    wrap.style.left = 'auto';
    wrap.style.right = '18px';
    wrap.style.top = '14px';
  }
  return true;
}`

const browserPickerStartScript = `(() => {
  if (window.__devdeckPickerCleanup) window.__devdeckPickerCleanup();
  const host = document.createElement('div');
  host.setAttribute('data-devdeck-overlay', 'picker');
  host.style.cssText = 'position:fixed;inset:0;pointer-events:none;z-index:2147483647;';
  const shadow = host.attachShadow({ mode: 'closed' });
  shadow.innerHTML = '<style>' +
    '.hl{position:fixed;border:2px solid #2563eb;background:rgba(37,99,235,.12);border-radius:4px;display:none;}' +
    '.tip{position:fixed;background:#0f172a;color:#f8fafc;border-radius:6px;padding:3px 8px;font:500 11px/16px "Cascadia Mono","Consolas","Noto Sans SC","Microsoft YaHei UI",ui-monospace,monospace;box-shadow:0 4px 14px rgba(0,0,0,.3);white-space:nowrap;display:none;}' +
    '</style><div class="hl"></div><div class="tip"></div>';
  const hl = shadow.querySelector('.hl');
  const tip = shadow.querySelector('.tip');
  (document.documentElement || document.body).appendChild(host);

  const selectorOf = el => {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const parts = [];
    let cur = el;
    while (cur && cur.nodeType === 1 && parts.length < 4) {
      let seg = cur.tagName.toLowerCase();
      if (cur.id) { parts.unshift('#' + CSS.escape(cur.id)); break; }
      const cls = [...cur.classList].filter(c => c && !c.startsWith('v-')).slice(0, 2);
      if (cls.length) seg += '.' + cls.map(c => CSS.escape(c)).join('.');
      else if (cur.parentElement) {
        const same = [...cur.parentElement.children].filter(s => s.tagName === cur.tagName);
        if (same.length > 1) seg += ':nth-of-type(' + (same.indexOf(cur) + 1) + ')';
      }
      parts.unshift(seg);
      cur = cur.parentElement;
    }
    return parts.join(' > ');
  };

  let lastEl = null;
  const onMove = e => {
    const el = document.elementFromPoint(e.clientX, e.clientY);
    if (!el || el.closest('[data-devdeck-overlay]')) return;
    lastEl = el;
    const r = el.getBoundingClientRect();
    hl.style.display = 'block';
    hl.style.left = r.left + 'px';
    hl.style.top = r.top + 'px';
    hl.style.width = r.width + 'px';
    hl.style.height = r.height + 'px';
    tip.style.display = 'block';
    const cls = [...el.classList].slice(0, 2).map(c => '.' + c).join('');
    tip.textContent = el.tagName.toLowerCase() + (el.id ? '#' + el.id : cls) + ' · ' + Math.round(r.width) + '×' + Math.round(r.height);
    tip.style.left = Math.min(Math.max(8, r.left), Math.max(8, window.innerWidth - 220)) + 'px';
    tip.style.top = (r.top > 28 ? r.top - 26 : r.bottom + 6) + 'px';
  };
  const cleanup = () => {
    window.removeEventListener('mousemove', onMove, true);
    window.removeEventListener('click', onClick, true);
    window.removeEventListener('keydown', onKey, true);
    host.remove();
    delete window.__devdeckPickerCleanup;
  };
  const onClick = e => {
    e.preventDefault();
    e.stopPropagation();
    const el = lastEl || document.elementFromPoint(e.clientX, e.clientY);
    cleanup();
    if (!el) {
      window.__devdeckPick?.(JSON.stringify({ cancelled: true }));
      return;
    }
    const r = el.getBoundingClientRect();
    const info = {
      url: location.href,
      tag: el.tagName.toLowerCase(),
      selector: selectorOf(el),
      role: el.getAttribute('role') || '',
      text: String(el.innerText || el.value || el.getAttribute('aria-label') || '').replace(/\s+/g, ' ').trim().slice(0, 200),
      html: String(el.outerHTML || '').replace(/\s+/g, ' ').trim().slice(0, 500),
      x: Math.round(r.left),
      y: Math.round(r.top),
      width: Math.round(r.width),
      height: Math.round(r.height)
    };
    window.__devdeckPick?.(JSON.stringify(info));
  };
  const onKey = e => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      cleanup();
      window.__devdeckPick?.(JSON.stringify({ cancelled: true }));
    }
  };
  window.__devdeckPickerCleanup = cleanup;
  window.addEventListener('mousemove', onMove, true);
  window.addEventListener('click', onClick, true);
  window.addEventListener('keydown', onKey, true);
  return true;
})()`

const browserPickerStopScript = `(() => {
  if (window.__devdeckPickerCleanup) window.__devdeckPickerCleanup();
  return true;
})()`
