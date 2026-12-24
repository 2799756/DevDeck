package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	w "github.com/lxn/win"
)

const (
	snipSettingsMsg   = 0x8019
	shellSnipMsg      = 0x802d
	shellSnipReadyMsg = 0x802e
)

func snipKeys(s globalSettings) [2]string {
	if !s.Shortcuts.Enabled {
		return [2]string{}
	}
	return [2]string{s.Shortcuts.Bindings["snip"], s.Shortcuts.Bindings["snipNew"]}
}

// 将设置中已规范化的组合键转换为 Win32 修饰键和虚拟键码。
func snipKey(key string) (uintptr, uintptr) {
	parts := strings.Split(key, "+")
	mods := uintptr(0x4000)
	for _, m := range parts[:len(parts)-1] {
		mods |= map[string]uintptr{"Alt": 1, "Ctrl": 2, "Shift": 4, "Win": 8}[m]
	}
	k := parts[len(parts)-1]
	if len(k) == 1 && (k[0] >= 'A' && k[0] <= 'Z' || k[0] >= '0' && k[0] <= '9') {
		return mods, uintptr(k[0])
	}
	if strings.HasPrefix(k, "F") {
		n, _ := strconv.Atoi(k[1:])
		return mods, uintptr(111 + n)
	}
	return mods, map[string]uintptr{"Enter": 13, "Space": 32, "Tab": 9, "Esc": 27, "Delete": 46, "Backspace": 8, "Up": 38, "Down": 40, "Left": 37, "Right": 39, "Home": 36, "End": 35, ",": 188, ".": 190, "/": 191, ";": 186, "=": 187, "-": 189}[k]
}

func unregisterSnipKeys() {
	for id := uintptr(2); id <= 3; id++ {
		user32.NewProc("UnregisterHotKey").Call(uintptr(wnd), id)
	}
}

// 在创建主窗口的线程更新热键，允许两项交换绑定。
func syncSnipKeys() {
	unregisterSnipKeys()
	var failed []string
	for i, key := range snipKeys(currentSettings()) {
		if key == "" {
			continue
		}
		mods, vk := snipKey(key)
		if ok, _, _ := procRegisterHotKey.Call(uintptr(wnd), uintptr(i+2), mods, vk); ok == 0 {
			failed = append(failed, key)
		}
	}
	if len(failed) > 0 {
		warn(fmt.Errorf("截图快捷键 %s 注册失败，请在全局设置中更换组合键", strings.Join(failed, "、")))
	}
}

// 授权壳窗口取得焦点，框选前保持工作台原有的可见状态。
func requestSnip(fresh bool) {
	shellHostMu.Lock()
	p := activeProc
	shellHostMu.Unlock()
	if p == nil {
		return
	}
	user32.NewProc("AllowSetForegroundWindow").Call(uintptr(p.cmd.Process.Pid))
	cmd := shellDirective{Op: "snip"}
	if fresh {
		cmd.ID = 1
	}
	go func() {
		if err := p.send(cmd); err != nil {
			warn(err)
		}
	}()
}

type snipOverlay struct {
	hwnd            w.HWND
	dc              w.HDC
	bitmap          w.HBITMAP
	old             w.HGDIOBJ
	pixels          unsafe.Pointer
	width, height   int32
	start, end      image.Point
	dragging, fresh bool
}

// 窗口和 GDI 对象只由壳进程的消息线程访问。
var snip *snipOverlay
var snipClass uint16
var snipBusy bool
var snipResult = make(chan string, 1)

func (o *snipOverlay) release() {
	if o.old != 0 {
		w.SelectObject(o.dc, o.old)
	}
	if o.bitmap != 0 {
		w.DeleteObject(w.HGDIOBJ(o.bitmap))
	}
	if o.dc != 0 {
		w.DeleteDC(o.dc)
	}
}

