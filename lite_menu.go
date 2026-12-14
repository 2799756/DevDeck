package main

import (
	w "github.com/lxn/win"
	"strings"
	"syscall"
	"unsafe"
)

const (
	menuDotNone = iota
	menuDotSolid
	menuDotHollow
	menuDotGlow
)

type menuItem struct {
	label   string
	hint    string
	glyph   string
	dotCol  w.COLORREF
	dotKind int
	checked bool
	danger  bool
	accent  bool
	fn      func()
}

type monitorInfo struct {
	Size    uint32
	Monitor w.RECT
	Work    w.RECT
	Flags   uint32
}

var (
	procMonitorFromPoint = user32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW  = user32.NewProc("GetMonitorInfoW")

	menuWnd        w.HWND
	menuClassReady bool
	menuVisible    bool
	menuItems      []menuItem
	menuRowRects   []w.RECT // 逻辑像素坐标
	menuHoverIdx   = -1
	menuPressIdx   = -1
	menuScroll     int32
	menuMaxScroll  int32
	menuLogicalW   int32
	menuLogicalH   int32
	menuTracking   bool
)

// isMenuDivider 判断菜单项是否为水平分隔线。
func (it menuItem) isDivider() bool { return it.label == "-" }

// ensureMenuWindow 按需注册并创建 Win11 Fluent 风格的独立浮层菜单窗口。
func ensureMenuWindow(owner w.HWND) w.HWND {
	if menuWnd != 0 {
		return menuWnd
	}
	inst := w.GetModuleHandle(nil)
	clsName := u("DevDeck.Menu.04")
	if !menuClassReady {
		cls := w.WNDCLASSEX{
			Style:         0x00020000, // CS_DROPSHADOW
			HInstance:     inst,
			LpszClassName: clsName,
			LpfnWndProc:   syscall.NewCallback(menuProc),
			HCursor:       cursorArrow,
		}
		cls.CbSize = uint32(unsafe.Sizeof(cls))
		w.RegisterClassEx(&cls)
		menuClassReady = true
	}
	const exStyle = 0x00000080 | 0x00000008 // WS_EX_TOOLWINDOW | WS_EX_TOPMOST
	menuWnd = w.CreateWindowEx(exStyle, clsName, u(""), w.WS_POPUP, 0, 0, 1, 1, owner, 0, inst, nil)
	applyMenuDwmStyle()
	return menuWnd
}

// applyMenuDwmStyle 为自定义浮层菜单应用 Win11 原生圆角、阴影与主题描边。
func applyMenuDwmStyle() {
	if menuWnd == 0 {
		return
	}
	round := uint32(2) // DWMWCP_ROUND
	procDwmSetAttr.Call(uintptr(menuWnd), 33, uintptr(unsafe.Pointer(&round)), 4)
	darkVal := uint32(0)
	if darkMode {
		darkVal = 1
	}
	procDwmSetAttr.Call(uintptr(menuWnd), 20, uintptr(unsafe.Pointer(&darkVal)), 4)
	bc := uint32(palette().border)
	procDwmSetAttr.Call(uintptr(menuWnd), 34, uintptr(unsafe.Pointer(&bc)), 4)
}

// closeFluentMenu 立即隐藏浮层菜单并清理交互状态。
func closeFluentMenu() {
	if menuWnd != 0 && menuVisible {
		menuVisible = false
		menuItems = nil
		menuRowRects = nil
		menuHoverIdx = -1
		menuPressIdx = -1
		menuTracking = false
		w.ShowWindow(menuWnd, w.SW_HIDE)
	}
}

// destroyMenuWindow 退出应用时销毁浮层菜单窗口。
func destroyMenuWindow() {
	if menuWnd != 0 {
		w.DestroyWindow(menuWnd)
		menuWnd = 0
		menuVisible = false
	}
}

// menuWorkArea 获取指针所在显示器的可用工作区（兼容多屏与负坐标副屏）。
func menuWorkArea(pt w.POINT) w.RECT {
	packed := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
	mon, _, _ := procMonitorFromPoint.Call(packed, 2) // MONITOR_DEFAULTTONEAREST
	if mon != 0 {
		mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
			return mi.Work
		}
	}
	return w.RECT{Left: 0, Top: 0, Right: w.GetSystemMetrics(0), Bottom: w.GetSystemMetrics(1)}
}

// measureMenuText 使用临时内存 DC 精确测量菜单文案逻辑宽度。
func measureMenuText(s string, f w.HFONT) int32 {
	if s == "" {
		return 0
	}
	hdc := w.CreateCompatibleDC(0)
	if hdc == 0 {
		return approxTextWidth(s)
	}
	defer w.DeleteDC(hdc)
	old := w.SelectObject(hdc, w.HGDIOBJ(f))
	u16 := syscall.StringToUTF16(s)
	var sz struct{ cx, cy int32 }
	procGetTextExtent.Call(uintptr(hdc), uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&sz)))
	w.SelectObject(hdc, old)
	if sz.cx <= 0 {
		return approxTextWidth(s)
	}
	return (sz.cx*96 + scale - 1) / scale
}

