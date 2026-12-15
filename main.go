package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
)

var (
	procSetDPIAware       = user32.NewProc("SetProcessDPIAware")
	procGetDpiForSystem   = user32.NewProc("GetDpiForSystem")
	procRegisterHotKey    = user32.NewProc("RegisterHotKey")
	procTrackMouseEvent   = user32.NewProc("TrackMouseEvent")
	procCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	procAppendMenuW       = user32.NewProc("AppendMenuW")
	procTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	procDestroyMenu       = user32.NewProc("DestroyMenu")
	procCreateIconRes     = user32.NewProc("CreateIconFromResourceEx")
	procFillRect          = user32.NewProc("FillRect")
	procClientToScreen    = user32.NewProc("ClientToScreen")
	procSetCapture        = user32.NewProc("SetCapture")
	procReleaseCapture    = user32.NewProc("ReleaseCapture")
	procDwmSetAttr        = dwmapi.NewProc("DwmSetWindowAttribute")
	procCreateSolidBrush  = gdi32.NewProc("CreateSolidBrush")
	procCreatePen         = gdi32.NewProc("CreatePen")
	procEllipse           = gdi32.NewProc("Ellipse")
	procPolygon           = gdi32.NewProc("Polygon")
	procIntersectClipRect = gdi32.NewProc("IntersectClipRect")
	procSaveDC            = gdi32.NewProc("SaveDC")
	procRestoreDC         = gdi32.NewProc("RestoreDC")
	procGetTextExtent     = gdi32.NewProc("GetTextExtentPoint32W")
	procRtlMoveMemory     = kernel32.NewProc("RtlMoveMemory")
)

var (
	wnd          w.HWND
	deck         *App
	tray         w.NOTIFYICONDATA
	appIcon      w.HICON
	cursorArrow  w.HCURSOR
	cursorHand   w.HCURSOR
	cursorSizeNS w.HCURSOR
	cursorSizeWE w.HCURSOR
	font         w.HFONT
	fontMed      w.HFONT
	bold         w.HFONT
	smallFont    w.HFONT
	monoFont     w.HFONT
	inputBrush   w.HBRUSH
	termBrush    w.HBRUSH
	scale        int32 = 96
	state              = map[string]Info{}
	busy         bool
	pinned       bool
	darkMode     bool
	tracking     bool
	hoverKey     string
	pressedKey   string
	noticeText   string
	lastTrayCnt        = -1
	prefWidth    int32 = 660
	prefHeight   int32 = 440
	scroll       int
	search       w.HWND
	prefFile     string
)

const (
	trayCountMsg = 0x8012
	sampled      = 0x8003
	finished     = 0x8004
	wakeMsg      = 0x8005
	redrawMsg    = 0x8006
	trayMsg      = 0x8002
)

// uiBackground 收拢异步任务回执，窗口状态只在 UI 线程更新。
type uiBackground struct {
	reading, pending, scanningScripts bool
	ready                             chan map[string]Info
	results, scriptErrors             chan error
}

var background = uiBackground{ready: make(chan map[string]Info, 1), results: make(chan error, 1), scriptErrors: make(chan error, 1)}

type uiPref struct {
	Dark          bool    `json:"dark"`
	Pinned        bool    `json:"pinned"`
	Width         int32   `json:"width,omitempty"`
	Height        int32   `json:"height,omitempty"`
	LogSplit      bool    `json:"logSplit,omitempty"`
	LogSplitHoriz bool    `json:"logSplitHoriz,omitempty"`
	LogSplitRatio float64 `json:"logSplitRatio,omitempty"`
	LogSecondTask string  `json:"logSecondTask,omitempty"`
}

type trackMouseEvent struct {
	Size      uint32
	Flags     uint32
	HwndTrack uintptr
	HoverTime uint32
}

// u 将 Go 字符串转为 Windows UTF-16 指针。
func u(s string) *uint16 { v, _ := syscall.UTF16PtrFromString(s); return v }

// px 按系统 DPI 缩放逻辑像素。
func px(x int32) int32 { return x * scale / 96 }

// rgb 按可读 RGB 顺序构造 Windows COLORREF。
func rgb(r, g, b byte) w.COLORREF {
	return w.COLORREF(r) | w.COLORREF(g)<<8 | w.COLORREF(b)<<16
}

// warn 弹出简短错误提示。
func warn(e error) {
	if e != nil {
		w.MessageBox(wnd, u(e.Error()), u("DevDeck"), w.MB_ICONWARNING)
	}
}

