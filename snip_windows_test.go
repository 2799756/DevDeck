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

// 验证高 DPI 缩放、提示条/尺寸徽标边界防裁切与离屏双缓冲绘制及释放。
func TestSnipLayoutAndRender(t *testing.T) {
	if got := snipScale(13, 96); got != 13 {
		t.Fatalf("96 DPI 缩放错误: %d", got)
	}
	if got := snipScale(13, 144); got != 20 {
		t.Fatalf("144 DPI 缩放错误: %d", got)
	}
	if got := snipScale(2, 192); got != 4 {
		t.Fatalf("192 DPI 线宽缩放错误: %d", got)
	}
	area := image.Rect(0, 0, 800, 600)
	// 右下角光标触发自动向左上方翻转且不越界。
	tip := snipTipRect(image.Pt(780, 580), 260, 36, 96, area)
	if !tip.In(area) || tip.Max.X > 780 || tip.Max.Y > 580 {
		t.Fatalf("提示条未正确翻向防裁切: %v", tip)
	}
	// 常规选区尺寸徽标放在左上角上方。
	above := snipSizeRect(image.Rect(120, 140, 420, 360), 96, 30, 96, area)
	if !above.In(area) || above.Max.Y > 140 {
		t.Fatalf("尺寸徽标应位于选区上方: %v", above)
	}
	// 顶边选区放不下上方时，自动落到选区下方。
	below := snipSizeRect(image.Rect(120, 2, 420, 200), 96, 30, 96, area)
	if !below.In(area) || below.Min.Y < 200 {
		t.Fatalf("贴顶选区尺寸徽标应落到下方: %v", below)
	}
	// 全高选区上下都放不下时，退回选区左上内侧。
	inside := snipSizeRect(image.Rect(0, 0, 800, 600), 96, 30, 96, area)
	if !inside.In(area) || inside.Min.Y <= 0 {
		t.Fatalf("全高选区尺寸徽标应回退到内侧: %v", inside)
	}

	// 在离屏位图上验证双缓冲背景预渲染、选区绘制与 GDI 句柄释放，不触碰真实屏幕。
	screen := w.GetDC(0)
	defer w.ReleaseDC(0, screen)
	o := &snipOverlay{width: 320, height: 200, cursor: image.Pt(60, 50), hasCursor: true}
	o.dc = w.CreateCompatibleDC(screen)
	header := w.BITMAPINFOHEADER{BiWidth: o.width, BiHeight: -o.height, BiPlanes: 1, BiBitCount: 32}
	header.BiSize = uint32(unsafe.Sizeof(header))
	o.bitmap = w.CreateDIBSection(screen, &header, 0, &o.pixels, 0, 0)
	if o.bitmap == 0 || o.pixels == nil {
		o.release()
		t.Fatal("创建离屏 DIB 失败")
	}
	o.old = w.SelectObject(o.dc, w.HGDIOBJ(o.bitmap))
	o.initBuffers(screen)
	if o.dimDC == 0 || o.dimOld == 0 || o.bufDC == 0 || o.bufOld == 0 {
		o.release()
		t.Fatal("初始化双缓冲 DC 失败")
	}
	o.renderTo(o.bufDC, 144, image.Rect(0, 0, 320, 200))
	if o.font == 0 || o.fontDPI != 144 {
		o.release()
		t.Fatalf("未按目标 DPI 创建字体: font=%v dpi=%d", o.font, o.fontDPI)
	}
	o.dragging = true
	o.start = image.Pt(40, 40)
	o.end = image.Pt(240, 160)
	o.renderTo(o.bufDC, 144, image.Rect(0, 0, 320, 200))
	o.release()
	if o.dc != 0 || o.dimDC != 0 || o.bufDC != 0 || o.font != 0 {
		t.Fatal("release 未清空所有 GDI 句柄")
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
		if got := w.SendMessage(o.hwnd, w.WM_ERASEBKGND, 0, 0); got != 1 {
			w.DestroyWindow(o.hwnd)
			t.Fatalf("WM_ERASEBKGND 应返回 1 防闪烁，实际 %d", got)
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