// computeMenuLayout 计算浮层菜单精确尺寸与每行逻辑布局。
func computeMenuLayout(items []menuItem) (wLog, hLog, maxScr int32, hasIcon bool, rects []w.RECT) {
	const (
		padY      int32 = 5
		padX      int32 = 5
		rowH      int32 = 32
		divH      int32 = 9
		maxHeight int32 = 400
	)
	hasChecked := false
	for _, it := range items {
		if it.isDivider() {
			continue
		}
		if it.glyph != "" || it.dotKind != menuDotNone {
			hasIcon = true
		}
		if it.checked {
			hasChecked = true
		}
	}

	leftGutter := int32(12)
	if hasIcon {
		leftGutter = 32
	}
	rightPad := int32(14)
	if hasChecked {
		rightPad = 28
	}

	maxW := int32(160)
	y := padY
	rects = make([]w.RECT, len(items))
	for i, it := range items {
		if it.isDivider() {
			rects[i] = w.RECT{Left: padX, Top: y, Right: 0, Bottom: y + divH}
			y += divH
			continue
		}
		lw := measureMenuText(it.label, font)
		hw := int32(0)
		if it.hint != "" {
			hw = measureMenuText(it.hint, smallFont) + 14
		}
		rowW := padX*2 + leftGutter + lw + hw + rightPad
		if rowW > maxW {
			maxW = rowW
		}
		rects[i] = w.RECT{Left: padX, Top: y, Right: 0, Bottom: y + rowH}
		y += rowH
	}
	wLog = min(int32(310), max(int32(156), maxW))
	for i := range rects {
		rects[i].Right = wLog - padX
	}
	contentH := y + padY
	hLog = min(maxHeight, contentH)
	maxScr = max(int32(0), contentH-hLog)
	return wLog, hLog, maxScr, hasIcon, rects
}

// showFluentMenu 在指针位置弹出带抗锯齿圆角、Fluent 图标与键盘导航的现代浮层菜单。
func showFluentMenu(items []menuItem) {
	if len(items) == 0 {
		return
	}
	hideTooltip()
	closeFluentMenu()

	h := ensureMenuWindow(wnd)
	if h == 0 {
		return
	}
	applyMenuDwmStyle()

	wLog, hLog, maxScr, _, rects := computeMenuLayout(items)
	menuItems = items
	menuRowRects = rects
	menuLogicalW = wLog
	menuLogicalH = hLog
	menuScroll = 0
	menuMaxScroll = maxScr
	menuHoverIdx = -1
	menuPressIdx = -1
	menuTracking = false

	var pt w.POINT
	w.GetCursorPos(&pt)
	work := menuWorkArea(pt)
	pw, ph := px(wLog), px(hLog)
	x, y := pt.X+2, pt.Y+2
	if x+pw > work.Right-6 {
		x = pt.X - pw - 2
	}
	if y+ph > work.Bottom-6 {
		y = pt.Y - ph - 2
	}
	if x < work.Left+6 {
		x = work.Left + 6
	}
	if y < work.Top+6 {
		y = work.Top + 6
	}

	menuVisible = true
	w.SetWindowPos(h, w.HWND_TOPMOST, x, y, pw, ph, w.SWP_SHOWWINDOW)
	w.SetForegroundWindow(h)
	w.SetFocus(h)
	w.InvalidateRect(h, nil, false)
}

// hitMenuRow 根据客户区物理像素坐标定位命中的可点击菜单行索引。
func hitMenuRow(pxX, pxY int32) int {
	lx := pxX * 96 / scale
	ly := pxY*96/scale + menuScroll
	for i, r := range menuRowRects {
		if menuItems[i].isDivider() {
			continue
		}
		if lx >= r.Left && lx < r.Right && ly >= r.Top && ly < r.Bottom {
			return i
		}
	}
	return -1
}

// moveMenuHighlight 用上下方向键在可点击菜单项间循环高亮。
func moveMenuHighlight(down bool) {
	if len(menuItems) == 0 {
		return
	}
	n := len(menuItems)
	cur := menuHoverIdx
	for step := 0; step < n; step++ {
		if cur < 0 {
			if down {
				cur = 0
			} else {
				cur = n - 1
			}
		} else if down {
			cur = (cur + 1) % n
		} else {
			cur = (cur - 1 + n) % n
		}
		if !menuItems[cur].isDivider() {
			menuHoverIdx = cur
			r := menuRowRects[cur]
			if r.Top < menuScroll+5 {
				menuScroll = max(int32(0), r.Top-5)
			} else if r.Bottom > menuScroll+menuLogicalH-5 {
				menuScroll = min(menuMaxScroll, r.Bottom-menuLogicalH+5)
			}
			w.InvalidateRect(menuWnd, nil, false)
			return
		}
	}
}

