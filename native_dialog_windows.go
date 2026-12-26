//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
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
)

const (
	asfwAny = uintptr(0xFFFFFFFF)

	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4

	tdfAllowDialogCancellation  uint32 = 0x0008
	tdfPositionRelativeToWindow uint32 = 0x1000
	tdcbfOKButton               uint32 = 0x0001
	tdWarningIcon               uint64 = 0xFFFF

	iccStandardAndWin95 uint32 = 0x000040FF

	taskDialogConfigSize64 = 160
	taskDialogButtonSize64 = 12
)

var (
	comctl32DLL = windows.NewLazySystemDLL("comctl32.dll")
	shell32DLL  = windows.NewLazySystemDLL("shell32.dll")

	procInitCommonControlsEx       = comctl32DLL.NewProc("InitCommonControlsEx")
	procTaskDialogIndirect         = comctl32DLL.NewProc("TaskDialogIndirect")
	procCoInitializeEx             = ole32.NewProc("CoInitializeEx")
	procCoUninitialize             = ole32.NewProc("CoUninitialize")
	procSHParseDisplayName         = shell32DLL.NewProc("SHParseDisplayName")
	procSHOpenFolderAndSelectItems = shell32DLL.NewProc("SHOpenFolderAndSelectItems")

	initComCtlOnce sync.Once
)

// hostNotice 表示由原生宿主发往工作台界面的提示消息。
type hostNotice struct {
	Title   string `json:"title,omitempty"`
	Message string `json:"message"`
	Action  string `json:"action,omitempty"`
}

var (
	hostNoticeMu   sync.RWMutex
	hostNoticeSink func(hostNotice) bool
)

// registerHostNoticeSink 绑定仪表盘通知通道，工作台在线或即将连接时接管运行时提示。
func registerHostNoticeSink(fn func(hostNotice) bool) {
	hostNoticeMu.Lock()
	hostNoticeSink = fn
	hostNoticeMu.Unlock()
}

// enableProcessDpiAwareness 为主进程、子壳和更新器统一启用每监视器 V2 DPI 感知。
func enableProcessDpiAwareness() {
	if procSetProcessDpiCtx.Find() == nil {
		procSetProcessDpiCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	}
}

// initCommonControls 初始化 ComCtl32 v6 视觉样式，确保原生对话框使用现代系统控件。
func initCommonControls() {
	initComCtlOnce.Do(func() {
		if procInitCommonControlsEx.Find() != nil {
			return
		}
		var icc struct {
			size uint32
			icc  uint32
		}
		icc.size = uint32(unsafe.Sizeof(icc))
		icc.icc = iccStandardAndWin95
		procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))
	})
}

type taskDialogButtonSpec struct {
	id   int32
	text string
}

type taskDialogParams struct {
	owner           w.HWND
	title           string
	mainInstruction string
	content         string
	commonButtons   uint32
	buttons         []taskDialogButtonSpec
	defaultButton   int32
	icon            uint64
	callback        uintptr
}

// packTaskDialogButton 按 CommCtrl.h 的 1 字节对齐打包 64 位 TASKDIALOG_BUTTON。
func packTaskDialogButton(id int32, textPtr uintptr) [taskDialogButtonSize64]byte {
	var buf [taskDialogButtonSize64]byte
	binary.LittleEndian.PutUint32(buf[0:4], uint32(id))
	binary.LittleEndian.PutUint64(buf[4:12], uint64(textPtr))
	return buf
}