// loadPrefs 读取主题、置顶与窗口尺寸偏好。
func loadPrefs(path string) {
	prefFile = path
	b, e := os.ReadFile(path)
	if e != nil {
		return
	}
	var p uiPref
	if json.Unmarshal(b, &p) == nil {
		darkMode = p.Dark
		pinned = p.Pinned
		if p.Width >= 540 && p.Width <= 1800 {
			prefWidth = p.Width
		}
		if p.Height >= 320 && p.Height <= 1200 {
			prefHeight = p.Height
		}
		logSplit = p.LogSplit
		logSplitHoriz = p.LogSplitHoriz
		if p.LogSplitRatio >= 0.22 && p.LogSplitRatio <= 0.78 {
			logSplitRatio = p.LogSplitRatio
		}
		prefSecondTaskID = p.LogSecondTask
	}
}

// savePrefs 持久化主题、置顶、窗口尺寸与日志分栏布局偏好。
func savePrefs() {
	if prefFile == "" {
		return
	}
	if wnd != 0 && !w.IsZoomed(wnd) && !w.IsIconic(wnd) {
		var r w.RECT
		w.GetWindowRect(wnd, &r)
		lw := (r.Right - r.Left) * 96 / scale
		lh := (r.Bottom - r.Top) * 96 / scale
		if lw >= 540 && lw <= 1800 && lh >= 320 && lh <= 1200 {
			prefWidth = lw
			prefHeight = lh
		}
	}
	b, e := json.Marshal(uiPref{
		Dark:          darkMode,
		Pinned:        pinned,
		Width:         prefWidth,
		Height:        prefHeight,
		LogSplit:      logSplit,
		LogSplitHoriz: logSplitHoriz,
		LogSplitRatio: logSplitRatio,
		LogSecondTask: prefSecondTaskID,
	})
	if e == nil {
		_ = os.WriteFile(prefFile, b, 0600)
	}
}

// updateTrayTip 根据运行中的任务数更新托盘悬停文案。
func updateTrayTip(activeCount int) {
	if wnd == 0 || activeCount == lastTrayCnt {
		return
	}
	lastTrayCnt = activeCount
	tip := "DevDeck"
	if activeCount > 0 {
		tip = fmt.Sprintf("DevDeck · %d 运行中", activeCount)
	}
	for i := range tray.SzTip {
		tray.SzTip[i] = 0
	}
	copy(tray.SzTip[:], syscall.StringToUTF16(tip))
	w.Shell_NotifyIcon(w.NIM_MODIFY, &tray)
}

// rebuildEditBrushes 根据当前主题重建原生输入与日志控件画刷。
func rebuildEditBrushes() {
	if inputBrush != 0 {
		w.DeleteObject(w.HGDIOBJ(inputBrush))
	}
	if termBrush != 0 {
		w.DeleteObject(w.HGDIOBJ(termBrush))
	}
	p := palette()
	v1, _, _ := procCreateSolidBrush.Call(uintptr(p.inputBg))
	inputBrush = w.HBRUSH(v1)
	v2, _, _ := procCreateSolidBrush.Call(uintptr(p.termBg))
	termBrush = w.HBRUSH(v2)
}

// applyDwmStyle 为窗口应用 Windows 11 原生圆角、主题与描边。
func applyDwmStyle() {
	if wnd == 0 {
		return
	}
	round := uint32(2)
	procDwmSetAttr.Call(uintptr(wnd), 33, uintptr(unsafe.Pointer(&round)), 4)
	darkVal := uint32(0)
	if darkMode {
		darkVal = 1
	}
	procDwmSetAttr.Call(uintptr(wnd), 20, uintptr(unsafe.Pointer(&darkVal)), 4)
	bc := uint32(palette().border)
	procDwmSetAttr.Call(uintptr(wnd), 34, uintptr(unsafe.Pointer(&bc)), 4)
}

// toggleTheme 切换明暗主题并刷新原生控件颜色。
func toggleTheme() {
	darkMode = !darkMode
	savePrefs()
	rebuildEditBrushes()
	applyDwmStyle()
	applyMenuDwmStyle()
	syncLogTheme()
	if search != 0 {
		w.InvalidateRect(search, nil, true)
	}
	for _, f := range fields {
		w.InvalidateRect(f, nil, true)
	}
	draw()
}

// togglePin 切换窗口置顶状态并保存偏好。
func togglePin() {
	pinned = !pinned
	savePrefs()
	applyPin()
	draw()
}

// applyPin 将当前置顶状态同步到 Windows 窗口。
func applyPin() {
	top := w.HWND_NOTOPMOST
	if pinned {
		top = w.HWND_TOPMOST
	}
	w.SetWindowPos(wnd, top, 0, 0, 0, 0, w.SWP_NOMOVE|w.SWP_NOSIZE|w.SWP_NOACTIVATE)
}

