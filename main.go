package main

import (
	"context"
	"embed"
	"encoding/binary"
	"encoding/json"
	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wr "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"
)

//go:embed all:frontend/dist
var assets embed.FS

func (a *App) Compact(on bool) {
	ctx := a.ctx
	wr.WindowShow(ctx)
	wr.WindowUnminimise(ctx)
	wr.WindowSetAlwaysOnTop(ctx, on)
	if on {
		wr.WindowSetSize(ctx, 760, 540)
	} else {
		wr.WindowSetSize(ctx, 1160, 760)
	}
	wr.WindowCenter(ctx)
	wr.EventsEmit(ctx, "compact", on)
}
func icon() []byte {
	b := make([]byte, 62+1024+64)
	b[2] = 1
	b[4] = 1
	b[6] = 16
	b[7] = 16
	b[10] = 1
	b[12] = 32
	b[18] = 22
	binary.LittleEndian.PutUint32(b[14:], uint32(len(b)-22))
	b[22] = 40
	b[26] = 16
	b[30] = 32
	b[34] = 1
	b[36] = 32
	for i := 0; i < 256; i++ {
		x, y := i%16, i/16
		col := uint32(0xff172239)
		if x >= 3 && x <= 12 && y >= 3 && y <= 12 && (x <= 5 || x >= 10 || y <= 4 || y >= 11) {
			col = 0xff53e0ba
		}
		binary.LittleEndian.PutUint32(b[62+i*4:], col)
	}
	return b
}
func (a *App) hotkey() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	u := windows.NewLazySystemDLL("user32.dll")
	ok, _, _ := u.NewProc("RegisterHotKey").Call(0, 1, 0x4003, 68)
	if ok == 0 {
		wr.MessageDialog(a.ctx, wr.MessageDialogOptions{Title: "DevDeck", Message: "Ctrl+Alt+D 已占用，可通过托盘打开工作台"})
		return
	}
	var msg struct {
		hwnd    uintptr
		message uint32
		w, l    uintptr
		rest    [24]byte
	}
	get := u.NewProc("GetMessageW")
	for {
		n, _, _ := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int(n) <= 0 {
			return
		}
		if msg.message == 0x312 {
			a.Compact(true)
		}
	}
}
func (a *App) tray() {
	systray.Run(func() {
		systray.SetIcon(icon())
		systray.SetTooltip("DevDeck")
		show := systray.AddMenuItem("打开工作台", "")
		mini := systray.AddMenuItem("悬浮窗  Ctrl+Alt+D", "")
		quit := systray.AddMenuItem("退出并停止任务", "")
		go func() {
			for {
				select {
				case <-show.ClickedCh:
					a.Compact(false)
				case <-mini.ClickedCh:
					a.Compact(true)
				case <-quit.ClickedCh:
					wr.Quit(a.ctx)
					return
				}
			}
		}()
	}, func() {})
}
func main() {
	dir, e := os.UserConfigDir()
	if e != nil {
		panic(e)
	}
	dir = filepath.Join(dir, "DevDeck")
	if e = os.MkdirAll(dir, 0700); e != nil {
		panic(e)
	}
	a := &App{projects: []Project{}, runs: map[string]*run{}, file: filepath.Join(dir, "projects.json")}
	if b, e := os.ReadFile(a.file); e == nil {
		if e = json.Unmarshal(b, &a.projects); e != nil {
			panic(e)
		}
	} else if !os.IsNotExist(e) {
		panic(e)
	}
	root, _ := fs.Sub(assets, "frontend/dist")
	e = wails.Run(&options.App{Title: "DevDeck", Width: 1160, Height: 760, MinWidth: 640, MinHeight: 420, HideWindowOnClose: true,
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "devdeck.local.workbench", OnSecondInstanceLaunch: func(options.SecondInstanceData) { a.Compact(false) }},
		AssetServer:        &assetserver.Options{Assets: root}, Bind: []interface{}{a},
		OnStartup:  func(ctx context.Context) { a.ctx = ctx },
		OnDomReady: func(ctx context.Context) { go a.tray(); go a.hotkey() },
		OnShutdown: func(ctx context.Context) {
			systray.Quit()
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, r := range a.runs {
				if r.active() {
					windows.TerminateJobObject(r.job, 1)
				}
			}
		},
	})
	if e != nil {
		panic(e)
	}
}