// triggerMenuItem 关闭浮层菜单并执行选中菜单项回调。
func triggerMenuItem(idx int) {
	if idx < 0 || idx >= len(menuItems) || menuItems[idx].isDivider() {
		return
	}
	fn := menuItems[idx].fn
	closeFluentMenu()
	if wnd != 0 && w.IsWindowVisible(wnd) {
		w.SetForegroundWindow(wnd)
	}
	if fn != nil {
		fn()
	}
}

// paintFluentMenu 使用双缓冲 GDI+ 绘制现代 Fluent 浮层菜单。
func paintFluentMenu(h w.HWND) {
	var ps w.PAINTSTRUCT
	out := w.BeginPaint(h, &ps)
	defer w.EndPaint(h, &ps)
	var rc w.RECT
	w.GetClientRect(h, &rc)
	if rc.Right == 0 || rc.Bottom == 0 {
		return
	}

	memDC := w.CreateCompatibleDC(out)
	bmp := w.CreateCompatibleBitmap(out, rc.Right, rc.Bottom)
	oldBmp := w.SelectObject(memDC, w.HGDIOBJ(bmp))
	w.SetBkMode(memDC, w.TRANSPARENT)

	prevDC := dc
	prevG := gdipGraphics
	dc = memDC
	beginGdiplusPaint(memDC)

	p := palette()
	surfaceBg := p.bgSurface
	if darkMode {
		surfaceBg = p.bgChrome
	}
	fillRect(0, 0, menuLogicalW, menuLogicalH, surfaceBg)

	hasIcon := false
	for _, it := range menuItems {
		if !it.isDivider() && (it.glyph != "" || it.dotKind != menuDotNone) {
			hasIcon = true
			break
		}
	}

	for i, it := range menuItems {
		r := menuRowRects[i]
		ry := r.Top - menuScroll
		rh := r.Bottom - r.Top
		if ry+rh < 0 || ry > menuLogicalH {
			continue
		}
		if it.isDivider() {
			fillRect(10, ry+rh/2, menuLogicalW-20, 1, p.borderSubtle)
			continue
		}

		hov := i == menuHoverIdx
		pressed := i == menuPressIdx && hov
		rowW := r.Right - r.Left
		if hov {
			bg := p.bgHover
			bd := noColor
			if it.danger {
				bg = p.roseSoft
				bd = p.roseBorder
				if pressed {
					bg = p.roseHover
				}
			} else if pressed {
				bg = p.bgActive
			}
			roundBox(r.Left, ry, rowW, rh, 6, bg, bd)
		}

		dy := int32(0)
		if pressed {
			dy = 1
		}

		textCol := p.textPrimary
		iconCol := p.textSecondary
		if it.danger {
			textCol = p.roseFg
			iconCol = p.roseFg
		} else if it.accent {
			iconCol = p.emeraldFg
		} else if hov {
			iconCol = p.textPrimary
		}

		tx := r.Left + 11
		if hasIcon {
			if it.dotKind != menuDotNone {
				hollow := it.dotKind == menuDotHollow
				glow := it.dotKind == menuDotGlow
				drawStatusDot(r.Left+12, ry+(rh-6)/2+dy, 6, it.dotCol, hollow, glow)
			} else if it.glyph != "" {
				if fluentIconsOK && iconFont != 0 {
					drawFluentGlyph(r.Left+5, ry+dy, 22, rh, it.glyph, iconCol, iconFont)
				} else {
					drawText(r.Left+5, ry+dy, 22, rh, "•", iconCol, font, w.DT_CENTER)
				}
			}
			tx = r.Left + 30
		}

		rightLimit := r.Right - 10
		if it.checked {
			if fluentIconsOK && iconFontSm != 0 {
				drawFluentGlyph(rightLimit-14, ry+dy, 16, rh, "\uE73E", p.accent, iconFontSm)
			} else {
				drawText(rightLimit-14, ry+dy, 14, rh, "✓", p.accent, fontMed, w.DT_CENTER)
			}
			rightLimit -= 18
		}
		if it.hint != "" {
			hw := measureText(it.hint, smallFont) + 4
			rightLimit -= hw
			drawText(rightLimit, ry+dy, hw, rh, it.hint, p.textMuted, smallFont, w.DT_RIGHT)
			rightLimit -= 6
		}

		tf := font
		if it.checked {
			tf = fontMed
		}
		drawText(tx, ry+dy, max(int32(30), rightLimit-tx), rh, it.label, textCol, tf, w.DT_LEFT)
	}

	if menuMaxScroll > 0 {
		barH := max(int32(24), menuLogicalH*menuLogicalH/(menuLogicalH+menuMaxScroll))
		barY := 4 + (menuLogicalH-8-barH)*menuScroll/menuMaxScroll
		roundBox(menuLogicalW-5, barY, 3, barH, 2, p.border, noColor)
	}

	endGdiplusPaint()
	dc = prevDC
	gdipGraphics = prevG

	w.BitBlt(out, 0, 0, rc.Right, rc.Bottom, memDC, 0, 0, w.SRCCOPY)
	w.SelectObject(memDC, oldBmp)
	w.DeleteObject(w.HGDIOBJ(bmp))
	w.DeleteDC(memDC)
}