// 在覆盖层出现前冻结整个虚拟桌面，支持原点为负数的副屏。
func startSnip(fresh bool) {
	if snip != nil || snipBusy {
		return
	}
	inst := w.GetModuleHandle(nil)
	name := u("DevDeckSnip")
	if snipClass == 0 {
		cls := w.WNDCLASSEX{HInstance: inst, LpszClassName: name, LpfnWndProc: syscall.NewCallback(snipProc), HCursor: w.LoadCursor(0, w.MAKEINTRESOURCE(32515))}
		cls.CbSize = uint32(unsafe.Sizeof(cls))
		snipClass = uint16(w.RegisterClassEx(&cls))
		if snipClass == 0 {
			warn(syscall.GetLastError())
			return
		}
	}
	x, y := w.GetSystemMetrics(w.SM_XVIRTUALSCREEN), w.GetSystemMetrics(w.SM_YVIRTUALSCREEN)
	o := &snipOverlay{width: w.GetSystemMetrics(w.SM_CXVIRTUALSCREEN), height: w.GetSystemMetrics(w.SM_CYVIRTUALSCREEN), fresh: fresh}
	screen := w.GetDC(0)
	defer w.ReleaseDC(0, screen)
	o.dc = w.CreateCompatibleDC(screen)
	header := w.BITMAPINFOHEADER{BiWidth: o.width, BiHeight: -o.height, BiPlanes: 1, BiBitCount: 32}
	header.BiSize = uint32(unsafe.Sizeof(header))
	o.bitmap = w.CreateDIBSection(screen, &header, 0, &o.pixels, 0, 0)
	if o.bitmap != 0 {
		o.old = w.SelectObject(o.dc, w.HGDIOBJ(o.bitmap))
	}
	if o.old == 0 || o.pixels == nil || !w.BitBlt(o.dc, 0, 0, o.width, o.height, screen, x, y, w.SRCCOPY|w.CAPTUREBLT) {
		o.release()
		warn(fmt.Errorf("无法截取桌面"))
		return
	}
	snip = o
	o.hwnd = w.CreateWindowEx(w.WS_EX_TOPMOST|w.WS_EX_TOOLWINDOW, name, name, w.WS_POPUP, x, y, o.width, o.height, 0, 0, inst, nil)
	if o.hwnd == 0 {
		snip = nil
		o.release()
		warn(fmt.Errorf("无法打开截图窗口"))
		return
	}
	w.ShowWindow(o.hwnd, w.SW_SHOW)
	w.SetForegroundWindow(o.hwnd)
	if w.GetForegroundWindow() != o.hwnd {
		w.DestroyWindow(o.hwnd)
		warn(fmt.Errorf("未能激活截图窗口，请重试"))
		return
	}
	w.UpdateWindow(o.hwnd)
}

func (o *snipOverlay) bounds() image.Rectangle {
	return image.Rectangle{Min: o.start, Max: o.end}.Canon().Intersect(image.Rect(0, 0, int(o.width), int(o.height)))
}

// 暗化未选区域，选区始终从原始桌面位图绘制。
func (o *snipOverlay) paint(h w.HWND) {
	var ps w.PAINTSTRUCT
	dc := w.BeginPaint(h, &ps)
	defer w.EndPaint(h, &ps)
	w.BitBlt(dc, 0, 0, o.width, o.height, o.dc, 0, 0, w.BLACKNESS)
	w.AlphaBlend(dc, 0, 0, o.width, o.height, o.dc, 0, 0, o.width, o.height, w.BLENDFUNCTION{SourceConstantAlpha: 165})
	if !o.dragging {
		var pt w.POINT
		w.GetCursorPos(&pt)
		w.ScreenToClient(h, &pt)
		label := "截图到当前对话"
		if o.fresh {
			label = "截图到新对话"
		}
		left := max(0, min(pt.X+18, o.width-340))
		top := max(0, min(pt.Y+24, o.height-40))
		rc := w.RECT{Left: left, Top: top, Right: left + 340, Bottom: top + 40}
		w.SetBkColor(dc, 0x30241a)
		w.SetTextColor(dc, 0xffffff)
		w.DrawTextEx(dc, u("  "+label+"  ·  拖动框选，Esc 取消  "), -1, &rc, w.DT_SINGLELINE|w.DT_VCENTER, nil)
		return
	}
	r := o.bounds()
	x, y := int32(r.Min.X), int32(r.Min.Y)
	w.BitBlt(dc, x, y, int32(r.Dx()), int32(r.Dy()), o.dc, x, y, w.SRCCOPY)
	w.DrawFocusRect(dc, &w.RECT{Left: x, Top: y, Right: int32(r.Max.X), Bottom: int32(r.Max.Y)})
}

