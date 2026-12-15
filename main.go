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
	"time"
	"unsafe"
)

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	procRegisterHotKey  = user32.NewProc("RegisterHotKey")
	procCreatePopupMenu = user32.NewProc("CreatePopupMenu")
	procAppendMenuW     = user32.NewProc("AppendMenuW")
	procTrackPopupMenu  = user32.NewProc("TrackPopupMenu")
	procDestroyMenu     = user32.NewProc("DestroyMenu")
	procCreateIconRes   = user32.NewProc("CreateIconFromResourceEx")
)

var (
	wnd     w.HWND
	deck    *App
	tray    w.NOTIFYICONDATA
	appIcon w.HICON

	lastTrayCnt  = -1
	prefFile     string
	prefs        map[string]json.RawMessage
	dashboardURL string
)

const (
	folderMsg     = 0x8013
	agentAlertMsg = 0x8014
	trayCountMsg  = 0x8012
	wakeMsg       = 0x8005
	trayMsg       = 0x8002
)

type folderRequest struct {
	title  string
	multi  bool
	result chan []string
}

var folders = make(chan folderRequest, 1)

// u 将 Go 字符串转为 Windows UTF-16 指针。
func u(s string) *uint16 { v, _ := syscall.UTF16PtrFromString(s); return v }

// warn 弹出简短错误提示。
func warn(e error) {
	if e != nil {
		w.MessageBox(wnd, u(e.Error()), u("DevDeck"), w.MB_ICONWARNING)
	}
}

// loadPrefs 保留已有界面设置并读取主题。
func loadPrefs(path string) {
	prefFile = path
	data, _ := os.ReadFile(path)
	_ = json.Unmarshal(data, &prefs)
	var dark bool
	_ = json.Unmarshal(prefs["dark"], &dark)
	desktopDark.Store(dark)
}

// toggleTheme 成功写入偏好后切换主题。
func toggleTheme() error {
	if prefs == nil {
		prefs = make(map[string]json.RawMessage)
	}
	next := !desktopDark.Load()
	prefs["dark"], _ = json.Marshal(next)
	raw, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	if err = atomicWrite(prefFile, raw); err != nil {
		return err
	}
	desktopDark.Store(next)
	syncShellTheme(next)
	return nil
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

	procAppendMenuW.Call(menu, 0, 1001, uintptr(unsafe.Pointer(u("打开 DevDeck (Ctrl+Alt+D)"))))

	procAppendMenuW.Call(menu, 0, 1002, uintptr(unsafe.Pointer(u("在浏览器标签页打开"))))
	procAppendMenuW.Call(menu, 0x0800, 0, 0)
	procAppendMenuW.Call(menu, 0, 1003, uintptr(unsafe.Pointer(u("停止全部本地服务"))))
	procAppendMenuW.Call(menu, 0, 1004, uintptr(unsafe.Pointer(u("退出并停止所有任务"))))
	var pt w.POINT
	w.GetCursorPos(&pt)
	w.SetForegroundWindow(h)
	cmd, _, _ := procTrackPopupMenu.Call(menu, 0x0100|0x0002, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(h), 0)
	w.PostMessage(h, 0, 0, 0)
	switch cmd {
	case 1001:
		openDashboard(false)
	case 1002:
		openDashboard(true)
	case 1003:
		go func() { warn(deck.desktopAction(desktopRequest{Op: "stopAll"})) }()
	case 1004:
		w.PostQuitMessage(0)
	}
}