// menuProc 处理浮层菜单的悬停、点击、滚轮、方向键与失焦自动关闭消息。
func menuProc(h w.HWND, m uint32, a, b uintptr) uintptr {
	switch m {
	case w.WM_ERASEBKGND:
		return 1
	case w.WM_PAINT:
		paintFluentMenu(h)
		return 0
	case w.WM_SETCURSOR:
		if uint16(b) == 1 {
			var p w.POINT
			w.GetCursorPos(&p)
			w.ScreenToClient(h, &p)
			if hitMenuRow(p.X, p.Y) >= 0 {
				w.SetCursor(cursorHand)
			} else {
				w.SetCursor(cursorArrow)
			}
			return 1
		}
	case w.WM_MOUSEMOVE:
		if !menuTracking {
			tme := trackMouseEvent{Size: uint32(unsafe.Sizeof(trackMouseEvent{})), Flags: 2, HwndTrack: uintptr(h)}
			procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			menuTracking = true
		}
		x, y := int32(int16(b)), int32(int16(b>>16))
		if next := hitMenuRow(x, y); next != menuHoverIdx {
			menuHoverIdx = next
			w.InvalidateRect(h, nil, false)
		}
		return 0
	case 0x02A3: // WM_MOUSELEAVE
		menuTracking = false
		if menuHoverIdx != -1 || menuPressIdx != -1 {
			menuHoverIdx = -1
			menuPressIdx = -1
			w.InvalidateRect(h, nil, false)
		}
		return 0
	case w.WM_LBUTTONDOWN:
		x, y := int32(int16(b)), int32(int16(b>>16))
		menuPressIdx = hitMenuRow(x, y)
		w.InvalidateRect(h, nil, false)
		return 0
	case w.WM_LBUTTONUP:
		x, y := int32(int16(b)), int32(int16(b>>16))
		idx := hitMenuRow(x, y)
		menuPressIdx = -1
		if idx >= 0 {
			triggerMenuItem(idx)
		}
		return 0
	case w.WM_MOUSEWHEEL:
		if menuMaxScroll > 0 {
			delta := int32(int16(a >> 16))
			menuScroll = max(int32(0), min(menuMaxScroll, menuScroll-delta/120*32))
			w.InvalidateRect(h, nil, false)
		}
		return 0
	case w.WM_KEYDOWN:
		switch a {
		case 27: // Esc
			closeFluentMenu()
			if wnd != 0 {
				w.SetForegroundWindow(wnd)
			}
			return 0
		case 38: // Up
			moveMenuHighlight(false)
			return 0
		case 40: // Down
			moveMenuHighlight(true)
			return 0
		case 13: // Enter
			if menuHoverIdx >= 0 {
				triggerMenuItem(menuHoverIdx)
			}
			return 0
		}
	case 0x0006: // WM_ACTIVATE
		if a&0xFFFF == 0 {
			closeFluentMenu()
		}
		return 0
	case 0x001F: // WM_CANCELMODE
		closeFluentMenu()
		return 0
	}
	return w.DefWindowProc(h, m, a, b)
}

// showPopupMenu 兼容简单字符串菜单项，自动适配 Fluent 勾选状态与图标样式。
func showPopupMenu(items []struct {
	label string
	fn    func()
}) {
	if len(items) == 0 {
		return
	}
	out := make([]menuItem, 0, len(items))
	for _, it := range items {
		if it.label == "-" {
			out = append(out, menuItem{label: "-"})
			continue
		}
		lbl := it.label
		checked := false
		if strings.HasSuffix(lbl, "✓") {
			checked = true
			lbl = strings.TrimSpace(strings.TrimSuffix(lbl, "✓"))
		}
		glyph := ""
		switch {
		case strings.Contains(lbl, "资源管理器"):
			glyph = "\uE8B7"
		case strings.Contains(lbl, "自动"):
			glyph = "\uE713"
		default:
			glyph = "\uE943"
		}
		out = append(out, menuItem{label: lbl, glyph: glyph, checked: checked, fn: it.fn})
	}
	showFluentMenu(out)
}