// 只复制选区并把 Windows 的 BGRX 转为不透明 RGBA。
func snipImage(src []byte, stride int, r image.Rectangle) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		row := src[(r.Min.Y+y)*stride+r.Min.X*4:]
		out := img.Pix[y*img.Stride:]
		for i := 0; i < r.Dx()*4; i += 4 {
			out[i], out[i+1], out[i+2], out[i+3] = row[i+2], row[i+1], row[i], 255
		}
	}
	return img
}

func snipProc(h w.HWND, msg uint32, a, b uintptr) uintptr {
	o := snip
	if o == nil {
		return w.DefWindowProc(h, msg, a, b)
	}
	point := image.Pt(int(int16(b)), int(int16(b>>16)))
	switch msg {
	case w.WM_PAINT:
		o.paint(h)
	case w.WM_LBUTTONDOWN:
		o.start, o.end, o.dragging = point, point, true
		w.SetCapture(h)
		w.InvalidateRect(h, nil, false)
	case w.WM_MOUSEMOVE:
		if o.dragging {
			o.end = point
			w.InvalidateRect(h, nil, false)
		}
	case w.WM_LBUTTONUP:
		if !o.dragging {
			return 0
		}
		o.end = point
		r := o.bounds()
		if r.Empty() {
			w.DestroyWindow(h)
			return 0
		}
		w.GdiFlush()
		stride := int(o.width) * 4
		img := snipImage(unsafe.Slice((*byte)(o.pixels), stride*int(o.height)), stride, r)
		snipBusy = true
		host := currentShell.hwnd
		// 在覆盖层仍持有前台权限时激活工作台。
		w.SendMessage(host, shellActivateMsg, 0, 0)
		w.DestroyWindow(h)
		go encodeSnip(host, img, o.fresh)
	case w.WM_KEYDOWN, w.WM_SYSKEYDOWN:
		if a == w.VK_ESCAPE {
			w.DestroyWindow(h)
		}
	case w.WM_RBUTTONDOWN, w.WM_KILLFOCUS, w.WM_CAPTURECHANGED, w.WM_DISPLAYCHANGE:
		// 失焦和释放鼠标也可能发生在销毁过程中，避免重入 DestroyWindow。
		w.PostMessage(h, w.WM_CLOSE, 0, 0)
	case w.WM_DESTROY:
		snip = nil
		o.release()
	default:
		return w.DefWindowProc(h, msg, a, b)
	}
	return 0
}

// 后台编码，回到壳线程后只向本机工作台交付图片。
func encodeSnip(host w.HWND, img *image.RGBA, fresh bool) {
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	result := ""
	if encoder.Encode(&buf, img) == nil {
		result = fmt.Sprintf("window.receiveScreenshot?.('%s',%t)", base64.StdEncoding.EncodeToString(buf.Bytes()), fresh)
	}
	snipResult <- result
	w.PostMessage(host, shellSnipReadyMsg, 0, 0)
}

func (s *uiShell) deliverSnip() {
	select {
	case result := <-snipResult:
		snipBusy = false
		if result == "" || s.webview == nil {
			warn(fmt.Errorf("截图处理失败"))
			return
		}
		script := fmt.Sprintf("if(location.origin+'/'===%q){%s}", s.origin, result)
		hr, _, _ := syscall.SyscallN(s.webview.vtbl[29], uintptr(unsafe.Pointer(s.webview)), uintptr(unsafe.Pointer(u(script))), 0)
		if int32(hr) < 0 {
			warn(fmt.Errorf("截图传入工作台失败 (0x%x)", uint32(hr)))
		}
	default:
	}
}
