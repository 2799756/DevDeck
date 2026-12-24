package main

import (
	"bytes"
	w "github.com/lxn/win"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestSnipKeys(t *testing.T) {
	s := defaultGlobalSettings()
	if got := snipKeys(s); got != [2]string{"Ctrl+Alt+S", "Ctrl+Alt+A"} {
		t.Fatal(got)
	}
	for key, want := range map[string][2]uintptr{"Ctrl+Alt+S": {0x4003, 'S'}, "Ctrl+Alt+A": {0x4003, 'A'}, "F24": {0x4000, 135}, "Shift+Win+Up": {0x400c, 38}, "Ctrl+,": {0x4002, 188}} {
		mods, vk := snipKey(key)
		if [2]uintptr{mods, vk} != want {
			t.Fatal(key, mods, vk)
		}
	}
	s.Shortcuts.Enabled = false
	if snipKeys(s) != [2]string{} {
		t.Fatal("禁用后仍注册截图热键")
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"shortcuts":{"bindings":{"dock":"Ctrl+Alt+S","files":"Ctrl+Alt+A"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadGlobalSettings(path)
	if err != nil || got.Shortcuts.Bindings["dock"] != "Ctrl+Alt+S" || got.Shortcuts.Bindings["files"] != "Ctrl+Alt+A" || snipKeys(got) != [2]string{"Ctrl+Alt+Shift+S", "Ctrl+Alt+Shift+A"} {
		t.Fatal(err, got.Shortcuts)
	}
}

// 验证反向框选、越界裁剪和像素通道，测试不读取真实桌面。
func TestSnipImage(t *testing.T) {
	o := snipOverlay{width: 3, height: 2, start: image.Pt(5, 2), end: image.Pt(1, -2)}
	r := o.bounds()
	if r != image.Rect(1, 0, 3, 2) {
		t.Fatal(r)
	}
	pixels := []byte{0, 0, 0, 0, 1, 2, 3, 0, 4, 5, 6, 0, 0, 0, 0, 0, 7, 8, 9, 0, 10, 11, 12, 0}
	img := snipImage(pixels, 12, r)
	if !bytes.Equal(img.Pix, []byte{3, 2, 1, 255, 6, 5, 4, 255, 9, 8, 7, 255, 12, 11, 10, 255}) {
		t.Fatal(img.Pix)
	}
	o.end = o.start
	if !o.bounds().Empty() {
		t.Fatal("空选区不应生成截图")
	}
}

// 用隐藏窗口验证原生消息分发和取消清理，不抢焦点、不截取用户屏幕。
func TestSnipCancel(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inst := w.GetModuleHandle(nil)
	name := u("DevDeckSnipTest")
	cls := w.WNDCLASSEX{HInstance: inst, LpszClassName: name, LpfnWndProc: syscall.NewCallback(snipProc)}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	if w.RegisterClassEx(&cls) == 0 {
		t.Fatal(syscall.GetLastError())
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(name)), uintptr(inst))
	for _, key := range []uintptr{w.VK_ESCAPE, 0} {
		o := &snipOverlay{width: 64, height: 64}
		snip = o
		o.hwnd = w.CreateWindowEx(w.WS_EX_TOOLWINDOW, name, name, w.WS_POPUP, 0, 0, 64, 64, 0, 0, inst, nil)
		if o.hwnd == 0 {
			snip = nil
			t.Fatal(syscall.GetLastError())
		}
		if key != 0 {
			w.SendMessage(o.hwnd, w.WM_KEYDOWN, key, 0)
		} else {
			o.dragging = true
			w.SendMessage(o.hwnd, w.WM_LBUTTONUP, 0, 0)
		}
		if snip != nil || snipBusy {
			w.DestroyWindow(o.hwnd)
			t.Fatal("取消后未清理框选窗口")
		}
	}
}