// packTaskDialogConfig 按 CommCtrl.h 的 pshpack1 布局打包 64 位 TASKDIALOGCONFIG（160 字节）。
func packTaskDialogConfig(
	owner w.HWND,
	flags, commonButtons uint32,
	titlePtr uintptr,
	icon uint64,
	mainInstPtr, contentPtr uintptr,
	buttonCount uint32,
	buttonsPtr uintptr,
	defaultButton int32,
	callback uintptr,
) [taskDialogConfigSize64]byte {
	var buf [taskDialogConfigSize64]byte
	binary.LittleEndian.PutUint32(buf[0:4], taskDialogConfigSize64)
	binary.LittleEndian.PutUint64(buf[4:12], uint64(owner))
	binary.LittleEndian.PutUint32(buf[20:24], flags)
	binary.LittleEndian.PutUint32(buf[24:28], commonButtons)
	binary.LittleEndian.PutUint64(buf[28:36], uint64(titlePtr))
	binary.LittleEndian.PutUint64(buf[36:44], icon)
	binary.LittleEndian.PutUint64(buf[44:52], uint64(mainInstPtr))
	binary.LittleEndian.PutUint64(buf[52:60], uint64(contentPtr))
	binary.LittleEndian.PutUint32(buf[60:64], buttonCount)
	binary.LittleEndian.PutUint64(buf[64:72], uint64(buttonsPtr))
	binary.LittleEndian.PutUint32(buf[72:76], uint32(defaultButton))
	binary.LittleEndian.PutUint64(buf[140:148], uint64(callback))
	return buf
}

// runTaskDialog 调用现代 Windows TaskDialogIndirect，仅在 64 位且 ComCtl32 v6 可用时执行。
func runTaskDialog(p taskDialogParams) (int32, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return 0, fmt.Errorf("TaskDialogIndirect layout requires 64-bit pointer")
	}
	initCommonControls()
	if err := procTaskDialogIndirect.Find(); err != nil {
		return 0, err
	}

	var pinner runtime.Pinner
	defer pinner.Unpin()

	pinStr := func(s string) uintptr {
		if s == "" {
			return 0
		}
		utf16, err := syscall.UTF16FromString(s)
		if err != nil || len(utf16) == 0 {
			return 0
		}
		pinner.Pin(&utf16[0])
		return uintptr(unsafe.Pointer(&utf16[0]))
	}

	flags := tdfAllowDialogCancellation
	if p.owner != 0 {
		flags |= tdfPositionRelativeToWindow
	}

	var buttonsBuf []byte
	var buttonsPtr uintptr
	if len(p.buttons) > 0 {
		buttonsBuf = make([]byte, len(p.buttons)*taskDialogButtonSize64)
		for i, b := range p.buttons {
			raw := packTaskDialogButton(b.id, pinStr(b.text))
			copy(buttonsBuf[i*taskDialogButtonSize64:], raw[:])
		}
		pinner.Pin(&buttonsBuf[0])
		buttonsPtr = uintptr(unsafe.Pointer(&buttonsBuf[0]))
	}

	cfg := packTaskDialogConfig(
		p.owner,
		flags,
		p.commonButtons,
		pinStr(p.title),
		p.icon,
		pinStr(p.mainInstruction),
		pinStr(p.content),
		uint32(len(p.buttons)),
		buttonsPtr,
		p.defaultButton,
		p.callback,
	)

	var button int32
	hr, _, _ := procTaskDialogIndirect.Call(
		uintptr(unsafe.Pointer(&cfg[0])),
		uintptr(unsafe.Pointer(&button)),
		0,
		0,
	)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("TaskDialogIndirect failed: 0x%x", uint32(hr))
	}
	return button, nil
}

// showNativeAlert 优先展示现代 Windows TaskDialog，无 ComCtl32 v6 时回退到 MessageBox。
func showNativeAlert(owner w.HWND, title, message string) {
	if strings.TrimSpace(message) == "" {
		return
	}
	heading := strings.TrimSpace(title)
	if heading == "" || heading == "Orvix" {
		heading = "提示"
	}
	_, err := runTaskDialog(taskDialogParams{
		owner:           owner,
		title:           "Orvix",
		mainInstruction: heading,
		content:         message,
		commonButtons:   tdcbfOKButton,
		icon:            tdWarningIcon,
	})
	if err != nil {
		w.MessageBox(owner, u(message), u("Orvix"), w.MB_ICONWARNING|w.MB_SETFOREGROUND)
	}
}

