//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	uiShellFlag        = "--ui-shell"
	shellActivateMsg   = 0x8021
	shellThemeMsg      = 0x8022
	shellCloseMsg      = 0x8023
	shellDragMsg       = 0x8024
	shellMinMsg        = 0x8025
	shellToggleMsg     = 0x8026
	shellSyncMsg       = 0x8027
	shellPaintedMsg    = 0x8028
	shellResizeMsg     = 0x8029
	shellFlashMsg      = 0x802a
	shellMarkActiveMsg = 0x802c
	shellAllowFGMsg    = 0x802f
	shellDialogMsg     = 0x8030

	flashwTray      uint32 = 0x00000002
	flashwTimerNoFG uint32 = 0x0000000C

	// 裁剪后台特性，保留 WebView2 默认的 GPU 加速、合成策略和 V8 堆上限。
	webviewTrimArgs = "--renderer-process-limit=1 " +
		"--disable-extensions --disable-background-networking --disable-sync " +
		"--disable-component-update --disable-default-apps --disable-translate " +
		"--disable-features=msEdgeSmartScreen,Translate,OptimizationHints,MediaRouter,CalculateNativeWinOcclusion"
)

var (
	dwmapiDLL               = windows.NewLazySystemDLL("dwmapi.dll")
	gdi32DLL                = windows.NewLazySystemDLL("gdi32.dll")
	procDwmSetWindowAttr    = dwmapiDLL.NewProc("DwmSetWindowAttribute")
	procSetProcessDpiCtx    = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForWindow     = user32.NewProc("GetDpiForWindow")
	procGetSysMetricsForDpi = user32.NewProc("GetSystemMetricsForDpi")
	procReleaseCapture      = user32.NewProc("ReleaseCapture")
	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
	procDrawMascot          = user32.NewProc("DrawIconEx")
	procFillRectShell       = user32.NewProc("FillRect")
	procFlashWindowEx       = user32.NewProc("FlashWindowEx")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procGetAncestor         = user32.NewProc("GetAncestor")
	procIsChild             = user32.NewProc("IsChild")
	procCreateSolidBrushSh  = gdi32DLL.NewProc("CreateSolidBrush")
)

type flashWInfo struct {
	cbSize    uint32
	hwnd      w.HWND
	dwFlags   uint32
	uCount    uint32
	dwTimeout uint32
}

// flashShellWindow 在窗口未处于前台时闪烁任务栏图标，提醒用户查看待审批或已完成任务。
func flashShellWindow(h w.HWND) {
	if h == 0 {
		return
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if w.HWND(fg) == h && !w.IsIconic(h) {
		return
	}
	info := flashWInfo{
		cbSize:  uint32(unsafe.Sizeof(flashWInfo{})),
		hwnd:    h,
		dwFlags: flashwTray | flashwTimerNoFG,
		uCount:  3,
	}
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&info)))
}

var (
	iidController2 = windows.GUID{Data1: 0xc979903e, Data2: 0xd4ca, Data3: 0x4228, Data4: [8]byte{0x92, 0xeb, 0x47, 0xee, 0x3f, 0xa9, 0x6e, 0xab}}
	iidWebView19   = windows.GUID{Data1: 0x6921f954, Data2: 0x79b0, Data3: 0x437f, Data4: [8]byte{0xa9, 0x97, 0xc8, 0x58, 0x11, 0x89, 0x7c, 0x68}}
)

