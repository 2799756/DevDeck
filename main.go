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
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32             = windows.NewLazySystemDLL("user32.dll")
	procRegisterHotKey = user32.NewProc("RegisterHotKey")
	procCreateIconRes  = user32.NewProc("CreateIconFromResourceEx")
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

// buildAppIcon 生成窗口图标。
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
		r.stop = true
		if r.active() {
			_ = windows.TerminateJobObject(r.job, 1)
		}
	}
}

// main 初始化单实例、后台服务及 STA 消息循环。
func main() {
	if len(os.Args) == 2 && os.Args[1] == uiShellFlag {
		if err := runUIShell(); err != nil {
			warn(fmt.Errorf("工作台初始化失败：%w", err))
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
	// 编辑器探测可能遍历多个磁盘目录，后台预热供工作台复用。
	go openers()
	loadPrefs(filepath.Join(dir, "ui.json"))
	settings, loadErr := loadGlobalSettings(filepath.Join(dir, "settings.json"))
	if loadErr != nil {
		warn(loadErr)
	}
	storeSettings(settings)

	deck = &App{projects: []Project{}, runs: map[string]*run{}, file: filepath.Join(dir, "projects.json")}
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
	if appIcon != 0 {
		defer w.DestroyIcon(appIcon)
	} else {
		appIcon = w.LoadIcon(0, w.MAKEINTRESOURCE(32512))
	}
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
	ok, _, _ := procRegisterHotKey.Call(uintptr(wnd), 1, 0x4003, 68)
	openDashboard()
	if ok == 0 {
		warn(fmt.Errorf("Ctrl+Alt+D 已被占用，仍可从任务栏打开窗口"))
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
	case wakeMsg, 0x0312:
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
			warn(err)
			w.PostMessage(wnd, w.WM_CLOSE, 0, 0)
		}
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