// confirmRunExecutable 用系统现代确认框展示目标程序真实路径，默认焦点落在取消按钮。
func confirmRunExecutable(owner w.HWND, path string) bool {
	content := "请确认文件来源可信。\n\n" + path
	btn, err := runTaskDialog(taskDialogParams{
		owner:           owner,
		title:           "Orvix · 打开程序",
		mainInstruction: "确定运行此程序吗？",
		content:         content,
		buttons: []taskDialogButtonSpec{
			{id: w.IDYES, text: "运行"},
			{id: w.IDCANCEL, text: "取消"},
		},
		defaultButton: w.IDCANCEL,
		icon:          tdWarningIcon,
	})
	if err == nil {
		return btn == w.IDYES
	}
	return w.MessageBox(
		owner,
		u("确定运行此程序吗？请确认文件来源可信。\n\n"+path),
		u("Orvix · 打开程序"),
		w.MB_YESNO|w.MB_ICONWARNING|w.MB_DEFBUTTON2|w.MB_SETFOREGROUND,
	) == w.IDYES
}

// warnNative 仅在工作台无法显示（启动失败、更新器进程等）时直接弹出系统提示框。
func warnNative(e error) {
	if e == nil {
		return
	}
	owner := wnd
	if currentShell != nil && currentShell.hwnd != 0 {
		owner = currentShell.hwnd
	}
	showNativeAlert(owner, "Orvix", e.Error())
}

// warnNotice 优先通过工作台内玻璃弹窗提醒用户，无可用工作台时回退到现代系统对话框。
func warnNotice(title, message, action string) {
	message = strings.TrimSpace(message)
	if message == "" {
		return
	}
	notice := hostNotice{Title: strings.TrimSpace(title), Message: message, Action: strings.TrimSpace(action)}
	if currentShell != nil {
		if currentShell.webview != nil {
			if raw, err := json.Marshal(notice); err == nil {
				writeShellOutbound(shellOutbound{Kind: "event", Event: "notice", Result: raw})
				return
			}
		}
		showNativeAlert(currentShell.hwnd, notice.Title, notice.Message)
		return
	}
	hostNoticeMu.RLock()
	sink := hostNoticeSink
	hostNoticeMu.RUnlock()
	if sink != nil && sink(notice) {
		return
	}
	showNativeAlert(wnd, notice.Title, notice.Message)
}

// ==================== 主进程与 --ui-shell 的宿主 RPC / 通知桥接 ====================

type shellHostBridge struct {
	mu      sync.Mutex
	seq     uint64
	pending map[uint64]chan shellOutbound
	sendFn  func(shellDirective) error
}

var hostShellRPC = &shellHostBridge{
	pending: make(map[uint64]chan shellOutbound),
	sendFn:  sendShellHostDirective,
}

// hasActiveShell 判断桌面无边框壳子进程当前是否在线。
func hasActiveShell() bool {
	shellHostMu.Lock()
	ok := activeProc != nil
	shellHostMu.Unlock()
	return ok
}

// sendShellHostDirective 向当前运行的 --ui-shell 发送宿主同步控制指令。
func sendShellHostDirective(d shellDirective) error {
	shellHostMu.Lock()
	p := activeProc
	shellHostMu.Unlock()
	if p == nil {
		return fmt.Errorf("桌面窗口未运行")
	}
	return p.send(d)
}

// call 向 --ui-shell 发起一次同步宿主调用并等待结果，不额外截断用户交互对话框时长。
func (b *shellHostBridge) call(ctx context.Context, op string, payload any) (json.RawMessage, error) {
	var raw json.RawMessage
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = data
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

	if err := sendFn(shellDirective{Op: op, ID: id, Payload: raw}); err != nil {
		cleanup()
		return nil, err
	}
	select {
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("桌面窗口已关闭")
		}
		if resp.Error != "" {
			return nil, fmt.Errorf("%s", resp.Error)
		}
		return resp.Result, nil
	}
}

