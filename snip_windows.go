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
	"golang.org/x/sys/windows"
)

const (
	snipSettingsMsg   = 0x8019
	shellSnipMsg      = 0x802d
	shellSnipReadyMsg = 0x802e

	// Win32 COLORREF 按 0x00BBGGRR 排布，与主站深色液态玻璃和 Apple 系统蓝一致。
	snipAccentColor = 0x00FF840A // #0A84FF
	snipPillBg      = 0x00241F1E // #1E1F24
	snipPillBorder  = 0x004A4442 // #42444A
	snipPillText    = 0x00FCF8F8 // #F8F8FC
	snipWhite       = 0x00FFFFFF

	snipNullBrush        = 5
	snipTransparentMode  = 1
	snipMonitorNearest   = 2
	snipClearTypeQuality = 5
)

var (
	shcoreDLL            = windows.NewLazySystemDLL("shcore.dll")
	procGetDpiForMonitor = shcoreDLL.NewProc("GetDpiForMonitor")
	procMonitorFromRect  = user32.NewProc("MonitorFromRect")
	procGetMonitorInfoW  = user32.NewProc("GetMonitorInfoW")
	procCreateFontW      = gdi32DLL.NewProc("CreateFontW")
	procCreatePen        = gdi32DLL.NewProc("CreatePen")
	procRoundRect        = gdi32DLL.NewProc("RoundRect")
	procRectangle        = gdi32DLL.NewProc("Rectangle")
	procGetStockObject   = gdi32DLL.NewProc("GetStockObject")
	procSetBkMode        = gdi32DLL.NewProc("SetBkMode")
)

type snipMonitorInfo struct {
	cbSize    uint32
	rcMonitor w.RECT
	rcWork    w.RECT
	dwFlags   uint32
}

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
		warnNotice("快捷键冲突", fmt.Sprintf("截图快捷键 %s 注册失败，请在全局设置中更换组合键", strings.Join(failed, "、")), "shortcuts")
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

// 按目标显示器 DPI 缩放逻辑像素，确保多屏高分下提示条、线宽和角标一致。
func snipScale(v, dpi int32) int32 {
	if v <= 0 {
		return 0
	}
	if dpi <= 0 {
		dpi = 96
	}
	scaled := (v*dpi + 48) / 96
	if scaled < 1 {
		return 1
	}
	return scaled
}

// 计算未框选时的提示胶囊位置，靠近边缘时自动翻向并限制在当前显示器内。
func snipTipRect(cursor image.Point, tipW, tipH, dpi int32, area image.Rectangle) image.Rectangle {
	margin := int(snipScale(12, dpi))
	offX := int(snipScale(16, dpi))
	offY := int(snipScale(22, dpi))
	wPx, hPx := int(tipW), int(tipH)
	left := cursor.X + offX
	top := cursor.Y + offY
	if left+wPx > area.Max.X-margin {
		left = cursor.X - offX - wPx
	}
	if top+hPx > area.Max.Y-margin {
		top = cursor.Y - offY - hPx
	}
	maxLeft := max(area.Min.X, area.Max.X-wPx-margin)
	maxTop := max(area.Min.Y, area.Max.Y-hPx-margin)
	left = min(max(left, area.Min.X+margin), maxLeft)
	top = min(max(top, area.Min.Y+margin), maxTop)
	return image.Rect(left, top, left+wPx, top+hPx)
}

// 计算框选尺寸徽标位置：优先贴在选区左上角上方，顶部空间不足时转到下方或选区内侧。
func snipSizeRect(sel image.Rectangle, badgeW, badgeH, dpi int32, area image.Rectangle) image.Rectangle {
	gap := int(snipScale(8, dpi))
	margin := int(snipScale(8, dpi))
	wPx, hPx := int(badgeW), int(badgeH)
	left := sel.Min.X
	top := sel.Min.Y - hPx - gap
	if top < area.Min.Y+margin {
		if sel.Max.Y+gap+hPx <= area.Max.Y-margin {
			top = sel.Max.Y + gap
		} else {
			top = sel.Min.Y + gap
			left = sel.Min.X + gap
		}
	}
	maxLeft := max(area.Min.X, area.Max.X-wPx-margin)
	maxTop := max(area.Min.Y, area.Max.Y-hPx-margin)
	left = min(max(left, area.Min.X+margin), maxLeft)
	top = min(max(top, area.Min.Y+margin), maxTop)
	return image.Rect(left, top, left+wPx, top+hPx)
}

