package main

import (
	"encoding/json"
	"fmt"
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32             = windows.NewLazySystemDLL("user32.dll")
	procRegisterHotKey = user32.NewProc("RegisterHotKey")
	procCreateIconRes  = user32.NewProc("CreateIconFromResourceEx")
	procLoadIconScaled = comctl32DLL.NewProc("LoadIconWithScaleDown")
)

var (
	wnd     w.HWND
	deck    *App
	appIcon w.HICON

	settingsMu   sync.RWMutex
	appSettings  = defaultGlobalSettings()
	prefFile     string
	prefs        map[string]json.RawMessage
	dashboardURL string
)

const (
	shellUserCloseMsg = 0x8016
	localUpdateMsg    = 0x8018
	folderMsg         = 0x8013
	profileDialogMsg  = 0x8017
	wakeMsg           = 0x8005
)

type folderRequest struct {
	title  string
	multi  bool
	result chan []string
}

var folders = make(chan folderRequest, 1)

// u 将 Go 字符串转为 Windows UTF-16 指针。
func u(s string) *uint16 { v, _ := syscall.UTF16PtrFromString(s); return v }

// warn 优先把运行时提示发送到工作台界面，无可用工作台时回退到现代系统对话框。
func warn(e error) {
	if e != nil {
		warnNotice("提示", e.Error(), "")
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
	s := currentSettings()
	if s.Appearance.Theme != "system" {
		if next {
			s.Appearance.Theme = "dark"
		} else {
			s.Appearance.Theme = "light"
		}
		if _, err = saveGlobalSettings(filepath.Join(filepath.Dir(prefFile), "settings.json"), s); err != nil {
			return err
		}
		storeSettings(s)
	}
	desktopDark.Store(next)
	syncShellTheme(next)
	return nil
}

// currentSettings 读取只读配置快照。
func currentSettings() globalSettings {
	settingsMu.RLock()
	defer settingsMu.RUnlock()
	return appSettings
}

// storeSettings 发布完整配置并保留旧版主题偏好。
func storeSettings(s globalSettings) {
	settingsMu.Lock()
	appSettings = s
	settingsMu.Unlock()
	switch s.Appearance.Theme {
	case "dark":
		desktopDark.Store(true)
	case "light":
		desktopDark.Store(false)
	}
}

// 优先使用 EXE 图标组中的对应尺寸，缺少该尺寸时从较大图标缩小。
func buildAppIcon(size int32) w.HICON {
	if procLoadIconScaled.Find() == nil {
		var icon w.HICON
		hr, _, _ := procLoadIconScaled.Call(uintptr(w.GetModuleHandle(nil)), 1, uintptr(size), uintptr(size), uintptr(unsafe.Pointer(&icon)))
		if hr == 0 && icon != 0 {
			return icon
		}
	}
	return mascotIcon(size)
}

// mascotIcon 让 Windows 按目标像素尺寸解码头像。
func mascotIcon(size int32) w.HICON {
	data, err := workbenchFiles.ReadFile("workbench/assets/mascot.png")
	if err != nil || len(data) == 0 {
		return 0
	}
	h, _, _ := procCreateIconRes.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 1, 0x00030000, uintptr(size), uintptr(size), 0)
	return w.HICON(h)
}

// stopAllManagedJobs 退出前终止本应用启动的受管进程树。
func stopAllManagedJobs() {
	drainAgents("", "")
	if deck == nil {
		return
	}
	deck.mu.Lock()
	defer deck.mu.Unlock()
	for _, r := range deck.runs {
		r.stop = true
		if r.active() {
			_ = windows.TerminateJobObject(r.job, 1)
		}
	}
}