// resolve 将 --ui-shell 返回的 host-resp 投递给对应等待方。
func (b *shellHostBridge) resolve(msg shellOutbound) {
	b.mu.Lock()
	ch := b.pending[msg.ID]
	delete(b.pending, msg.ID)
	b.mu.Unlock()
	if ch != nil {
		ch <- msg
		close(ch)
	}
}

// onClosed 在 --ui-shell 退出时立即唤醒所有等待中的宿主请求。
func (b *shellHostBridge) onClosed() {
	b.mu.Lock()
	waiters := b.pending
	b.pending = make(map[uint64]chan shellOutbound)
	b.mu.Unlock()
	for _, ch := range waiters {
		close(ch)
	}
}

// notifyShellHostClosed 通知宿主 RPC 桥接子进程已退出。
func notifyShellHostClosed() {
	hostShellRPC.onClosed()
}

// handleShellOutboundLine 统一分发 --ui-shell 标准输出中的宿主响应、提示事件和内置浏览器帧。
func handleShellOutboundLine(line []byte) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" || trimmed[0] != '{' {
		return
	}
	var msg shellOutbound
	if json.Unmarshal([]byte(trimmed), &msg) != nil {
		return
	}
	if msg.Kind == "host-resp" {
		hostShellRPC.resolve(msg)
		return
	}
	if msg.Kind == "event" && msg.Event == "notice" {
		var n hostNotice
		if json.Unmarshal(msg.Result, &n) == nil && strings.TrimSpace(n.Message) != "" {
			warnNotice(n.Title, n.Message, n.Action)
		}
		return
	}
	handleBrowserShellLine(line)
}

// ==================== 前台窗口交接与外部资源打开 ====================

// allowAnyForeground 在当前前台进程内解除窗口前置锁，允许新打开或复用的外部窗口切到前台。
func allowAnyForeground() bool {
	if procAllowSetForegroundWindow.Find() != nil {
		return false
	}
	r, _, _ := procAllowSetForegroundWindow.Call(asfwAny)
	return r != 0
}

// allowShellForeground 由真正持有前台焦点的 --ui-shell 进程授权外部程序置前。
func allowShellForeground() {
	if currentShell != nil {
		allowAnyForeground()
		return
	}
	if hasActiveShell() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, _ = hostShellRPC.call(ctx, "allowForeground", nil)
		return
	}
	allowAnyForeground()
}

// runOnShellCOMThread 在独立 STA COM 线程执行 Shell API，避免污染 HTTP 工作线程或阻塞消息循环。
func runOnShellCOMThread(fn func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		if hr == 0 || hr == 1 { // S_OK or S_FALSE
			defer procCoUninitialize.Call()
		}
		done <- fn()
	}()
	return <-done
}

// shellExecuteOpen 先移交前台焦点，再在已初始化 COM 的线程中调用 ShellExecute 打开目标。
func shellExecuteOpen(target string) error {
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	allowShellForeground()
	return runOnShellCOMThread(func() error {
		return windows.ShellExecute(0, u("open"), file, nil, nil, windows.SW_SHOWNORMAL)
	})
}

// openDirInExplorer 优先通过 Shell open 动词置前打开目录，异常时回退到 explorer.exe。
func openDirInExplorer(dir string) error {
	clean := filepath.Clean(dir)
	if err := shellExecuteOpen(clean); err == nil {
		return nil
	}
	return openExplorer(clean)
}