// buildAppIcon 在内存中生成清晰的 32x32 DevDeck 图标。
func buildAppIcon() w.HICON {
	const sz = 32
	dib := make([]byte, 40+sz*sz*4+sz*4)
	binary.LittleEndian.PutUint32(dib[0:], 40)
	binary.LittleEndian.PutUint32(dib[4:], sz)
	binary.LittleEndian.PutUint32(dib[8:], sz*2)
	binary.LittleEndian.PutUint16(dib[12:], 1)
	binary.LittleEndian.PutUint16(dib[14:], 32)
	for y := 0; y < sz; y++ {
		for x := 0; x < sz; x++ {
			col := uint32(0x00000000)
			if x >= 2 && x <= 29 && y >= 2 && y <= 29 {
				corner := (x <= 3 || x >= 28) && (y <= 3 || y >= 28)
				if !corner {
					col = 0xff181b20
					if x >= 7 && x <= 14 && y >= 7 && y <= 14 {
						col = 0xffeceef2
					} else if x >= 17 && x <= 24 && y >= 7 && y <= 14 {
						col = 0xff6b7280
					} else if x >= 7 && x <= 14 && y >= 17 && y <= 24 {
						col = 0xff6b7280
					} else if x >= 17 && x <= 24 && y >= 17 && y <= 24 {
						col = 0xff22c55e
					}
				}
			}
			row := sz - 1 - y
			off := 40 + (row*sz+x)*4
			binary.LittleEndian.PutUint32(dib[off:], col)
		}
	}
	h, _, _ := procCreateIconRes.Call(uintptr(unsafe.Pointer(&dib[0])), uintptr(len(dib)), 1, 0x00030000, sz, sz, 0)
	if h == 0 {
		return w.LoadIcon(0, w.MAKEINTRESOURCE(32512))
	}
	return w.HICON(h)
}

// copyText 将文本写入 Windows 剪贴板。
func copyText(s string) bool {
	if s == "" {
		return false
	}
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return false
	}
	mem := w.GlobalAlloc(w.GMEM_MOVEABLE, uintptr(len(u16)*2))
	if mem == 0 {
		return false
	}
	ptr := w.GlobalLock(mem)
	if ptr == nil {
		w.GlobalFree(mem)
		return false
	}
	copy(unsafe.Slice((*uint16)(ptr), len(u16)), u16)
	w.GlobalUnlock(mem)
	if !w.OpenClipboard(wnd) {
		w.GlobalFree(mem)
		return false
	}
	defer w.CloseClipboard()
	if !w.EmptyClipboard() || w.SetClipboardData(w.CF_UNICODETEXT, w.HANDLE(mem)) == 0 {
		w.GlobalFree(mem)
		return false
	}
	return true
}

// stopAllManagedJobs 退出前终止本应用启动的受管进程树。
func stopAllManagedJobs() {
	if deck == nil {
		return
	}
	deck.mu.Lock()
	defer deck.mu.Unlock()
	for _, r := range deck.runs {
		if r.active() {
			_ = windows.TerminateJobObject(r.job, 1)
		}
	}
}

// showTrayMenu 弹出原生托盘右键菜单。
func showTrayMenu(h w.HWND) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	procAppendMenuW.Call(menu, 0, 1004, uintptr(unsafe.Pointer(u("Agent 工作台"))))
	procAppendMenuW.Call(menu, 0, 1001, uintptr(unsafe.Pointer(u("打开 DevDeck  (Ctrl+Alt+D)"))))
	themeLabel := "切换深色主题"
	if darkMode {
		themeLabel = "切换浅色主题"
	}
	procAppendMenuW.Call(menu, 0, 1002, uintptr(unsafe.Pointer(u(themeLabel))))
	procAppendMenuW.Call(menu, 0x0800, 0, 0)
	procAppendMenuW.Call(menu, 0, 1003, uintptr(unsafe.Pointer(u("退出并停止任务"))))
	var pt w.POINT
	w.GetCursorPos(&pt)
	w.SetForegroundWindow(h)
	cmd, _, _ := procTrackPopupMenu.Call(menu, 0x0100|0x0002, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(h), 0)
	w.PostMessage(h, 0, 0, 0)
	switch cmd {
	case 1004:
		openWorkbench("")
	case 1001:
		show()
	case 1002:
		toggleTheme()
	case 1003:
		savePrefs()
		stopAllManagedJobs()
		w.PostQuitMessage(0)
	}
}