// 优先按屏幕坐标所在显示器查询有效 DPI，兼顾混用缩放的多屏桌面。
func snipDPIForPoint(h w.HWND, screenPt w.POINT) int32 {
	if procMonitorFromRect.Find() == nil && procGetDpiForMonitor.Find() == nil {
		rc := w.RECT{Left: screenPt.X, Top: screenPt.Y, Right: screenPt.X + 1, Bottom: screenPt.Y + 1}
		if mon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), snipMonitorNearest); mon != 0 {
			var dx, dy uint32
			if hr, _, _ := procGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); hr == 0 && dx > 0 {
				return int32(dx)
			}
		}
	}
	if h != 0 && procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(uintptr(h)); d > 0 {
			return int32(d)
		}
	}
	return 96
}

// 返回屏幕坐标所在显示器在覆盖层客户区中的边界，防止提示条跨屏裁切。
func snipMonitorBounds(screenPt w.POINT, originX, originY, width, height int32) image.Rectangle {
	full := image.Rect(0, 0, int(width), int(height))
	if procMonitorFromRect.Find() == nil && procGetMonitorInfoW.Find() == nil {
		rc := w.RECT{Left: screenPt.X, Top: screenPt.Y, Right: screenPt.X + 1, Bottom: screenPt.Y + 1}
		if mon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), snipMonitorNearest); mon != 0 {
			info := snipMonitorInfo{cbSize: uint32(unsafe.Sizeof(snipMonitorInfo{}))}
			if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&info))); ok != 0 {
				local := image.Rect(
					int(info.rcMonitor.Left-originX),
					int(info.rcMonitor.Top-originY),
					int(info.rcMonitor.Right-originX),
					int(info.rcMonitor.Bottom-originY),
				).Intersect(full)
				if !local.Empty() {
					return local
				}
			}
		}
	}
	return full
}

type snipOverlay struct {
	hwnd            w.HWND
	originX         int32
	originY         int32
	dc              w.HDC
	bitmap          w.HBITMAP
	old             w.HGDIOBJ
	dimDC           w.HDC
	dimBitmap       w.HBITMAP
	dimOld          w.HGDIOBJ
	bufDC           w.HDC
	bufBitmap       w.HBITMAP
	bufOld          w.HGDIOBJ
	firstFrameReady bool
	font            w.HGDIOBJ
	fontDPI         int32
	pixels          unsafe.Pointer
	width, height   int32
	cursor          image.Point
	hasCursor       bool
	start, end      image.Point
	dragging, fresh bool
}

// 窗口和 GDI 对象只由壳进程的消息线程访问。
var snip *snipOverlay
var snipClass uint16
var snipBusy bool
var snipResult = make(chan string, 1)

func (o *snipOverlay) release() {
	if o.font != 0 {
		w.DeleteObject(o.font)
		o.font = 0
		o.fontDPI = 0
	}
	if o.bufOld != 0 {
		w.SelectObject(o.bufDC, o.bufOld)
		o.bufOld = 0
	}
	if o.bufBitmap != 0 {
		w.DeleteObject(w.HGDIOBJ(o.bufBitmap))
		o.bufBitmap = 0
	}
	if o.bufDC != 0 {
		w.DeleteDC(o.bufDC)
		o.bufDC = 0
	}
	if o.dimOld != 0 {
		w.SelectObject(o.dimDC, o.dimOld)
		o.dimOld = 0
	}
	if o.dimBitmap != 0 {
		w.DeleteObject(w.HGDIOBJ(o.dimBitmap))
		o.dimBitmap = 0
	}
	if o.dimDC != 0 {
		w.DeleteDC(o.dimDC)
		o.dimDC = 0
	}
	if o.old != 0 {
		w.SelectObject(o.dc, o.old)
		o.old = 0
	}
	if o.bitmap != 0 {
		w.DeleteObject(w.HGDIOBJ(o.bitmap))
		o.bitmap = 0
	}
	if o.dc != 0 {
		w.DeleteDC(o.dc)
		o.dc = 0
	}
}