// main 初始化单实例、后台服务及 STA 消息循环。
func main() {
	if len(os.Args) == 2 && os.Args[1] == uiShellFlag {
		if err := runUIShell(); err != nil {
			os.Exit(1)
		}
		return
	}
	runtime.LockOSThread()
	mutex, err := windows.CreateMutex(nil, false, u("Local\\DevDeck.Native.03"))
	if mutex != 0 {
		defer windows.CloseHandle(mutex)
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		for i := 0; i < 100; i++ {
			if h := w.FindWindow(u("DevDeck.Native.03"), nil); h != 0 {
				w.PostMessage(h, wakeMsg, 0, 0)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		return
	}
	if err != nil {
		warn(err)
		return
	}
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
	appIcon = buildAppIcon()
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: name,
		LpfnWndProc:   syscall.NewCallback(proc),

		HIcon:   appIcon,
		HIconSm: appIcon,
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	if w.RegisterClassEx(&cls) == 0 {
		warn(syscall.GetLastError())
		return
	}

	defer w.DestroyIcon(appIcon)
	wnd = w.CreateWindowEx(0, name, name, 0, 0, 0, 0, 0, 0, 0, inst, nil)
	if wnd == 0 {
		warn(syscall.GetLastError())
		return
	}
	defer w.DestroyWindow(wnd)
	stop, err := startDashboard()
	if err != nil {
		warn(err)
		return
	}
	defer stop()
	tray = w.NOTIFYICONDATA{HWnd: wnd, UID: 1, UFlags: 7, UCallbackMessage: trayMsg, HIcon: appIcon}
	tray.CbSize = uint32(unsafe.Sizeof(tray))
	copy(tray.SzTip[:], syscall.StringToUTF16("DevDeck"))
	w.Shell_NotifyIcon(w.NIM_ADD, &tray)
	defer w.Shell_NotifyIcon(w.NIM_DELETE, &tray)
	ok, _, _ := procRegisterHotKey.Call(uintptr(wnd), 1, 0x4003, 68)
	openDashboard(false)
	if ok == 0 {
		warn(fmt.Errorf("Ctrl+Alt+D 已占用，可从托盘打开"))
	} else {
		defer user32.NewProc("UnregisterHotKey").Call(uintptr(wnd), 1)
	}
	var msg w.MSG
	for w.GetMessage(&msg, 0, 0, 0) > 0 {
		w.TranslateMessage(&msg)
		w.DispatchMessage(&msg)
	}
}

// proc 在消息线程处理热键、托盘和目录对话框。
func proc(h w.HWND, m uint32, a, b uintptr) uintptr {
	switch m {
	case wakeMsg, 0x0312:
		openDashboard(false)
	case trayMsg:
		if b == w.WM_LBUTTONUP {
			openDashboard(false)
		} else if b == w.WM_RBUTTONUP {
			showTrayMenu(h)
		}
	case agentAlertMsg:
		// 通知只使用固定状态文本，避免泄露项目和提示词。
		titles := [...]string{"任务等待审批", "任务已完成", "任务失败或超时"}
		if a < uintptr(len(titles)) {
			n := tray
			n.UFlags = w.NIF_INFO
			copy(n.SzInfoTitle[:], syscall.StringToUTF16("DevDeck"))
			copy(n.SzInfo[:], syscall.StringToUTF16(titles[a]))
			w.Shell_NotifyIcon(w.NIM_MODIFY, &n)
		}
	case trayCountMsg:
		updateTrayTip(int(a))
	case folderMsg:
		select {
		case q := <-folders:
			q.result <- pickFolders(q.title, q.multi)
		default:
		}
	case w.WM_CLOSE:
		w.PostQuitMessage(0)
	default:
		return w.DefWindowProc(h, m, a, b)
	}
	return 0
}

// openDashboard 优先使用按需拉起的无边框 WebView2 壳窗口，标签页模式直接交由默认浏览器。
func openDashboard(tab bool) {
	go func() {
		if tab {
			warn(openURL(dashboardURL))
			return
		}
		warn(openShellWindow())
	}()
}

// openURL 通过系统资源管理器交给默认浏览器。
func openURL(url string) error {
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return err
	}
	return startExternal(filepath.Join(root, "explorer.exe"), url)
}

// alertAgent 交由托盘所属线程显示通知。
func alertAgent(code uintptr) { w.PostMessage(wnd, agentAlertMsg, code, 0) }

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