// revealPathInExplorer 使用 SHOpenFolderAndSelectItems 置前激活资源管理器并精准选中文件。
func revealPathInExplorer(path string) error {
	clean := filepath.Clean(path)
	allowShellForeground()
	err := runOnShellCOMThread(func() error {
		if err := procSHParseDisplayName.Find(); err != nil {
			return err
		}
		if err := procSHOpenFolderAndSelectItems.Find(); err != nil {
			return err
		}
		var pidl uintptr
		hr, _, _ := procSHParseDisplayName.Call(
			uintptr(unsafe.Pointer(u(clean))),
			0,
			uintptr(unsafe.Pointer(&pidl)),
			0,
			0,
		)
		if int32(hr) < 0 || pidl == 0 {
			return fmt.Errorf("SHParseDisplayName failed: 0x%x", uint32(hr))
		}
		defer w.CoTaskMemFree(pidl)
		hr, _, _ = procSHOpenFolderAndSelectItems.Call(pidl, 0, 0, 0)
		if int32(hr) < 0 {
			return fmt.Errorf("SHOpenFolderAndSelectItems failed: 0x%x", uint32(hr))
		}
		return nil
	})
	if err == nil {
		return nil
	}
	return openExplorerSelectFallback(clean)
}

// openExplorerSelectFallback 在 COM 定位失败时用正确转义的命令行回退调用 explorer.exe /select。
func openExplorerSelectFallback(path string) error {
	dir, err := windows.GetWindowsDirectory()
	if err != nil {
		return fmt.Errorf("获取 Windows 目录失败：%w", err)
	}
	allowShellForeground()
	exe := filepath.Join(dir, "explorer.exe")
	c := exec.Command(exe)
	c.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /select,"%s"`, exe, strings.ReplaceAll(path, `"`, "")),
	}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

// ==================== 归属可见主窗口的原生对话框请求 ====================

type shellFolderDialogReq struct {
	Title string `json:"title"`
	Multi bool   `json:"multi"`
}

type shellFolderDialogResp struct {
	Dirs []string `json:"dirs"`
}

type shellAgentDialogReq struct {
	Kind string `json:"kind"`
}

type shellAgentDialogResp struct {
	Path string `json:"path"`
}

type shellConfirmExecReq struct {
	Path string `json:"path"`
}

type shellConfirmExecResp struct {
	Approved bool `json:"approved"`
}

// requestFolders 优先在可见的 --ui-shell 主窗口内弹出模态文件夹选择器，无桌面壳时回退到主进程。
func requestFolders(ctx context.Context, title string, multi bool) ([]string, error) {
	if hasActiveShell() {
		raw, err := hostShellRPC.call(ctx, "pickFolders", shellFolderDialogReq{Title: title, Multi: multi})
		if err != nil {
			return nil, err
		}
		var out shellFolderDialogResp
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		return out.Dirs, nil
	}
	res := make(chan []string, 1)
	select {
	case folders <- folderRequest{title, multi, res}:
		w.PostMessage(wnd, folderMsg, 0, 0)
	default:
		return nil, fmt.Errorf("目录选择器繁忙")
	}
	select {
	case dirs := <-res:
		return dirs, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// requestAgentDialog 优先在可见的 --ui-shell 主窗口内弹出文件/目录选择器，避免被工作台遮挡。
func requestAgentDialog(ctx context.Context, kind string) (string, error) {
	if hasActiveShell() {
		raw, err := hostShellRPC.call(ctx, "agentDialog", shellAgentDialogReq{Kind: kind})
		if err != nil {
			return "", err
		}
		var out shellAgentDialogResp
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		return out.Path, nil
	}
	res := make(chan profilePath, 1)
	select {
	case profileDialogs <- profileDialogRequest{kind, res}:
		w.PostMessage(wnd, profileDialogMsg, 0, 0)
	default:
		return "", fmt.Errorf("选择器繁忙")
	}
	select {
	case reply := <-res:
		return reply.path, reply.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// requestConfirmExec 优先由可见的 --ui-shell 主窗口展示系统程序运行确认框，拒绝静默放行。
func requestConfirmExec(ctx context.Context, path string) bool {
	if hasActiveShell() {
		raw, err := hostShellRPC.call(ctx, "confirmExec", shellConfirmExecReq{Path: path})
		if err != nil {
			return false
		}
		var out shellConfirmExecResp
		if json.Unmarshal(raw, &out) != nil {
			return false
		}
		return out.Approved
	}
	return confirmRunExecutable(wnd, path)
}