// main 加载本地配置并创建原生无边框窗口。
func main() {
	runtime.LockOSThread()
	procSetDPIAware.Call()
	if len(os.Args) == 2 && os.Args[1] == workbenchFlag {
		warn(runWorkbench())
		return
	}
	defer closeWorkbench()
	w.OleInitialize()
	defer w.OleUninitialize()
	name := u("DevDeck.Native.03")
	if h := w.FindWindow(name, nil); h != 0 {
		w.PostMessage(h, wakeMsg, 0, 0)
		return
	}
	dir, e := os.UserConfigDir()
	if e != nil {
		warn(e)
		return
	}
	dir = filepath.Join(dir, "DevDeck")
	if e = os.MkdirAll(dir, 0700); e != nil {
		warn(e)
		return
	}
	openers = detectOpeners()
	loadPrefs(filepath.Join(dir, "ui.json"))
	deck = &App{trayNotify: func(n int) { w.PostMessage(wnd, trayCountMsg, uintptr(n), 0) }, projects: []Project{}, runs: map[string]*run{}, file: filepath.Join(dir, "projects.json")}
	if b, e := os.ReadFile(deck.file); e == nil {
		if e = decodeProjects(b, &deck.projects); e != nil {
			warn(e)
			return
		}
	} else if !os.IsNotExist(e) {
		warn(e)
		return
	}

	for i := range deck.projects {
		deck.projects[i].upgradeMavenStart()
	}
	inst := w.GetModuleHandle(nil)
	cursorArrow = w.LoadCursor(0, w.MAKEINTRESOURCE(32512))
	cursorHand = w.LoadCursor(0, w.MAKEINTRESOURCE(32649))
	cursorSizeNS = w.LoadCursor(0, w.MAKEINTRESOURCE(32645))
	cursorSizeWE = w.LoadCursor(0, w.MAKEINTRESOURCE(32644))
	appIcon = buildAppIcon()
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: name,
		LpfnWndProc:   syscall.NewCallback(proc),
		HCursor:       cursorArrow,
		HIcon:         appIcon,
		HIconSm:       appIcon,
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	if w.RegisterClassEx(&cls) == 0 {
		warn(syscall.GetLastError())
		return
	}
	if dpi, _, _ := procGetDpiForSystem.Call(); dpi > 0 {
		scale = int32(dpi)
	}
	font = makeFont("Microsoft YaHei UI", 13, 400)
	fontMed = makeFont("Microsoft YaHei UI", 13, 600)
	bold = makeFont("Microsoft YaHei UI", 14, 700)
	smallFont = makeFont("Microsoft YaHei UI", 11, 400)
	monoFont = makeFont("Consolas", 12, 400)
	initGdiplus()
	initIconFonts()
	defer func() {
		destroyMenuWindow()
		if tipWnd != 0 {
			w.DestroyWindow(tipWnd)
			tipWnd = 0
		}
		destroyIconFonts()
		shutdownGdiplus()
		for _, f := range []w.HFONT{font, fontMed, bold, smallFont, monoFont} {
			if f != 0 {
				w.DeleteObject(w.HGDIOBJ(f))
			}
		}
		if inputBrush != 0 {
			w.DeleteObject(w.HGDIOBJ(inputBrush))
		}
		if termBrush != 0 {
			w.DeleteObject(w.HGDIOBJ(termBrush))
		}
		stopAllManagedJobs()
	}()
	rebuildEditBrushes()
	screenW, screenH := w.GetSystemMetrics(0), w.GetSystemMetrics(1)
	winW := min(px(prefWidth), max(px(540), screenW-px(40)))
	winH := min(px(prefHeight), max(px(320), screenH-px(60)))
	wnd = w.CreateWindowEx(
		0, name, u("DevDeck"),
		w.WS_POPUP|w.WS_THICKFRAME|w.WS_MINIMIZEBOX|w.WS_MAXIMIZEBOX|w.WS_CLIPCHILDREN,
		(screenW-winW)/2, (screenH-winH)/2, winW, winH,
		0, 0, inst, nil,
	)
	if wnd == 0 {
		warn(syscall.GetLastError())
		return
	}
	applyDwmStyle()
	applyPin()
	w.DragAcceptFiles(wnd, true)
	search = edit("", false, false)
	w.SendMessage(search, 0x1501, 0, uintptr(unsafe.Pointer(u("搜索项目、服务、构建或端口…"))))
	tray = w.NOTIFYICONDATA{HWnd: wnd, UID: 1, UFlags: 7, UCallbackMessage: trayMsg, HIcon: appIcon}
	tray.CbSize = uint32(unsafe.Sizeof(tray))
	copy(tray.SzTip[:], syscall.StringToUTF16("DevDeck"))
	w.Shell_NotifyIcon(w.NIM_ADD, &tray)
	defer w.Shell_NotifyIcon(w.NIM_DELETE, &tray)
	ok, _, _ := procRegisterHotKey.Call(uintptr(wnd), 1, 0x4003, 68)
	show()
	if ok == 0 {
		warn(fmt.Errorf("Ctrl+Alt+D 已占用，可从托盘打开"))
	}
	var msg w.MSG
	for w.GetMessage(&msg, 0, 0, 0) > 0 {
		if msg.Message == w.WM_KEYDOWN && handleKeydown(msg) {
			continue
		}
		w.TranslateMessage(&msg)
		w.DispatchMessage(&msg)
	}
}