// 预渲染暗化背景和离屏双缓冲，避免拖动框选时重复全屏混合造成闪烁。
func (o *snipOverlay) initBuffers(screen w.HDC) {
	o.dimDC = w.CreateCompatibleDC(screen)
	if o.dimDC != 0 {
		o.dimBitmap = w.CreateCompatibleBitmap(screen, o.width, o.height)
		if o.dimBitmap != 0 {
			o.dimOld = w.SelectObject(o.dimDC, w.HGDIOBJ(o.dimBitmap))
			if o.dimOld != 0 {
				w.BitBlt(o.dimDC, 0, 0, o.width, o.height, o.dc, 0, 0, w.BLACKNESS)
				w.AlphaBlend(o.dimDC, 0, 0, o.width, o.height, o.dc, 0, 0, o.width, o.height, w.BLENDFUNCTION{SourceConstantAlpha: 150})
			}
		}
	}
	o.bufDC = w.CreateCompatibleDC(screen)
	if o.bufDC != 0 {
		o.bufBitmap = w.CreateCompatibleBitmap(screen, o.width, o.height)
		if o.bufBitmap != 0 {
			o.bufOld = w.SelectObject(o.bufDC, w.HGDIOBJ(o.bufBitmap))
		}
	}
}

// 按当前显示器 DPI 缓存 ClearType 字体，跨屏移动时自动更新字号。
func (o *snipOverlay) ensureFont(dpi int32) w.HGDIOBJ {
	if o.font != 0 && o.fontDPI == dpi {
		return o.font
	}
	if o.font != 0 {
		w.DeleteObject(o.font)
		o.font = 0
		o.fontDPI = 0
	}
	if procCreateFontW.Find() != nil {
		return 0
	}
	height := -snipScale(13, dpi)
	face := u("Microsoft YaHei UI")
	f, _, _ := procCreateFontW.Call(
		uintptr(height),
		0, 0, 0,
		500, // FW_MEDIUM
		0, 0, 0,
		1, // DEFAULT_CHARSET
		0, 0,
		snipClearTypeQuality,
		0,
		uintptr(unsafe.Pointer(face)),
	)
	if f != 0 {
		o.font = w.HGDIOBJ(f)
		o.fontDPI = dpi
	}
	return o.font
}

// 在覆盖层出现前冻结整个虚拟桌面，支持原点为负数的副屏。
func startSnip(fresh bool) {
	if snip != nil || snipBusy {
		return
	}
	inst := w.GetModuleHandle(nil)
	name := u("OrvixSnip")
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
	o := &snipOverlay{
		originX: x,
		originY: y,
		width:   w.GetSystemMetrics(w.SM_CXVIRTUALSCREEN),
		height:  w.GetSystemMetrics(w.SM_CYVIRTUALSCREEN),
		fresh:   fresh,
	}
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
	o.initBuffers(screen)
	snip = o
	o.hwnd = w.CreateWindowEx(w.WS_EX_TOPMOST|w.WS_EX_TOOLWINDOW, name, name, w.WS_POPUP, x, y, o.width, o.height, 0, 0, inst, nil)
	if o.hwnd == 0 {
		snip = nil
		o.release()
		warn(fmt.Errorf("无法打开截图窗口"))
		return
	}
	// 避免全屏浮层淡入淡出时露出桌面，显示前先合成首帧。
	if procDwmSetWindowAttr.Find() == nil {
		disabled := int32(1)
		procDwmSetWindowAttr.Call(uintptr(o.hwnd), 3, uintptr(unsafe.Pointer(&disabled)), 4) // DWMWA_TRANSITIONS_FORCEDISABLED
	}
	if o.bufDC != 0 && o.bufOld != 0 {
		o.renderFrame(o.hwnd, o.bufDC)
		o.firstFrameReady = true
	}
	w.ShowWindow(o.hwnd, w.SW_SHOW)
	w.UpdateWindow(o.hwnd)
	w.SetForegroundWindow(o.hwnd)
	if w.GetForegroundWindow() != o.hwnd {
		w.DestroyWindow(o.hwnd)
		warn(fmt.Errorf("未能激活截图窗口，请重试"))
		return
	}
}

func (o *snipOverlay) bounds() image.Rectangle {
	return image.Rectangle{Min: o.start, Max: o.end}.Canon().Intersect(image.Rect(0, 0, int(o.width), int(o.height)))
}

// 测量胶囊文字实际尺寸并附加 DPI 缩放后的内边距，避免高分屏裁切。
func measureSnipPill(dc w.HDC, text string, dpi int32) (int32, int32) {
	rc := w.RECT{}
	w.DrawTextEx(dc, u(text), -1, &rc, w.DT_SINGLELINE|w.DT_CALCRECT, nil)
	padX := snipScale(12, dpi)
	padY := snipScale(6, dpi)
	width := max(rc.Right-rc.Left+padX*2, snipScale(48, dpi))
	height := max(rc.Bottom-rc.Top+padY*2, snipScale(28, dpi))
	return width, height
}