type shellDirective struct {
	Parent  w.HWND          `json:"parent,omitempty"`
	Op      string          `json:"op"`
	URL     string          `json:"url,omitempty"`
	Dark    bool            `json:"dark,omitempty"`
	ID      uint64          `json:"id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type shellProcess struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	in   io.WriteCloser
	job  windows.Handle
	done chan struct{}
}

var (
	shellLaunchMu sync.Mutex
	shellHostMu   sync.Mutex
	activeProc    *shellProcess
)

// webviewRuntimePath 从系统或当前用户的稳定版注册信息定位对应架构的客户端。
func webviewRuntimePath() (string, error) {
	const key = `SOFTWARE\Microsoft\EdgeUpdate\ClientState\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	arch := map[string]string{"amd64": "x64", "386": "x86", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		return "", fmt.Errorf("不支持的 WebView2 架构 %s", runtime.GOARCH)
	}
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		k, err := registry.OpenKey(root, key, registry.QUERY_VALUE|registry.WOW64_32KEY)
		if err != nil {
			continue
		}
		dir, _, err := k.GetStringValue("EBWebView")
		k.Close()
		if err != nil || !filepath.IsAbs(dir) || strings.HasPrefix(dir, `\`) || strings.HasPrefix(dir, "/") {
			continue
		}
		path := filepath.Join(dir, "EBWebView", arch, "EmbeddedBrowserWebView.dll")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", fmt.Errorf("未检测到 WebView2 Runtime")
}

// shellBrowserEnv 为渲染子进程注入精简后的 Chromium 启动参数，不影响主进程。
func shellBrowserEnv(base []string) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS="+webviewTrimArgs)
}

// openShellWindow 复用或启动桌面工作台，将启动错误交给主进程处理。
func openShellWindow() error {
	shellLaunchMu.Lock()
	defer shellLaunchMu.Unlock()

	shellHostMu.Lock()
	if activeProc != nil {
		p := activeProc
		shellHostMu.Unlock()
		if p.send(shellDirective{Op: "activate"}) == nil {
			return nil
		}
		shellHostMu.Lock()
		if activeProc == p {
			activeProc = nil
		}
	}
	shellHostMu.Unlock()

	if _, err := webviewRuntimePath(); err != nil {
		return fmt.Errorf("无法使用 WebView2 运行时：%w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取工作台程序路径失败：%w", err)
	}
	cmd := exec.Command(exe, uiShellFlag)
	cmd.Env = shellBrowserEnv(os.Environ())
	in, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("创建工作台通信管道失败：%w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return fmt.Errorf("创建工作台回传管道失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return fmt.Errorf("启动工作台进程失败：%w", err)
	}
	job := attachKillOnCloseJob(cmd.Process.Pid)
	p := &shellProcess{cmd: cmd, in: in, job: job, done: make(chan struct{})}
	if err := p.send(shellDirective{Op: "init", Parent: wnd, URL: dashboardURL, Dark: desktopDark.Load()}); err != nil {
		_ = in.Close()
		_ = out.Close()
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
		_ = cmd.Wait()
		return fmt.Errorf("发送工作台初始化指令失败：%w", err)
	}
	shellHostMu.Lock()
	activeProc = p
	shellHostMu.Unlock()
	go func() {
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 64<<10), 24<<20)
		for scanner.Scan() {
			handleShellOutboundLine(scanner.Bytes())
		}
	}()
	go func() {
		err := cmd.Wait()
		if p.job != 0 {
			_ = windows.CloseHandle(p.job)
		}
		shellHostMu.Lock()
		if activeProc == p {
			activeProc = nil
			if err != nil {
				w.PostMessage(wnd, w.WM_CLOSE, 0, 0)
			}
		}
		shellHostMu.Unlock()
		notifyShellHostClosed()
		notifyBrowserShellClosed()
		close(p.done)
	}()
	return nil
}

// attachKillOnCloseJob 绑定主进程退出自动清理的 Job Object，防止残留渲染子进程。
func attachKillOnCloseJob(pid int) windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
}

// send 向已运行的无边框壳子进程写入单行 JSON 指令。
func (p *shellProcess) send(d shellDirective) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.in == nil {
		return fmt.Errorf("壳子进程管道已关闭")
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = p.in.Write(append(raw, '\n'))
	return err
}

// syncShellTheme 同步深浅主题到正在显示的无边框壳子窗口。
func syncShellTheme(dark bool) {
	shellHostMu.Lock()
	p := activeProc
	shellHostMu.Unlock()
	if p != nil {
		_ = p.send(shellDirective{Op: "theme", Dark: dark})
	}
}

// closeShellWindow 主进程退出时安全关闭渲染子进程并释放 WebView2 进程树。
func closeShellWindow() {
	shellHostMu.Lock()
	p := activeProc
	activeProc = nil
	shellHostMu.Unlock()
	if p == nil {
		return
	}
	_ = p.send(shellDirective{Op: "close"})
	p.mu.Lock()
	if p.in != nil {
		_ = p.in.Close()
		p.in = nil
	}
	p.mu.Unlock()
	if p.job != 0 {
		_ = windows.TerminateJobObject(p.job, 0)
	}
}

// ==================== 子进程侧：纯 Win32 无边框窗口 + 极简 COM WebView2 ====================

type nccalcsizeParams struct {
	rgrc  [3]w.RECT
	lppos uintptr
}

type shellComObj struct {
	vtbl *[128]uintptr
}

type shellHandler struct {
	vtbl  *[4]uintptr
	shell *uiShell
}

type shellPendingDialog struct {
	id      uint64
	op      string
	payload json.RawMessage
}

type uiShell struct {
	inSizeMove    bool
	lastMove      time.Time
	movePending   bool
	dialogMu      sync.Mutex
	dialogBusy    bool
	pendingDialog *shellPendingDialog
	parent        w.HWND
	hwnd          w.HWND
	dark          bool
	inactive      bool
	url           string
	origin        string
	dpi           int32
	viewHidden    bool
	navigated     bool
	splash        w.HICON
	icons         [2]w.HICON
	splashTimeout *time.Timer
	createEnvProc uintptr
	cacheDir      string
	browser       *browserShell
	controller    *shellComObj
	controller2   *shellComObj
	webview       *shellComObj
	webview19     *shellComObj
	envHandler    *shellHandler
	ctrlHandler   *shellHandler
	scriptHandler *shellHandler
	msgHandler    *shellHandler
	permHandler   *shellHandler
	newWinHandl   *shellHandler
}

var currentShell *uiShell

var (
	shellEnvVtbl    [4]uintptr
	shellCtrlVtbl   [4]uintptr
	shellScriptVtbl [4]uintptr
	shellMsgVtbl    [4]uintptr
	shellPermVtbl   [4]uintptr
	shellNewWVtbl   [4]uintptr
	shellVtblOnce   sync.Once
)

func initShellVtbls() {
	shellVtblOnce.Do(func() {
		qi := syscall.NewCallback(func(this *shellHandler, riid uintptr, ppv **shellHandler) uintptr {
			if ppv != nil {
				*ppv = this
			}
			return 0
		})
		ref := syscall.NewCallback(func(this *shellHandler) uintptr { return 1 })
		shellEnvVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onEnvCompleted)}
		shellCtrlVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onControllerCompleted)}
		shellScriptVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onInitScriptCompleted)}
		shellMsgVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onWebMessageReceived)}
		shellPermVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onPermissionRequested)}
		shellNewWVtbl = [4]uintptr{qi, ref, ref, syscall.NewCallback(onNewWindowRequested)}
	})
}

// navigateInitial 在主壳初始化脚本就绪后发起首次导航并聚焦工作台。
func (s *uiShell) navigateInitial() {
	if s == nil || s.webview == nil || s.controller == nil || s.navigated {
		return
	}
	s.navigated = true
	syscall.SyscallN(s.webview.vtbl[5], uintptr(unsafe.Pointer(s.webview)), uintptr(unsafe.Pointer(u(s.url))))
	syscall.SyscallN(s.controller.vtbl[12], uintptr(unsafe.Pointer(s.controller)), 0) // MoveFocus(PROGRAMMATIC)
}

// onInitScriptCompleted 在文档初始化脚本注册完成后再导航，避免竞态漏注入原生壳标记。
func onInitScriptCompleted(this *shellHandler, hr uintptr, id *uint16) uintptr {
	if this != nil && this.shell != nil {
		this.shell.navigateInitial()
	}
	return 0
}

// onEnvCompleted 创建窗口控制器，同步和异步初始化错误均通知消息循环退出。
func onEnvCompleted(this *shellHandler, hr uintptr, env *shellComObj) uintptr {
	s := this.shell
	if int32(hr) < 0 || env == nil {
		w.PostQuitMessage(1)
		return 0
	}
	// ICoreWebView2Environment::CreateCoreWebView2Controller (vtable[3])
	result, _, _ := syscall.SyscallN(env.vtbl[3], uintptr(unsafe.Pointer(env)), uintptr(s.hwnd), uintptr(unsafe.Pointer(s.ctrlHandler)))
	if int32(result) < 0 {
		w.PostQuitMessage(1)
	}
	return 0
}

func onControllerCompleted(this *shellHandler, hr uintptr, ctrl *shellComObj) uintptr {
	s := this.shell
	if int32(hr) < 0 || ctrl == nil {
		w.PostQuitMessage(1)
		return 0
	}
	ctrlPtr := uintptr(unsafe.Pointer(ctrl))
	syscall.SyscallN(ctrl.vtbl[1], ctrlPtr) // AddRef
	s.controller = ctrl

	// QueryInterface -> ICoreWebView2Controller2 设置无白闪背景色。
	var ctrl2 *shellComObj
	r, _, _ := syscall.SyscallN(ctrl.vtbl[0], ctrlPtr, uintptr(unsafe.Pointer(&iidController2)), uintptr(unsafe.Pointer(&ctrl2)))
	if int32(r) >= 0 && ctrl2 != nil {
		s.controller2 = ctrl2
		s.applyWebViewBg()
	}

	// get_CoreWebView2 (vtable[25])
	var wv *shellComObj
	r, _, _ = syscall.SyscallN(ctrl.vtbl[25], ctrlPtr, uintptr(unsafe.Pointer(&wv)))
	if int32(r) < 0 || wv == nil {
		w.PostQuitMessage(1)
		return 0
	}
	wvPtr := uintptr(unsafe.Pointer(wv))
	syscall.SyscallN(wv.vtbl[1], wvPtr) // AddRef
	s.webview = wv

	// 配置精简与安全项：禁用状态栏、禁用默认右键菜单、禁用开发者工具。
	var st *shellComObj
	r, _, _ = syscall.SyscallN(wv.vtbl[3], wvPtr, uintptr(unsafe.Pointer(&st)))
	if int32(r) >= 0 && st != nil {
		stPtr := uintptr(unsafe.Pointer(st))
		syscall.SyscallN(st.vtbl[10], stPtr, 0) // put_IsStatusBarEnabled(false)
		syscall.SyscallN(st.vtbl[12], stPtr, 0) // put_AreDevToolsEnabled(false)
		syscall.SyscallN(st.vtbl[14], stPtr, 0) // put_AreDefaultContextMenusEnabled(false)
		syscall.SyscallN(st.vtbl[2], stPtr)     // Release
	}

	// QueryInterface -> ICoreWebView2_19 启用低内存目标等级（COREWEBVIEW2_MEMORY_USAGE_TARGET_LEVEL_LOW = 1）。
	var wv19 *shellComObj
	r, _, _ = syscall.SyscallN(wv.vtbl[0], wvPtr, uintptr(unsafe.Pointer(&iidWebView19)), uintptr(unsafe.Pointer(&wv19)))
	if int32(r) >= 0 && wv19 != nil {
		s.webview19 = wv19
		syscall.SyscallN(wv19.vtbl[120], uintptr(unsafe.Pointer(wv19)), 1)
	}

	var token uint64
	syscall.SyscallN(wv.vtbl[23], wvPtr, uintptr(unsafe.Pointer(s.permHandler)), uintptr(unsafe.Pointer(&token))) // add_PermissionRequested
	syscall.SyscallN(wv.vtbl[34], wvPtr, uintptr(unsafe.Pointer(s.msgHandler)), uintptr(unsafe.Pointer(&token)))  // add_WebMessageReceived
	syscall.SyscallN(wv.vtbl[44], wvPtr, uintptr(unsafe.Pointer(s.newWinHandl)), uintptr(unsafe.Pointer(&token))) // add_NewWindowRequested

	s.resizeWebView()
	s.setViewHidden(w.IsIconic(s.hwnd))
	if s.splash != 0 {
		// 连接或页面脚本异常时仍允许用户看到错误页和窗口控件。
		hwnd := s.hwnd
		s.splashTimeout = time.AfterFunc(10*time.Second, func() { w.PostMessage(hwnd, shellPaintedMsg, 0, 0) })
	}
	// 仅在无边框主窗口注入宿主标记，避免内置预览浏览器中的页面误判为桌面主壳。
	initScript := "window.__orvixShell=true;"
	hrScript, _, _ := syscall.SyscallN(wv.vtbl[27], wvPtr, uintptr(unsafe.Pointer(u(initScript))), uintptr(unsafe.Pointer(s.scriptHandler)))
	if int32(hrScript) < 0 {
		s.navigateInitial()
	}
	return 0
}

// validateShellURL 仅放行本机回环 HTTP 地址，返回规范化的 origin。
func validateShellURL(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") {
		return "", fmt.Errorf("仅允许加载本机回环地址")
	}
	return parsed.Scheme + "://" + parsed.Host + "/", nil
}

// sameShellOrigin 检查页面或消息来源是否与当前本地工作台同源。
func sameShellOrigin(raw, origin string) bool {
	if origin == "" {
		return false
	}
	return strings.HasPrefix(raw, origin) || raw == strings.TrimSuffix(origin, "/")
}

// packWebViewColor 按 COREWEBVIEW2_COLOR 的 {A, R, G, B} 字节顺序打包颜色值。
func packWebViewColor(a, r, g, b byte) uint32 {
	return uint32(a) | uint32(r)<<8 | uint32(g)<<16 | uint32(b)<<24
}

func onPermissionRequested(this *shellHandler, sender uintptr, args *shellComObj) uintptr {
	s := this.shell
	if args == nil {
		return 0
	}
	argsPtr := uintptr(unsafe.Pointer(args))
	var uriPtr *uint16
	syscall.SyscallN(args.vtbl[3], argsPtr, uintptr(unsafe.Pointer(&uriPtr)))
	uri := ""
	if uriPtr != nil {
		uri = windows.UTF16PtrToString(uriPtr)
		windows.CoTaskMemFree(unsafe.Pointer(uriPtr))
	}
	var kind uint32
	syscall.SyscallN(args.vtbl[4], argsPtr, uintptr(unsafe.Pointer(&kind)))
	// 仅允许同源页面读取剪贴板，支持自定义右键菜单的粘贴功能。
	if kind == 6 && sameShellOrigin(uri, s.origin) {
		syscall.SyscallN(args.vtbl[7], argsPtr, 1) // CoreWebView2PermissionStateAllow
	}
	return 0
}

func onNewWindowRequested(this *shellHandler, sender uintptr, args *shellComObj) uintptr {
	if args == nil {
		return 0
	}
	argsPtr := uintptr(unsafe.Pointer(args))
	var uriPtr *uint16
	syscall.SyscallN(args.vtbl[3], argsPtr, uintptr(unsafe.Pointer(&uriPtr)))
	uri := ""
	if uriPtr != nil {
		uri = windows.UTF16PtrToString(uriPtr)
		windows.CoTaskMemFree(unsafe.Pointer(uriPtr))
	}
	syscall.SyscallN(args.vtbl[6], argsPtr, 1) // put_Handled(true)
	if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
		go func() { _ = openURL(uri) }()
	}
	return 0
}

// setViewHidden 通知 WebView2 暂停不可见页面的合成和前台刷新，保留后台任务连接。
func (s *uiShell) setViewHidden(hidden bool) {
	if s.controller == nil {
		return
	}
	visible := uintptr(1)
	if hidden {
		visible = 0
	}
	syscall.SyscallN(s.controller.vtbl[4], uintptr(unsafe.Pointer(s.controller)), visible)
	s.viewHidden = hidden
	if s.browser != nil {
		s.browser.onHostHidden(hidden)
	}
}

// onWebMessageReceived 将前端窗口操作转交宿主消息线程。
func onWebMessageReceived(this *shellHandler, sender uintptr, args *shellComObj) uintptr {
	s := this.shell
	if args == nil {
		return 0
	}
	argsPtr := uintptr(unsafe.Pointer(args))
	var srcPtr *uint16
	syscall.SyscallN(args.vtbl[3], argsPtr, uintptr(unsafe.Pointer(&srcPtr)))
	src := ""
	if srcPtr != nil {
		src = windows.UTF16PtrToString(srcPtr)
		windows.CoTaskMemFree(unsafe.Pointer(srcPtr))
	}
	if !sameShellOrigin(src, s.origin) {
		return 0
	}
	var msgPtr *uint16
	r, _, _ := syscall.SyscallN(args.vtbl[5], argsPtr, uintptr(unsafe.Pointer(&msgPtr)))
	if int32(r) < 0 || msgPtr == nil {
		r, _, _ = syscall.SyscallN(args.vtbl[4], argsPtr, uintptr(unsafe.Pointer(&msgPtr)))
	}
	if int32(r) < 0 || msgPtr == nil {
		return 0
	}
	raw := windows.UTF16PtrToString(msgPtr)
	windows.CoTaskMemFree(unsafe.Pointer(msgPtr))

	var q struct {
		Op       string `json:"op"`
		Dir      string `json:"dir"`
		Dark     *bool  `json:"dark"`
		Visible  bool   `json:"visible"`
		PaneOpen bool   `json:"paneOpen"`
		Left     int32  `json:"left"`
		Top      int32  `json:"top"`
		Right    int32  `json:"right"`
		Bottom   int32  `json:"bottom"`
	}
	if json.Unmarshal([]byte(raw), &q) != nil {
		return 0
	}
	// 所有窗口操作异步投递到宿主消息循环，避免在 COM 回调内触发模态拖拽或重入。
	switch q.Op {
	case "browserLayout":
		if s.browser != nil {
			s.browser.enqueue(0, browserShellReq{
				Op:       "layout",
				Visible:  q.Visible,
				PaneOpen: q.PaneOpen,
				Left:     q.Left,
				Top:      q.Top,
				Right:    q.Right,
				Bottom:   q.Bottom,
			})
		}
	case "painted":
		w.PostMessage(s.hwnd, shellPaintedMsg, 0, 0)
	case "drag":
		w.PostMessage(s.hwnd, shellDragMsg, 0, 0)
	case "resize":
		if ht := shellResizeHit(q.Dir); ht != 0 {
			w.PostMessage(s.hwnd, shellResizeMsg, ht, 0)
		}
	case "minimize":
		w.PostMessage(s.hwnd, shellMinMsg, 0, 0)
	case "toggle":
		w.PostMessage(s.hwnd, shellToggleMsg, 0, 0)
	case "close":
		w.PostMessage(s.hwnd, w.WM_CLOSE, 0, 0)
	case "localUpdate":
		w.PostMessage(s.parent, localUpdateMsg, 0, 0)
	case "sync":
		w.PostMessage(s.hwnd, shellSyncMsg, 0, 0)
	case "active":
		w.PostMessage(s.hwnd, shellMarkActiveMsg, 0, 0)
	case "theme":
		if q.Dark != nil {
			val := uintptr(0)
			if *q.Dark {
				val = 1
			}
			w.PostMessage(s.hwnd, shellThemeMsg, val, 0)
		}
	case "flash":
		w.PostMessage(s.hwnd, shellFlashMsg, 0, 0)
	}
	return 0
}

func (s *uiShell) updateIcons() {
	// WM_SETICON 的 ICON_SMALL 和 ICON_BIG 分别为 0、1。
	for kind, size := range []int32{16, 32} {
		icon := buildAppIcon(s.px(size))
		if icon == 0 {
			continue
		}
		w.SendMessage(s.hwnd, w.WM_SETICON, uintptr(kind), uintptr(icon))
		if old := s.icons[kind]; old != 0 {
			w.DestroyIcon(old)
		}
		s.icons[kind] = icon
	}
}

func (s *uiShell) px(v int32) int32 {
	dpi := s.dpi
	if dpi <= 0 {
		dpi = 96
	}
	return (v*dpi + 48) / 96
}

// backgroundGray 让启动画面和 WebView2 底色与工作台的 --bg 保持一致。
func (s *uiShell) backgroundGray() byte {
	if s.dark {
		return 0x1C
	}
	return 0xFF
}

// applyWebViewBg 在页面首帧和切换主题时同步浏览器底色。
func (s *uiShell) applyWebViewBg() {
	if s.controller2 == nil {
		return
	}
	gray := s.backgroundGray()
	col := packWebViewColor(0xFF, gray, gray, gray)
	syscall.SyscallN(s.controller2.vtbl[27], uintptr(unsafe.Pointer(s.controller2)), uintptr(col))
}

// applyDwm 同步深浅色属性、Win11 圆角与 1dp 主题外框，阴影与半屏贴边交由系统原生非客户区处理。
func (s *uiShell) applyDwm() {
	if s.hwnd == 0 {
		return
	}
	round := uint32(2) // DWMWCP_ROUND
	procDwmSetWindowAttr.Call(uintptr(s.hwnd), 33, uintptr(unsafe.Pointer(&round)), 4)
	darkVal := uint32(0)
	border := uint32(0x00D6D6D6) // 浅色激活窗口外框
	if s.inactive {
		border = 0x00E4E4E4 // 浅色失焦窗口外框
	}
	if s.dark {
		darkVal = 1
		border = 0x003E3E3E // 深色激活窗口外框
		if s.inactive {
			border = 0x002C2C2C // 深色失焦窗口外框
		}
	}
	procDwmSetWindowAttr.Call(uintptr(s.hwnd), 20, uintptr(unsafe.Pointer(&darkVal)), 4)
	procDwmSetWindowAttr.Call(uintptr(s.hwnd), 34, uintptr(unsafe.Pointer(&border)), 4)
}

// shellWebViewBounds 计算 WebView2 布局区域：始终铺满客户区以消除非最大化外白框，启动图期间暂移出可视区。
func shellWebViewBounds(client w.RECT, splash bool) w.RECT {
	if splash {
		client.Left -= client.Right
		client.Right = 0
	}
	return client
}

// resizeWebView 让 WebView2 与客户区边缘完全贴合，首帧完成后再原位显示。
func (s *uiShell) resizeWebView() {
	if s.controller == nil || s.hwnd == 0 {
		return
	}
	var rc w.RECT
	w.GetClientRect(s.hwnd, &rc)
	rc = shellWebViewBounds(rc, s.splash != 0)
	syscall.SyscallN(s.controller.vtbl[6], uintptr(unsafe.Pointer(s.controller)), uintptr(unsafe.Pointer(&rc)))
}

func (s *uiShell) notifyMaximized() {
	if s.webview == nil {
		return
	}
	flag := "false"
	if w.IsZoomed(s.hwnd) {
		flag = "true"
	}
	script := "window.receiveWindowState && window.receiveWindowState(" + flag + ")"
	syscall.SyscallN(s.webview.vtbl[29], uintptr(unsafe.Pointer(s.webview)), uintptr(unsafe.Pointer(u(script))), 0)
}

// isShellWindowOrOwned 判断目标窗口是否就是本宿主窗口，或其子窗口与附属弹层。
func isShellWindowOrOwned(shellHWND, target w.HWND) bool {
	if shellHWND == 0 || target == 0 {
		return false
	}
	if target == shellHWND {
		return true
	}
	if child, _, _ := procIsChild.Call(uintptr(shellHWND), uintptr(target)); child != 0 {
		return true
	}
	if procGetAncestor.Find() == nil {
		const gaRootOwner = 3
		if owner, _, _ := procGetAncestor.Call(uintptr(target), gaRootOwner); w.HWND(owner) == shellHWND {
			return true
		}
	}
	return false
}

// notifyActive 同步窗口激活/失焦状态到前端与 DWM 外框，实现 macOS 风格后台柔化效果。
func (s *uiShell) notifyActive(active bool) {
	nextInactive := !active
	if s.inactive != nextInactive {
		s.inactive = nextInactive
		s.applyDwm()
	}
	if s.webview == nil {
		return
	}
	flag := "false"
	if active {
		flag = "true"
	}
	script := "window.receiveWindowActive && window.receiveWindowActive(" + flag + ")"
	syscall.SyscallN(s.webview.vtbl[29], uintptr(unsafe.Pointer(s.webview)), uintptr(unsafe.Pointer(u(script))), 0)
}

func (s *uiShell) releaseCOM() {
	if s.browser != nil {
		s.browser.release()
		s.browser = nil
	}
	if s.controller != nil {
		syscall.SyscallN(s.controller.vtbl[24], uintptr(unsafe.Pointer(s.controller))) // Close
		syscall.SyscallN(s.controller.vtbl[2], uintptr(unsafe.Pointer(s.controller)))  // Release
		s.controller = nil
	}
	if s.controller2 != nil {
		syscall.SyscallN(s.controller2.vtbl[2], uintptr(unsafe.Pointer(s.controller2)))
		s.controller2 = nil
	}
	if s.webview19 != nil {
		syscall.SyscallN(s.webview19.vtbl[2], uintptr(unsafe.Pointer(s.webview19)))
		s.webview19 = nil
	}
	if s.webview != nil {
		syscall.SyscallN(s.webview.vtbl[2], uintptr(unsafe.Pointer(s.webview)))
		s.webview = nil
	}
}

// shellFrameInsets 计算窗口左右与底部的系统不可见缩放框厚度，按当前 DPI 换算。
func shellFrameInsets(h w.HWND) (int32, int32) {
	dpi := int32(96)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(uintptr(h)); d > 0 {
			dpi = int32(d)
		}
	}
	if procGetSysMetricsForDpi.Find() == nil {
		fx, _, _ := procGetSysMetricsForDpi.Call(32, uintptr(dpi))  // SM_CXFRAME
		fy, _, _ := procGetSysMetricsForDpi.Call(33, uintptr(dpi))  // SM_CYFRAME
		pad, _, _ := procGetSysMetricsForDpi.Call(92, uintptr(dpi)) // SM_CXPADDEDBORDER
		return int32(fx + pad), int32(fy + pad)
	}
	pad := w.GetSystemMetrics(92)
	return w.GetSystemMetrics(32) + pad, w.GetSystemMetrics(33) + pad
}

// shellResizeHit 将前端顶部缩放方向映射为 Win32 命中测试码。
func shellResizeHit(dir string) uintptr {
	switch dir {
	case "top":
		return w.HTTOP
	case "topLeft":
		return w.HTTOPLEFT
	case "topRight":
		return w.HTTOPRIGHT
	default:
		return 0
	}
}

// shellHitTest 计算无边框窗口边缘缩放热区，最大化时全交由客户区。
func shellHitTest(h w.HWND, s *uiShell, x, y int32) uintptr {
	if w.IsZoomed(h) || s == nil {
		return w.HTCLIENT
	}
	var rc w.RECT
	w.GetWindowRect(h, &rc)
	fx, fy := shellFrameInsets(h)
	topEdge := max(int32(4), s.px(4))
	corner := max(s.px(12), fx+s.px(6))
	onL := x < rc.Left+fx
	onR := x >= rc.Right-fx
	onT := y < rc.Top+topEdge
	onB := y >= rc.Bottom-fy
	if (onT || onL) && y < rc.Top+corner && x < rc.Left+corner {
		return w.HTTOPLEFT
	}
	if (onT || onR) && y < rc.Top+corner && x >= rc.Right-corner {
		return w.HTTOPRIGHT
	}
	if (onB || onL) && y >= rc.Bottom-corner && x < rc.Left+corner {
		return w.HTBOTTOMLEFT
	}
	if (onB || onR) && y >= rc.Bottom-corner && x >= rc.Right-corner {
		return w.HTBOTTOMRIGHT
	}
	if onT {
		return w.HTTOP
	}
	if onB {
		return w.HTBOTTOM
	}
	if onL {
		return w.HTLEFT
	}
	if onR {
		return w.HTRIGHT
	}
	return w.HTCLIENT
}

// shellWndProc 处理无边框宿主窗口的非客户区计算、8 向缩放、深浅背景与释放。
func shellWndProc(h w.HWND, msg uint32, a uintptr, b unsafe.Pointer) uintptr {
	s := currentShell
	switch msg {
	case shellSnipMsg:
		if s != nil && s.webview != nil && s.splash == 0 {
			startSnip(a != 0)
		}
		return 0
	case shellSnipReadyMsg:
		if s != nil {
			s.deliverSnip()
		}
		return 0
	case w.WM_NCCALCSIZE:
		if a != 0 && b != nil {
			// 保留系统左右与底部不可见缩放框以兼容半屏贴靠和原生阴影，仅最大化时扣除顶部溢出。
			fx, fy := shellFrameInsets(h)
			params := (*nccalcsizeParams)(b)
			rc := &params.rgrc[0]
			if rc.Right-rc.Left > fx*2 {
				rc.Left += fx
				rc.Right -= fx
			}
			topInset := int32(0)
			if w.IsZoomed(h) {
				topInset = fy
			}
			if rc.Bottom-rc.Top > fy+topInset {
				rc.Top += topInset
				rc.Bottom -= fy
			}
			return 0
		}
	case w.WM_NCHITTEST:
		if w.IsZoomed(h) {
			return w.HTCLIENT
		}
		if hit := w.DefWindowProc(h, msg, a, uintptr(b)); hit != w.HTCLIENT {
			return hit
		}
		lp := uintptr(b)
		return shellHitTest(h, s, int32(int16(lp)), int32(int16(lp>>16)))
	case w.WM_GETMINMAXINFO:
		if b != nil && s != nil {
			mi := (*w.MINMAXINFO)(b)
			// 兼容高分屏 1536dp/1280dp 逻辑宽度下的半屏贴靠，避免最小宽度超出半屏。
			mi.PtMinTrackSize = w.POINT{X: s.px(640), Y: s.px(480)}
			return 0
		}
	case w.WM_ERASEBKGND:
		return 1
	case w.WM_PAINT:
		var ps w.PAINTSTRUCT
		hdc := w.BeginPaint(h, &ps)
		if hdc != 0 && s != nil {
			var rc w.RECT
			w.GetClientRect(h, &rc)
			mainCol := uintptr(s.backgroundGray()) * 0x010101 // 灰度填充 COLORREF 的 B、G、R 三个通道
			mainBrush, _, _ := procCreateSolidBrushSh.Call(mainCol)
			if mainBrush != 0 {
				procFillRectShell.Call(uintptr(hdc), uintptr(unsafe.Pointer(&rc)), mainBrush)
				w.DeleteObject(w.HGDIOBJ(mainBrush))
			}
			if s.splash != 0 {
				size := min(s.px(152), rc.Right, rc.Bottom)
				if size > 0 {
					procDrawMascot.Call(uintptr(hdc), uintptr((rc.Right-size)/2), uintptr((rc.Bottom-size)/2), uintptr(s.splash), uintptr(size), uintptr(size), 0, 0, 3)
				}
			}
		}
		w.EndPaint(h, &ps)
		return 0
	case w.WM_SHOWWINDOW:
		if s != nil {
			s.setViewHidden(a == 0 || w.IsIconic(h))
		}
	case w.WM_SIZE:
		if s != nil {
			const sizeMinimized = 1 // WM_SIZE 的 SIZE_MINIMIZED 通知。
			minimized := a == sizeMinimized
			if minimized != s.viewHidden {
				s.setViewHidden(minimized)
			}
			if minimized {
				return 0
			}
			if procGetDpiForWindow.Find() == nil {
				if d, _, _ := procGetDpiForWindow.Call(uintptr(h)); d > 0 {
					s.dpi = int32(d)
				}
			}
			if s.splash != 0 {
				w.InvalidateRect(h, nil, false)
			}
			s.resizeWebView()
			if s.browser != nil {
				s.browser.syncLayout()
			}
			s.notifyMaximized()
		}
		return 0
	case 0x02E0: // WM_DPICHANGED
		if s != nil && b != nil {
			s.dpi = int32(a & 0xFFFF)
			s.updateIcons()
			rc := (*w.RECT)(b)
			w.SetWindowPos(h, 0, rc.Left, rc.Top, rc.Right-rc.Left, rc.Bottom-rc.Top, w.SWP_NOZORDER|w.SWP_NOACTIVATE)
			s.resizeWebView()
			if s.browser != nil {
				s.browser.syncLayout()
			}
		}
		return 0
	case w.WM_ENTERSIZEMOVE:
		if s != nil {
			s.inSizeMove = true
			s.lastMove = time.Time{}
		}
		return 0
	case w.WM_EXITSIZEMOVE:
		if s == nil {
			return 0
		}
		s.inSizeMove = false
		if !s.movePending {
			return 0
		}
		s.movePending = false
		fallthrough
	case w.WM_MOVE:
		// 拖动时合并同一帧内的 COM 调用，退出移动循环时补发末次位置。
		if s != nil && s.inSizeMove {
			now := time.Now()
			s.movePending = now.Sub(s.lastMove) < 16*time.Millisecond
			if s.movePending {
				return 0
			}
			s.lastMove = now
		}
		if s != nil && s.controller != nil {
			syscall.SyscallN(s.controller.vtbl[23], uintptr(unsafe.Pointer(s.controller))) // NotifyParentWindowPositionChanged
		}
		if s != nil && s.browser != nil {
			s.browser.notifyParentMoved()
		}
		return 0
	case w.WM_ACTIVATE:
		active := a&0xFFFF != 0
		if !active && b != nil && isShellWindowOrOwned(h, w.HWND(uintptr(b))) {
			active = true
		}
		if active && s != nil && s.controller != nil {
			syscall.SyscallN(s.controller.vtbl[12], uintptr(unsafe.Pointer(s.controller)), 0) // MoveFocus
		}
		if s != nil {
			s.notifyActive(active)
		}
		return 0
	case shellActivateMsg:
		if w.IsIconic(h) {
			w.ShowWindow(h, w.SW_RESTORE)
		} else {
			w.ShowWindow(h, w.SW_SHOW)
		}
		w.SetForegroundWindow(h)
		if s != nil {
			s.notifyActive(true)
		}
		return 0
	case shellDragMsg:
		if st, _, _ := procGetAsyncKeyState.Call(uintptr(w.VK_LBUTTON)); st&0x8000 != 0 {
			procReleaseCapture.Call()
			w.SendMessage(h, w.WM_NCLBUTTONDOWN, w.HTCAPTION, 0)
		}
		return 0
	case shellResizeMsg:
		if !w.IsZoomed(h) && a != 0 {
			if st, _, _ := procGetAsyncKeyState.Call(uintptr(w.VK_LBUTTON)); st&0x8000 != 0 {
				procReleaseCapture.Call()
				w.SendMessage(h, w.WM_NCLBUTTONDOWN, a, 0)
			}
		}
		return 0
	case shellMinMsg:
		w.ShowWindow(h, w.SW_MINIMIZE)
		return 0
	case shellToggleMsg:
		if w.IsZoomed(h) {
			w.ShowWindow(h, w.SW_RESTORE)
		} else {
			w.ShowWindow(h, w.SW_MAXIMIZE)
		}
		return 0
	case shellPaintedMsg:
		if s != nil && s.splash != 0 {
			s.clearSplash()
			s.resizeWebView()
			if s.browser != nil {
				s.browser.syncLayout()
			}
			w.InvalidateRect(h, nil, false)
			fg, _, _ := procGetForegroundWindow.Call()
			s.notifyActive(isShellWindowOrOwned(h, w.HWND(fg)))
		}
		return 0
	case shellSyncMsg:
		if s != nil {
			s.notifyMaximized()
			fg, _, _ := procGetForegroundWindow.Call()
			s.notifyActive(isShellWindowOrOwned(h, w.HWND(fg)))
		}
		return 0
	case shellMarkActiveMsg:
		if s != nil && s.inactive {
			s.inactive = false
			s.applyDwm()
		}
		return 0
	case shellThemeMsg:
		if s != nil {
			next := a != 0
			if s.dark != next {
				s.dark = next
				s.applyDwm()
				s.applyWebViewBg()
				if s.browser != nil {
					s.browser.applyTheme()
				}
				w.InvalidateRect(h, nil, true)
			}
		}
		return 0
	case shellFlashMsg:
		flashShellWindow(h)
		return 0
	case shellAllowFGMsg:
		ok := allowAnyForeground()
		raw, _ := json.Marshal(map[string]bool{"ok": ok})
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: uint64(a), Result: raw})
		return 0
	case shellDialogMsg:
		if s != nil {
			s.runPendingDialog(h)
		}
		return 0
	case shellBrowserMsg:
		if s != nil && s.browser != nil {
			s.browser.drainQueue()
		}
		return 0
	case w.WM_CLOSE:
		// 用户关闭时通知主进程退出，管道关闭不触发应用退出。
		if s != nil && s.parent != 0 {
			w.PostMessage(s.parent, shellUserCloseMsg, 0, 0)
		}
		fallthrough
	case shellCloseMsg:
		w.DestroyWindow(h)
		return 0
	case w.WM_DESTROY:
		if snip != nil {
			w.DestroyWindow(snip.hwnd)
		}
		if s != nil {
			s.releaseCOM()
		}
		w.PostQuitMessage(0)
		return 0
	}
	return w.DefWindowProc(h, msg, a, uintptr(b))
}

// enqueueDialog 串行接收主进程对话框请求，已有模态框打开时立即返回繁忙状态。
func (s *uiShell) enqueueDialog(id uint64, op string, payload json.RawMessage) {
	s.dialogMu.Lock()
	if s.dialogBusy {
		s.dialogMu.Unlock()
		msg := "选择器繁忙"
		if op == "pickFolders" {
			msg = "目录选择器繁忙"
		}
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: id, Error: msg})
		return
	}
	s.dialogBusy = true
	s.pendingDialog = &shellPendingDialog{id: id, op: op, payload: payload}
	hwnd := s.hwnd
	s.dialogMu.Unlock()
	w.PostMessage(hwnd, shellDialogMsg, 0, 0)
}

// runPendingDialog 在可见宿主窗口的 STA 界面线程执行原生模态对话框，确保居中置前。
func (s *uiShell) runPendingDialog(owner w.HWND) {
	s.dialogMu.Lock()
	req := s.pendingDialog
	s.pendingDialog = nil
	s.dialogMu.Unlock()
	if req == nil {
		return
	}
	defer func() {
		s.dialogMu.Lock()
		s.dialogBusy = false
		s.dialogMu.Unlock()
	}()
	if owner != 0 && w.IsIconic(owner) {
		w.ShowWindow(owner, w.SW_RESTORE)
	}
	switch req.op {
	case "pickFolders":
		var q shellFolderDialogReq
		if err := json.Unmarshal(req.payload, &q); err != nil {
			writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Error: err.Error()})
			return
		}
		dirs := pickFoldersWithOwner(owner, q.Title, q.Multi)
		raw, _ := json.Marshal(shellFolderDialogResp{Dirs: dirs})
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Result: raw})
	case "agentDialog":
		var q shellAgentDialogReq
		if err := json.Unmarshal(req.payload, &q); err != nil {
			writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Error: err.Error()})
			return
		}
		path, err := agentDialog(uintptr(owner), q.Kind)
		if err != nil {
			writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Error: err.Error()})
			return
		}
		raw, _ := json.Marshal(shellAgentDialogResp{Path: path})
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Result: raw})
	case "confirmExec":
		var q shellConfirmExecReq
		if err := json.Unmarshal(req.payload, &q); err != nil {
			writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Error: err.Error()})
			return
		}
		approved := confirmRunExecutable(owner, q.Path)
		raw, _ := json.Marshal(shellConfirmExecResp{Approved: approved})
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Result: raw})
	default:
		writeShellOutbound(shellOutbound{Kind: "host-resp", ID: req.id, Error: "不支持的对话框指令"})
	}
}

// clearSplash 在界面就绪或窗口关闭时释放启动图和一次性超时保护。
func (s *uiShell) clearSplash() {
	if s.splashTimeout != nil {
		s.splashTimeout.Stop()
		s.splashTimeout = nil
	}
	if s.splash != 0 {
		w.DestroyIcon(s.splash)
		s.splash = 0
	}
}

// runUIShell 在独立子进程运行工作台，向调用方报告 WebView2 异步初始化失败。
func runUIShell() error {
	runtime.LockOSThread()
	if procSetProcessDpiCtx.Find() == nil {
		procSetProcessDpiCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	}
	w.OleInitialize()
	defer w.OleUninitialize()

	reader := bufio.NewReader(os.Stdin)
	firstLine, err := reader.ReadBytes('\n')
	if err != nil {
		return err
	}
	var initCfg shellDirective
	if err := json.Unmarshal(firstLine, &initCfg); err != nil || initCfg.Op != "init" || initCfg.URL == "" {
		return fmt.Errorf("无效的启动指令")
	}
	origin, err := validateShellURL(initCfg.URL)
	if err != nil {
		return err
	}

	dllPath, err := webviewRuntimePath()
	if err != nil {
		return err
	}
	dll, err := windows.LoadLibraryEx(dllPath, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return fmt.Errorf("加载 WebView2 Runtime: %w", err)
	}
	// COM 回调可能持续到线程反初始化，由独立窗口进程退出时释放模块。
	createEnvProc, err := windows.GetProcAddress(dll, "CreateWebViewEnvironmentWithOptionsInternal")
	if err != nil {
		return err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	dataDir := filepath.Join(cacheDir, "Orvix", "WebView2Shell")

	initShellVtbls()
	inst := w.GetModuleHandle(nil)

	clsName := u("Orvix.FramelessShell.01")
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: clsName,
		LpfnWndProc:   syscall.NewCallback(shellWndProc),
		HCursor:       w.LoadCursor(0, w.MAKEINTRESOURCE(32512)),
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	if w.RegisterClassEx(&cls) == 0 {
		return syscall.GetLastError()
	}

	s := &uiShell{
		parent:        initCfg.Parent,
		dark:          initCfg.Dark,
		url:           initCfg.URL,
		origin:        origin,
		dpi:           96,
		createEnvProc: createEnvProc,
		cacheDir:      cacheDir,
	}
	s.envHandler = &shellHandler{vtbl: &shellEnvVtbl, shell: s}
	s.ctrlHandler = &shellHandler{vtbl: &shellCtrlVtbl, shell: s}
	s.scriptHandler = &shellHandler{vtbl: &shellScriptVtbl, shell: s}
	s.msgHandler = &shellHandler{vtbl: &shellMsgVtbl, shell: s}
	s.permHandler = &shellHandler{vtbl: &shellPermVtbl, shell: s}
	s.newWinHandl = &shellHandler{vtbl: &shellNewWVtbl, shell: s}
	currentShell = s
	defer func() { currentShell = nil }()

	screenW, screenH := w.GetSystemMetrics(0), w.GetSystemMetrics(1)
	winW := min(int32(1240), max(int32(860), screenW*4/5))
	winH := min(int32(820), max(int32(600), screenH*4/5))
	if screenW > 1800 {
		// 高分屏自动按系统 DPI 放宽初始物理像素尺寸。
		winW = min(screenW*3/4, screenW-120)
		winH = min(screenH*4/5, screenH-120)
	}
	hwnd := w.CreateWindowEx(
		0, clsName, u("Orvix"),
		w.WS_OVERLAPPEDWINDOW|w.WS_CLIPCHILDREN,
		(screenW-winW)/2, (screenH-winH)/2, winW, winH,
		0, 0, inst, nil,
	)
	if hwnd == 0 {
		return syscall.GetLastError()
	}
	s.hwnd = hwnd
	s.browser = newBrowserShell(s)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(uintptr(hwnd)); d > 0 {
			s.dpi = int32(d)
		}
	}
	s.updateIcons()
	defer func() {
		for _, icon := range s.icons {
			if icon != 0 {
				w.DestroyIcon(icon)
			}
		}
	}()
	s.splash = mascotIcon(s.px(152))
	defer s.clearSplash()
	s.applyDwm()
	w.SetWindowPos(hwnd, 0, 0, 0, 0, 0, w.SWP_FRAMECHANGED|w.SWP_NOMOVE|w.SWP_NOSIZE|w.SWP_NOZORDER)
	w.ShowWindow(hwnd, w.SW_SHOW)
	w.UpdateWindow(hwnd)
	w.SetForegroundWindow(hwnd)

	// 内部入口的前两个参数分别为接口版本标志和已安装运行时类型。
	hr, _, _ := syscall.SyscallN(createEnvProc, 1, 0, uintptr(unsafe.Pointer(u(dataDir))), 0, uintptr(unsafe.Pointer(s.envHandler)))
	if int32(hr) < 0 {
		w.DestroyWindow(hwnd)
		return fmt.Errorf("创建 WebView2 环境失败: 0x%x", uint32(hr))
	}

	// 监听主进程管道：收到唤醒/主题同步/主进程退出指令时通过消息通知 UI 线程。
	go func() {
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				w.PostMessage(hwnd, shellCloseMsg, 0, 0)
				return
			}
			var cmd shellDirective
			if json.Unmarshal(line, &cmd) != nil {
				continue
			}
			switch cmd.Op {
			case "snip":
				w.PostMessage(hwnd, shellSnipMsg, uintptr(cmd.ID), 0)
			case "activate":
				w.PostMessage(hwnd, shellActivateMsg, 0, 0)
			case "theme":
				val := uintptr(0)
				if cmd.Dark {
					val = 1
				}
				w.PostMessage(hwnd, shellThemeMsg, val, 0)
			case "flash":
				w.PostMessage(hwnd, shellFlashMsg, 0, 0)
			case "allowForeground":
				w.PostMessage(hwnd, shellAllowFGMsg, uintptr(cmd.ID), 0)
			case "pickFolders", "agentDialog", "confirmExec":
				s.enqueueDialog(cmd.ID, cmd.Op, cmd.Payload)
			case "browser":
				var req browserShellReq
				if json.Unmarshal(cmd.Payload, &req) == nil && s.browser != nil {
					s.browser.enqueue(cmd.ID, req)
				} else if cmd.ID != 0 {
					writeShellOutbound(shellOutbound{Kind: "resp", ID: cmd.ID, Error: "浏览器指令格式无效"})
				}
			case "close":
				w.PostMessage(hwnd, shellCloseMsg, 0, 0)
				return
			}
		}
	}()

	var msg w.MSG
	for w.GetMessage(&msg, 0, 0, 0) > 0 {
		w.TranslateMessage(&msg)
		w.DispatchMessage(&msg)
	}
	if msg.WParam != 0 {
		return fmt.Errorf("无法初始化 WebView2 控件")
	}
	return nil
}