// handleKeydown 处理全局键盘流：Ctrl+A 全选、Ctrl+K/F 搜索、Ctrl+S 保存、↑/↓ 选择、Enter 提交/启停、Ctrl+L 看日志、Esc 逐层退出。
func handleKeydown(msg w.MSG) bool {
	if menuWnd != 0 && msg.HWnd == menuWnd {
		return false
	}
	ctrl := w.GetKeyState(17) < 0
	shift := w.GetKeyState(16) < 0
	switch msg.WParam {
	case 65: // Ctrl+A 全选当前输入框或日志
		if ctrl && isEditControl(msg.HWnd) {
			w.SendMessage(msg.HWnd, w.EM_SETSEL, 0, ^uintptr(0))
			return true
		}
	case 83: // Ctrl+S 保存当前表单
		if ctrl {
			switch mode {
			case "settings":
				saveSettingsForm()
				return true
			case "command":
				saveCommandForm()
				return true
			case "env":
				saveEnvForm()
				return true
			}
		}
	case 70: // Ctrl+F 聚焦当前活动日志分栏过滤框
		if ctrl && mode == "log" && activePane < visiblePaneCount() {
			pn := &logPanes[activePane]
			if pn.filterEdit != 0 {
				pn.searchOpen = true
				w.ShowWindow(pn.filterEdit, w.SW_SHOW)
				w.SetFocus(pn.filterEdit)
				w.SendMessage(pn.filterEdit, w.EM_SETSEL, 0, ^uintptr(0))
				draw()
				return true
			}
		}
	case 27: // Esc
		if mode == "log" && activePane < visiblePaneCount() {
			pn := &logPanes[activePane]
			if pn.filterEdit != 0 && value(pn.filterEdit) != "" {
				w.SendMessage(pn.filterEdit, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
				pn.state = logRenderState{}
				updateLogPane(activePane, true)
				draw()
				return true
			}
			if logSplit && pn.searchOpen {
				pn.searchOpen = false
				w.ShowWindow(pn.filterEdit, w.SW_HIDE)
				w.SetFocus(wnd)
				draw()
				return true
			}
			if pn.errorsOnly {
				pn.errorsOnly = false
				pn.state = logRenderState{}
				updateLogPane(activePane, true)
				draw()
				return true
			}
		}
		if mode == "env" || (mode == "command" && !quickAddMode) {
			settingsPage()
		} else if mode != "" {
			home()
		} else if value(search) != "" {
			w.SendMessage(search, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
			selectedTaskID = ""
			scroll = 0
			draw()
		} else if selectedTaskID != "" {
			selectedTaskID = ""
			draw()
		} else {
			hide()
		}
		return true
	case 75: // Ctrl+K
		if ctrl && mode == "" {
			focusSearchBox()
			return true
		}
	case 76: // Ctrl+L
		if idx := paneIndexForCtrl(msg.HWnd); ctrl && idx >= 0 {
			logToDraft(idx)
			return true
		}
		if ctrl && mode == "" {
			if item := activeNavItem(); item != nil {
				logs(item.project, item.task)
				return true
			}
		}
	case 38, 40: // Up / Down
		if mode == "" && len(navItems) > 0 {
			moveSelection(msg.WParam == 40)
			return true
		}
	case 13: // Enter
		if mode == "" {
			if item := activeNavItem(); item != nil {
				runNavItem(*item, shift)
				return true
			}
		} else if idx := paneIndexForCtrl(msg.HWnd); idx >= 0 {
			activePane = idx
			insertLogNewline(idx)
			return true
		} else if mode == "command" {
			saveCommandForm()
			return true
		}
	case 9: // Tab / Ctrl+Tab
		if ctrl && mode == "log" && !logSplit {
			cycleLogTab(!shift)
			return true
		}
		if len(fields) > 0 {
			for i, f := range fields {
				if f == msg.HWnd {
					w.SetFocus(fields[(i+1)%len(fields)])
					return true
				}
			}
		}
	}
	return false
}

// isEditControl 判断句柄是否为当前受管的原生编辑框或日志控件。
func isEditControl(h w.HWND) bool {
	if h == 0 {
		return false
	}
	if h == search {
		return true
	}
	if paneIndexForCtrl(h) >= 0 || paneIndexForFilter(h) >= 0 {
		return true
	}
	for _, f := range fields {
		if f == h {
			return true
		}
	}
	return false
}

// ptInRect 判断客户区像素坐标是否落在指定矩形内。
func ptInRect(r w.RECT, x, y int32) bool {
	return r.Right > r.Left && r.Bottom > r.Top && x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

// makeFont 按名称、字号和字重创建 ClearType 界面字体。
func makeFont(face string, size, weight int32) w.HFONT {
	lf := w.LOGFONT{LfHeight: -px(size), LfWeight: weight, LfQuality: 5}
	copy(lf.LfFaceName[:], syscall.StringToUTF16(face))
	return w.CreateFontIndirect(&lf)
}

// show 唤醒面板、置前并刷新状态。
func show() {
	w.SetTimer(wnd, 4, 15000, 0)
	w.ShowWindow(wnd, w.SW_RESTORE)
	w.SetWindowPos(wnd, w.HWND_TOPMOST, 0, 0, 0, 0, w.SWP_NOMOVE|w.SWP_NOSIZE)
	if !pinned {
		w.SetWindowPos(wnd, w.HWND_NOTOPMOST, 0, 0, 0, 0, w.SWP_NOMOVE|w.SWP_NOSIZE)
	}
	w.SetForegroundWindow(wnd)
	w.SetFocus(wnd)
	syncLogTimer()
	sample()
	draw()
}

// syncLogTimer 仅在日志页可见时启用 250ms 轻量日志版本检查定时器。
func syncLogTimer() {
	if wnd == 0 {
		return
	}
	if mode == "log" && w.IsWindowVisible(wnd) && !w.IsIconic(wnd) {
		w.SetTimer(wnd, 3, 250, 0)
	} else {
		w.KillTimer(wnd, 3)
	}
}

// hide 保存窗口尺寸、隐藏到托盘并暂停后台采样。
func hide() {
	savePrefs()
	w.KillTimer(wnd, 4)
	w.KillTimer(wnd, 1)
	w.KillTimer(wnd, 3)
	hoverKey = ""
	pressedKey = ""
	hideTooltip()
	closeFluentMenu()
	w.ShowWindow(wnd, w.SW_HIDE)
}

// draw 请求重绘窗口客户区。
func draw() {
	if wnd != 0 {
		w.InvalidateRect(wnd, nil, false)
	}
}

// flashNotice 在底部状态栏短暂显示操作反馈。
func flashNotice(msg string) {
	noticeText = msg
	if wnd != 0 {
		w.SetTimer(wnd, 2, 3500, 0)
		draw()
	}
}

// sample 异步拉取进程状态，窗口不可见时不采样。
func sample() {
	if background.reading {
		background.pending = true
		return
	}
	if wnd == 0 || !w.IsWindowVisible(wnd) || w.IsIconic(wnd) {
		return
	}
	background.reading = true
	h := wnd
	go func() {
		background.ready <- deck.State()["runs"].(map[string]Info)
		w.PostMessage(h, sampled, 0, 0)
	}()
}

// action 串行执行耗时的进程启停或重启操作。
func action(fn func() error) {
	if busy {
		return
	}
	busy = true
	draw()
	h := wnd
	go func() {
		background.results <- fn()
		w.PostMessage(h, finished, 0, 0)
	}()
}

// findHit 根据客户区像素坐标查找最上层的左键点击区域。
func findHit(x, y int32) *hit {
	for i := len(targets) - 1; i >= 0; i-- {
		v := &targets[i]
		if x >= v.Left && x < v.Right && y >= v.Top && y < v.Bottom {
			return v
		}
	}
	return nil
}

// findRightHit 根据客户区像素坐标查找最上层的右键菜单区域。
func findRightHit(x, y int32) *hit {
	for i := len(rightTargets) - 1; i >= 0; i-- {
		v := &rightTargets[i]
		if x >= v.Left && x < v.Right && y >= v.Top && y < v.Bottom {
			return v
		}
	}
	return nil
}

// focusSearchBox 显示并聚焦顶栏搜索输入框。
func focusSearchBox() {
	if search == 0 {
		return
	}
	w.ShowWindow(search, w.SW_SHOW)
	w.SetFocus(search)
	w.SendMessage(search, w.EM_SETSEL, 0, ^uintptr(0))
	draw()
}

// proc 处理 Win32 窗口消息、鼠标悬停、颜色渲染和后台状态通知。
func proc(h w.HWND, m uint32, a, b uintptr) uintptr {
	switch m {
	case w.WM_NCCALCSIZE:
		if a != 0 {
			return 0
		}
	case w.WM_NCHITTEST:
		var p w.POINT
		w.GetCursorPos(&p)
		w.ScreenToClient(h, &p)
		var r w.RECT
		w.GetClientRect(h, &r)
		if !w.IsZoomed(h) {
			x, y := p.X, p.Y
			d := px(5)
			if y < d {
				if x < d {
					return 13
				}
				if x > r.Right-d {
					return 14
				}
				return 12
			}
			if y > r.Bottom-d {
				if x < d {
					return 16
				}
				if x > r.Right-d {
					return 17
				}
				return 15
			}
			if x < d {
				return 10
			}
			if x > r.Right-d {
				return 11
			}
		}
		if p.Y < px(42) {
			if mode == "" && searchRect.Right > searchRect.Left &&
				p.X >= searchRect.Left && p.X < searchRect.Right &&
				p.Y >= searchRect.Top && p.Y < searchRect.Bottom {
				return 1
			}
			if findHit(p.X, p.Y) == nil {
				return 2
			}
		}
		return 1
	case w.WM_SETCURSOR:
		if uint16(b) == 1 {
			var p w.POINT
			w.GetCursorPos(&p)
			w.ScreenToClient(h, &p)
			if draggingSplit || (mode == "log" && logSplit && ptInRect(splitterRect, p.X, p.Y)) {
				if logSplitHoriz {
					w.SetCursor(cursorSizeWE)
				} else {
					w.SetCursor(cursorSizeNS)
				}
				return 1
			}
			if findHit(p.X, p.Y) != nil {
				w.SetCursor(cursorHand)
			} else {
				w.SetCursor(cursorArrow)
			}
			return 1
		}
	case w.WM_LBUTTONDOWN:
		x, y := int32(int16(b)), int32(int16(b>>16))
		if mode == "log" && logSplit && ptInRect(splitterRect, x, y) {
			draggingSplit = true
			pressedKey = ""
			hideTooltip()
			procSetCapture.Call(uintptr(h))
			draw()
			return 0
		}
		if v := findHit(x, y); v != nil && v.key != pressedKey {
			pressedKey = v.key
			draw()
		}
	case 0x0215: // WM_CAPTURECHANGED
		if draggingSplit {
			draggingSplit = false
			savePrefs()
			draw()
		}
		if pressedKey != "" {
			pressedKey = ""
			draw()
		}
		return 0
	case w.WM_MOUSEMOVE:
		x, y := int32(int16(b)), int32(int16(b>>16))
		if draggingSplit && mode == "log" && logSplit {
			if logSplitHoriz {
				span := splitAreaRect.Right - splitAreaRect.Left
				if span > 100 {
					ratio := float64(x-splitAreaRect.Left) / float64(span)
					logSplitRatio = max(0.22, min(0.78, ratio))
					draw()
				}
			} else {
				span := splitAreaRect.Bottom - splitAreaRect.Top
				if span > 100 {
					ratio := float64(y-splitAreaRect.Top) / float64(span)
					logSplitRatio = max(0.22, min(0.78, ratio))
					draw()
				}
			}
			return 0
		}
		if !tracking {
			tme := trackMouseEvent{Size: uint32(unsafe.Sizeof(trackMouseEvent{})), Flags: 2, HwndTrack: uintptr(h)}
			procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			tracking = true
		}
		next := ""
		if mode == "log" && logSplit && ptInRect(splitterRect, x, y) {
			next = "log:splitter"
		} else if v := findHit(x, y); v != nil {
			next = v.key
		}
		if next != hoverKey {
			hoverKey = next
			draw()
		}
		return 0
	case 0x02A3: // WM_MOUSELEAVE
		tracking = false
		if hoverKey != "" || pressedKey != "" {
			hoverKey = ""
			pressedKey = ""
			hideTooltip()
			draw()
		}
		return 0
	case 0x0006: // WM_ACTIVATE
		if a&0xFFFF != 0 {
			refreshScripts()
		}
		if a&0xFFFF == 0 {
			hoverKey = ""
			pressedKey = ""
			hideTooltip()
		}
		return 0
	case 0x0231: // WM_ENTERSIZEMOVE
		hoverKey = ""
		hideTooltip()
		return 0
	case w.WM_CTLCOLOREDIT, w.WM_CTLCOLORSTATIC:
		hdc := w.HDC(a)
		ctl := w.HWND(b)
		p := palette()
		if paneIndexForCtrl(ctl) >= 0 {
			w.SetTextColor(hdc, p.termFg)
			w.SetBkColor(hdc, p.termBg)
			return uintptr(termBrush)
		}
		w.SetTextColor(hdc, p.textPrimary)
		w.SetBkColor(hdc, p.inputBg)
		return uintptr(inputBrush)
	case w.WM_GETMINMAXINFO:
		if b == 0 {
			return 0
		}
		// 只写入最小跟踪尺寸，保留系统提供的其他窗口约束。
		var mi w.MINMAXINFO
		mi.PtMinTrackSize = w.POINT{X: px(540), Y: px(320)}
		procRtlMoveMemory.Call(b+unsafe.Offsetof(mi.PtMinTrackSize), uintptr(unsafe.Pointer(&mi.PtMinTrackSize)), unsafe.Sizeof(mi.PtMinTrackSize))
		return 0
	case w.WM_PAINT:
		paint(h)
		return 0
	case w.WM_ERASEBKGND:
		return 1
	case w.WM_SIZE:
		if wnd != 0 {
			syncLogTimer()
			draw()
			sample()
		}
		return 0
	case wmNotify:
		return handleLogNotify(b)
	case w.WM_COMMAND:
		code := a >> 16
		ctl := w.HWND(b)
		if search != 0 && ctl == search && code == 0x300 {
			scroll = 0
			syncSelectionOnSearch()
			draw()
		} else if idx := paneIndexForFilter(ctl); idx >= 0 && code == 0x300 {
			activePane = idx
			logPanes[idx].state = logRenderState{}
			updateLogPane(idx, true)
			draw()
		} else if code == 0x100 || code == 0x200 {
			if code == 0x100 {
				if idx := paneIndexForCtrl(ctl); idx >= 0 {
					activePane = idx
				} else if idx := paneIndexForFilter(ctl); idx >= 0 {
					activePane = idx
				}
			}
			draw()
		}
		return 0
	case w.WM_MOUSEWHEEL:
		delta := int(int16(a >> 16))
		if mode == "" {
			scroll = max(0, min(maxScroll, scroll-delta/120*56))
			draw()
		} else if mode == "settings" && len(draft.Tasks) > 0 {
			if delta < 0 {
				index++
			} else if delta > 0 {
				index = max(0, index-1)
			}
			draw()
		}
		return 0
	case w.WM_LBUTTONUP:
		if draggingSplit {
			draggingSplit = false
			procReleaseCapture.Call()
			savePrefs()
			draw()
			return 0
		}
		wasPressed := pressedKey != ""
		pressedKey = ""
		x, y := int32(int16(b)), int32(int16(b>>16))
		if v := findHit(x, y); v != nil {
			v.fn()
		} else if w.GetFocus() == search || paneIndexForFilter(w.GetFocus()) >= 0 {
			w.SetFocus(wnd)
			draw()
		} else if wasPressed {
			draw()
		}
		return 0
	case w.WM_RBUTTONUP:
		x, y := int32(int16(b)), int32(int16(b>>16))
		if v := findRightHit(x, y); v != nil {
			v.fn()
		}
		return 0
	case 0x0233: // WM_DROPFILES
		if dirs := extractDroppedDirs(a); len(dirs) > 0 {
			importFolders(dirs)
		}
		return 0
	case w.WM_CLOSE:
		hide()
		return 0
	case trayMsg:
		if b == w.WM_LBUTTONUP {
			show()
		} else if b == w.WM_RBUTTONUP {
			showTrayMenu(h)
		}
		return 0
	case wakeMsg, 0x312:
		show()
		return 0
	case w.WM_TIMER:
		if a == 4 {
			refreshScripts()
			return 0
		}
		if a == 2 {
			w.KillTimer(h, 2)
			noticeText = ""
			draw()
			return 0
		}
		if a == 3 {
			if mode != "log" || !w.IsWindowVisible(h) || w.IsIconic(h) {
				w.KillTimer(h, 3)
				return 0
			}
			if updateVisibleLogs() {
				draw()
			}
			return 0
		}
		w.KillTimer(h, 1)
		sample()
		return 0
	case trayCountMsg:
		updateTrayTip(int(a))
		return 0
	case 0x8008:
		opening = false
		warn(<-openResults)
		return 0
	case 0x8007:
		background.scanningScripts = false
		if err := <-background.scriptErrors; err != nil {
			warn(err)
		}
		if a != 0 {
			draw()
		}
		return 0
	case redrawMsg:
		draw()
		return 0
	case finished:
		busy = false
		warn(<-background.results)
		sample()
		draw()
		return 0
	case sampled:
		background.reading = false
		state = <-background.ready
		if background.pending {
			background.pending = false
			sample()
		}
		activeCount := 0
		for _, i := range state {
			if i.PID > 0 {
				activeCount++
			}
		}

		if (activeCount > 0 || busy) && w.IsWindowVisible(h) && !w.IsIconic(h) {
			w.SetTimer(h, 1, 2000, 0)
		}
		updateVisibleLogs()
		draw()
		return 0
	}
	return w.DefWindowProc(h, m, a, b)
}

// refreshScripts 返回工作台时异步同步命令，后台隐藏或编辑时跳过。
func refreshScripts() {
	if wnd == 0 || background.scanningScripts || mode != "" || !w.IsWindowVisible(wnd) || w.IsIconic(wnd) {
		return
	}
	background.scanningScripts = true
	h := wnd
	go func() {
		var changed uintptr
		ok, err := deck.syncAndSaveScripts()
		if err != nil {
			err = fmt.Errorf("同步脚本失败：%w", err)
		}
		background.scriptErrors <- err
		if ok {
			changed = 1
		}
		w.PostMessage(h, 0x8007, changed, 0)
	}()
}

// notifyTrayLocked 在任务生命周期变化时推送计数，隐藏窗口无需轮询。
func (a *App) notifyTrayLocked() {
	if a.trayNotify == nil {
		return
	}
	n := 0
	for _, r := range a.runs {
		if r.active() {
			n++
		}
	}
	a.trayNotify(n)
}