// 绘制圆角深色提示或尺寸胶囊，沿用工作台高对比度暗色浮层质感。
func drawSnipPill(dc w.HDC, text string, rect image.Rectangle, dpi int32) {
	brush, _, _ := procCreateSolidBrushSh.Call(snipPillBg)
	pen, _, _ := procCreatePen.Call(0, uintptr(snipScale(1, dpi)), snipPillBorder)
	var oldBrush, oldPen w.HGDIOBJ
	if brush != 0 {
		oldBrush = w.SelectObject(dc, w.HGDIOBJ(brush))
	}
	if pen != 0 {
		oldPen = w.SelectObject(dc, w.HGDIOBJ(pen))
	}
	radius := snipScale(10, dpi)
	if procRoundRect.Find() == nil {
		procRoundRect.Call(
			uintptr(dc),
			uintptr(rect.Min.X), uintptr(rect.Min.Y), uintptr(rect.Max.X), uintptr(rect.Max.Y),
			uintptr(radius), uintptr(radius),
		)
	} else {
		rc := w.RECT{Left: int32(rect.Min.X), Top: int32(rect.Min.Y), Right: int32(rect.Max.X), Bottom: int32(rect.Max.Y)}
		procFillRectShell.Call(uintptr(dc), uintptr(unsafe.Pointer(&rc)), brush)
	}
	if oldPen != 0 {
		w.SelectObject(dc, oldPen)
	}
	if oldBrush != 0 {
		w.SelectObject(dc, oldBrush)
	}
	if pen != 0 {
		w.DeleteObject(w.HGDIOBJ(pen))
	}
	if brush != 0 {
		w.DeleteObject(w.HGDIOBJ(brush))
	}
	procSetBkMode.Call(uintptr(dc), snipTransparentMode)
	w.SetTextColor(dc, snipPillText)
	rc := w.RECT{Left: int32(rect.Min.X), Top: int32(rect.Min.Y), Right: int32(rect.Max.X), Bottom: int32(rect.Max.Y)}
	w.DrawTextEx(dc, u(text), -1, &rc, w.DT_SINGLELINE|w.DT_VCENTER|w.DT_CENTER, nil)
}

// 绘制清晰的品牌蓝实线边框、四角手柄与实时像素尺寸徽标。
func drawSnipSelectionChrome(dc w.HDC, r image.Rectangle, dpi int32, area image.Rectangle) {
	penW := snipScale(2, dpi)
	nullBrush, _, _ := procGetStockObject.Call(snipNullBrush)
	accentPen, _, _ := procCreatePen.Call(0, uintptr(penW), snipAccentColor)
	if accentPen != 0 {
		oldBrush := w.SelectObject(dc, w.HGDIOBJ(nullBrush))
		oldPen := w.SelectObject(dc, w.HGDIOBJ(accentPen))
		procRectangle.Call(uintptr(dc), uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Max.X), uintptr(r.Max.Y))
		w.SelectObject(dc, oldPen)
		w.SelectObject(dc, oldBrush)
		w.DeleteObject(w.HGDIOBJ(accentPen))
	}
	// 选区足够大时在四角绘制白底蓝边小方点，增强亮暗桌面下的边界识别。
	half := int(snipScale(3, dpi))
	if r.Dx() >= half*6 && r.Dy() >= half*6 {
		whiteBrush, _, _ := procCreateSolidBrushSh.Call(snipWhite)
		handlePen, _, _ := procCreatePen.Call(0, uintptr(snipScale(1, dpi)), snipAccentColor)
		if whiteBrush != 0 && handlePen != 0 {
			oldBrush := w.SelectObject(dc, w.HGDIOBJ(whiteBrush))
			oldPen := w.SelectObject(dc, w.HGDIOBJ(handlePen))
			for _, pt := range [4]image.Point{
				{X: r.Min.X, Y: r.Min.Y},
				{X: r.Max.X, Y: r.Min.Y},
				{X: r.Min.X, Y: r.Max.Y},
				{X: r.Max.X, Y: r.Max.Y},
			} {
				procRectangle.Call(
					uintptr(dc),
					uintptr(pt.X-half), uintptr(pt.Y-half),
					uintptr(pt.X+half), uintptr(pt.Y+half),
				)
			}
			w.SelectObject(dc, oldPen)
			w.SelectObject(dc, oldBrush)
		}
		if handlePen != 0 {
			w.DeleteObject(w.HGDIOBJ(handlePen))
		}
		if whiteBrush != 0 {
			w.DeleteObject(w.HGDIOBJ(whiteBrush))
		}
	}
	sizeText := fmt.Sprintf("%d × %d", r.Dx(), r.Dy())
	bw, bh := measureSnipPill(dc, sizeText, dpi)
	drawSnipPill(dc, sizeText, snipSizeRect(r, bw, bh, dpi, area), dpi)
}