// main 初始化单实例、后台服务及 STA 消息循环。
func main() {
	enableProcessDpiAwareness()
	if len(os.Args) == 3 && os.Args[1] == localUpdateFlag {
		if err := applyLocalUpdate(os.Args[2]); err != nil {
			warnNative(fmt.Errorf("本地更新失败：%w", err))
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == uiShellFlag {
		if err := runUIShell(); err != nil {
			warnNative(fmt.Errorf("工作台初始化失败：%w", err))
			os.Exit(1)
		}
		return
	}
	runtime.LockOSThread()
	mutex, err := windows.CreateMutex(nil, false, u("Local\\Orvix.Native.03"))
	if mutex != 0 {
		defer windows.CloseHandle(mutex)
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		for i := 0; i < 100; i++ {
			if h := w.FindWindow(u("Orvix.Native.03"), nil); h != 0 {
				w.PostMessage(h, wakeMsg, 0, 0)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		return
	}
	if err != nil {
		warnNative(err)
		return
	}
	w.OleInitialize()
	defer w.OleUninitialize()
	name := u("Orvix.Native.03")
	if h := w.FindWindow(name, nil); h != 0 {
		w.PostMessage(h, wakeMsg, 0, 0)
		return
	}
	dir, e := os.UserConfigDir()
	if e != nil {
		warnNative(e)
		return
	}
	dir = filepath.Join(dir, "Orvix")
	if e = os.MkdirAll(dir, 0700); e != nil {
		warnNative(e)
		return
	}
	// 编辑器探测可能遍历多个磁盘目录，后台预热供工作台复用。
	go openers()
	loadPrefs(filepath.Join(dir, "ui.json"))
	settings, loadErr := loadGlobalSettings(filepath.Join(dir, "settings.json"))
	storeSettings(settings)

	deck = &App{projects: []Project{}, runs: map[string]*run{}, file: filepath.Join(dir, "projects.json")}
	if b, e := os.ReadFile(deck.file); e == nil {
		if e = decodeProjects(b, &deck.projects); e != nil {
			warnNative(e)
			return
		}
	} else if !os.IsNotExist(e) {
		warnNative(e)
		return
	}

	for i := range deck.projects {
		deck.projects[i].upgradeMavenStart()
	}
	inst := w.GetModuleHandle(nil)
	appIcon = buildAppIcon(w.GetSystemMetrics(w.SM_CXICON))
	if appIcon != 0 {
		defer w.DestroyIcon(appIcon)
	} else {
		appIcon = w.LoadIcon(0, w.MAKEINTRESOURCE(32512))
	}
	smallIcon := buildAppIcon(w.GetSystemMetrics(w.SM_CXSMICON))
	if smallIcon != 0 {
		defer w.DestroyIcon(smallIcon)
	}
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: name,
		LpfnWndProc:   syscall.NewCallback(proc),

		HIcon:   appIcon,
		HIconSm: smallIcon,
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	if w.RegisterClassEx(&cls) == 0 {
		warnNative(syscall.GetLastError())
		return
	}

	wnd = w.CreateWindowEx(0, name, name, 0, 0, 0, 0, 0, 0, 0, inst, nil)
	if wnd == 0 {
		warnNative(syscall.GetLastError())
		return
	}
	defer w.DestroyWindow(wnd)
	stop, err := startDashboard()
	if err != nil {
		warnNative(err)
		return
	}
	defer stop()
	if loadErr != nil {
		warnNotice("配置提示", loadErr.Error(), "")
	}
	ok, _, _ := procRegisterHotKey.Call(uintptr(wnd), 1, 0x4003, 68)
	openDashboard()
	syncSnipKeys()
	defer unregisterSnipKeys()
	if ok == 0 {
		warnNotice("快捷键提示", "Ctrl+Alt+D 已被占用，仍可从任务栏打开窗口", "")
	} else {
		defer user32.NewProc("UnregisterHotKey").Call(uintptr(wnd), 1)
	}
	var msg w.MSG
	for w.GetMessage(&msg, 0, 0, 0) > 0 {
		w.TranslateMessage(&msg)
		w.DispatchMessage(&msg)
	}
}

// proc 在消息线程处理热键、窗口退出和目录对话框。
func proc(h w.HWND, m uint32, a, b uintptr) uintptr {
	switch m {
	case snipSettingsMsg:
		syncSnipKeys()
	case 0x0312:
		if a == 2 || a == 3 {
			requestSnip(a == 3)
			return 0
		}
		fallthrough
	case wakeMsg:
		openDashboard()
	case profileDialogMsg:
		select {
		case q := <-profileDialogs:
			path, err := agentDialog(uintptr(wnd), q.kind)
			q.done <- profilePath{path, err}
		default:
		}
	case folderMsg:
		select {
		case q := <-folders:
			q.result <- pickFolders(q.title, q.multi)
		default:
		}
	case localUpdateMsg:
		if err := startLocalUpdate(); err != nil {
			warnNotice("无法重启并更新", err.Error(), "")
			return 0
		}
		w.PostQuitMessage(0)
	case shellUserCloseMsg, w.WM_CLOSE:
		w.PostQuitMessage(0)
	default:
		return w.DefWindowProc(h, m, a, b)
	}
	return 0
}

// openDashboard 打开或恢复工作台，启动失败时提示并退出主消息循环。
func openDashboard() {
	go func() {
		if err := openShellWindow(); err != nil {
			warnNative(err)
			w.PostMessage(wnd, w.WM_CLOSE, 0, 0)
		}
	}()
}

// openURL 通过系统资源管理器交给默认浏览器（startExternal 内部负责先移交前台焦点）。
func openURL(url string) error {
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return err
	}
	return startExternal(filepath.Join(root, "explorer.exe"), url)
}