// 在目标 DC 上合成暗化背景、清晰选区、品牌边框和提示胶囊。
func (o *snipOverlay) renderTo(target w.HDC, dpi int32, area image.Rectangle) {
	if o.dimDC != 0 && o.dimOld != 0 {
		w.BitBlt(target, 0, 0, o.width, o.height, o.dimDC, 0, 0, w.SRCCOPY)
	} else {
		w.BitBlt(target, 0, 0, o.width, o.height, o.dc, 0, 0, w.BLACKNESS)
		w.AlphaBlend(target, 0, 0, o.width, o.height, o.dc, 0, 0, o.width, o.height, w.BLENDFUNCTION{SourceConstantAlpha: 150})
	}
	var oldFont w.HGDIOBJ
	if font := o.ensureFont(dpi); font != 0 {
		oldFont = w.SelectObject(target, font)
	}
	defer func() {
		if oldFont != 0 {
			w.SelectObject(target, oldFont)
		}
	}()
	if !o.dragging {
		label := "截图到当前对话 · 拖动框选，Esc 取消"
		if o.fresh {
			label = "截图到新对话 · 拖动框选，Esc 取消"
		}
		tw, th := measureSnipPill(target, label, dpi)
		drawSnipPill(target, label, snipTipRect(o.cursor, tw, th, dpi, area), dpi)
		return
	}
	r := o.bounds()
	if r.Empty() {
		return
	}
	w.BitBlt(target, int32(r.Min.X), int32(r.Min.Y), int32(r.Dx()), int32(r.Dy()), o.dc, int32(r.Min.X), int32(r.Min.Y), w.SRCCOPY)
	drawSnipSelectionChrome(target, r, dpi, area)
}

// 暗化未选区域，选区始终从原始桌面位图通过离屏双缓冲一次性提交到屏幕。
func (o *snipOverlay) paint(h w.HWND) {
	var ps w.PAINTSTRUCT
	dc := w.BeginPaint(h, &ps)
	defer w.EndPaint(h, &ps)
	if o.bufDC != 0 && o.bufOld != 0 {
		if !o.firstFrameReady {
			o.renderFrame(h, o.bufDC)
		}
		o.firstFrameReady = false
		w.BitBlt(dc, 0, 0, o.width, o.height, o.bufDC, 0, 0, w.SRCCOPY)
		return
	}
	o.renderFrame(h, dc)
}

// 按当前鼠标所在显示器的工作区域和缩放比例绘制浮层。
func (o *snipOverlay) renderFrame(h w.HWND, dc w.HDC) {
	var screenPt w.POINT
	if !o.hasCursor {
		w.GetCursorPos(&screenPt)
		clientPt := screenPt
		w.ScreenToClient(h, &clientPt)
		o.cursor = image.Pt(int(clientPt.X), int(clientPt.Y))
		o.hasCursor = true
	} else {
		focusPt := o.cursor
		if o.dragging {
			focusPt = o.end
		}
		screenPt = w.POINT{X: int32(focusPt.X) + o.originX, Y: int32(focusPt.Y) + o.originY}
	}
	dpi := snipDPIForPoint(h, screenPt)
	area := snipMonitorBounds(screenPt, o.originX, o.originY, o.width, o.height)
	o.renderTo(dc, dpi, area)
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
	case w.WM_ERASEBKGND:
		return 1
	case w.WM_PAINT:
		o.paint(h)
	case w.WM_LBUTTONDOWN:
		o.cursor, o.hasCursor = point, true
		o.start, o.end, o.dragging = point, point, true
		w.SetCapture(h)
		w.InvalidateRect(h, nil, false)
	case w.WM_MOUSEMOVE:
		o.cursor, o.hasCursor = point, true
		if o.dragging {
			o.end = point
		}
		w.InvalidateRect(h, nil, false)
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
