package main

import (
	"fmt"
	w "github.com/lxn/win"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

type hit struct {
	w.RECT
	key string
	tip string
	fn  func()
}

type navEntry struct {
	project Project
	task    Task
	top     int32
	bottom  int32
}

type themeColors struct {
	bgBase        w.COLORREF
	bgChrome      w.COLORREF
	bgSurface     w.COLORREF
	bgElevated    w.COLORREF
	bgHover       w.COLORREF
	bgActive      w.COLORREF
	inputBg       w.COLORREF
	termBg        w.COLORREF
	termFg        w.COLORREF
	tipBg         w.COLORREF
	tipFg         w.COLORREF
	border        w.COLORREF
	borderSubtle  w.COLORREF
	textPrimary   w.COLORREF
	textSecondary w.COLORREF
	textMuted     w.COLORREF
	primaryBg     w.COLORREF
	primaryHover  w.COLORREF
	primaryFg     w.COLORREF
	accent        w.COLORREF
	accentSoft    w.COLORREF
	accentBorder  w.COLORREF
	accentFg      w.COLORREF
	emerald       w.COLORREF
	emeraldSoft   w.COLORREF
	emeraldHover  w.COLORREF
	emeraldBorder w.COLORREF
	emeraldFg     w.COLORREF
	rose          w.COLORREF
	roseSoft      w.COLORREF
	roseHover     w.COLORREF
	roseBorder    w.COLORREF
	roseFg        w.COLORREF
	skySoft       w.COLORREF
	skyHover      w.COLORREF
	skyBorder     w.COLORREF
	skyFg         w.COLORREF
	closeHover    w.COLORREF
}

const noColor w.COLORREF = 0xffffffff

const (
	btnGhost = iota
	btnPrimary
	btnSubtle
	btnSuccess
	btnEmerald
	btnDanger
	btnSky
	btnAccent
)

const (
	icoPlus = iota
	icoPin
	icoPlay
	icoStop
	icoRestart
	icoBuild
	icoLog
	icoFolder
	icoSettings
	icoBack
	icoCopy
	icoCheck
	icoTrash
	icoAlert
	icoSplit
	icoSplitDir
	icoPause
	icoSearch
)

var (
	targets        []hit
	rightTargets   []hit
	navItems       []navEntry
	selectedTaskID string
	onlyRunning    bool
	expandedMulti  = map[string]bool{}
	maxScroll      int
	dc             w.HDC
	width, height  int32
	searchRect     w.RECT
	clipActive     bool
	clipTopPx      int32
	clipBottomPx   int32
	tipWnd         w.HWND
	tipClassReady  bool
	tipText        string
	tipVisible     bool
	tipLastRect    w.RECT
	tipLastDark    bool
)

var lightPalette = themeColors{
	bgBase:        rgb(245, 246, 248),
	bgChrome:      rgb(249, 250, 251),
	bgSurface:     rgb(255, 255, 255),
	bgElevated:    rgb(238, 241, 245),
	bgHover:       rgb(241, 244, 249),
	bgActive:      rgb(229, 234, 241),
	inputBg:       rgb(255, 255, 255),
	termBg:        rgb(17, 19, 23),
	termFg:        rgb(218, 224, 234),
	tipBg:         rgb(24, 24, 27),
	tipFg:         rgb(248, 250, 252),
	border:        rgb(226, 230, 237),
	borderSubtle:  rgb(238, 241, 246),
	textPrimary:   rgb(17, 24, 39),
	textSecondary: rgb(75, 85, 99),
	textMuted:     rgb(131, 140, 154),
	primaryBg:     rgb(24, 24, 27),
	primaryHover:  rgb(46, 46, 52),
	primaryFg:     rgb(255, 255, 255),
	accent:        rgb(37, 99, 235),
	accentSoft:    rgb(235, 243, 255),
	accentBorder:  rgb(191, 219, 254),
	accentFg:      rgb(29, 78, 216),
	emerald:       rgb(22, 163, 74),
	emeraldSoft:   rgb(232, 248, 238),
	emeraldHover:  rgb(212, 242, 223),
	emeraldBorder: rgb(167, 231, 191),
	emeraldFg:     rgb(21, 128, 61),
	rose:          rgb(220, 38, 38),
	roseSoft:      rgb(254, 238, 238),
	roseHover:     rgb(252, 221, 221),
	roseBorder:    rgb(252, 197, 197),
	roseFg:        rgb(185, 28, 28),
	skySoft:       rgb(232, 245, 254),
	skyHover:      rgb(211, 236, 253),
	skyBorder:     rgb(180, 222, 250),
	skyFg:         rgb(3, 105, 161),
	closeHover:    rgb(232, 17, 35),
}

var darkPalette = themeColors{
	bgBase:        rgb(18, 20, 24),
	bgChrome:      rgb(22, 24, 29),
	bgSurface:     rgb(26, 29, 35),
	bgElevated:    rgb(35, 39, 47),
	bgHover:       rgb(34, 38, 46),
	bgActive:      rgb(44, 49, 59),
	inputBg:       rgb(19, 21, 26),
	termBg:        rgb(13, 15, 19),
	termFg:        rgb(218, 224, 234),
	tipBg:         rgb(40, 44, 52),
	tipFg:         rgb(244, 246, 250),
	border:        rgb(43, 48, 58),
	borderSubtle:  rgb(34, 38, 46),
	textPrimary:   rgb(241, 245, 249),
	textSecondary: rgb(161, 168, 180),
	textMuted:     rgb(112, 121, 136),
	primaryBg:     rgb(241, 245, 249),
	primaryHover:  rgb(255, 255, 255),
	primaryFg:     rgb(17, 18, 20),
	accent:        rgb(96, 165, 250),
	accentSoft:    rgb(26, 42, 68),
	accentBorder:  rgb(47, 79, 128),
	accentFg:      rgb(147, 197, 253),
	emerald:       rgb(34, 197, 94),
	emeraldSoft:   rgb(21, 46, 33),
	emeraldHover:  rgb(28, 62, 44),
	emeraldBorder: rgb(38, 88, 60),
	emeraldFg:     rgb(74, 222, 128),
	rose:          rgb(239, 68, 68),
	roseSoft:      rgb(56, 24, 30),
	roseHover:     rgb(74, 30, 38),
	roseBorder:    rgb(104, 42, 52),
	roseFg:        rgb(248, 113, 113),
	skySoft:       rgb(20, 44, 62),
	skyHover:      rgb(27, 58, 82),
	skyBorder:     rgb(39, 82, 116),
	skyFg:         rgb(125, 211, 252),
	closeHover:    rgb(232, 17, 35),
}

// palette 返回当前主题色板。
func palette() themeColors {
	if darkMode {
		return darkPalette
	}
	return lightPalette
}

// fillRect 绘制纯色直角矩形。
func fillRect(x, y, l, h int32, c w.COLORREF) {
	if l <= 0 || h <= 0 {
		return
	}
	v, _, _ := procCreateSolidBrush.Call(uintptr(c))
	b := w.HBRUSH(v)
	r := w.RECT{Left: px(x), Top: px(y), Right: px(x + l), Bottom: px(y + h)}
	procFillRect.Call(uintptr(dc), uintptr(unsafe.Pointer(&r)), uintptr(b))
	w.DeleteObject(w.HGDIOBJ(b))
}

// roundBox 绘制抗锯齿圆角矩形（优先 GDI+ 贝塞尔平滑路径，不可用时回退 GDI）。
func roundBox(x, y, l, h, rad int32, fill, border w.COLORREF) {
	if l <= 0 || h <= 0 {
		return
	}
	if gdipRoundBox(x, y, l, h, rad, fill, border) {
		return
	}
	var oldBrush, oldPen w.HGDIOBJ
	var b w.HBRUSH
	var pen w.HPEN
	if fill != noColor {
		v, _, _ := procCreateSolidBrush.Call(uintptr(fill))
		b = w.HBRUSH(v)
		oldBrush = w.SelectObject(dc, w.HGDIOBJ(b))
	} else {
		oldBrush = w.SelectObject(dc, w.GetStockObject(w.NULL_BRUSH))
	}
	if border != noColor {
		pv, _, _ := procCreatePen.Call(0, uintptr(max(int32(1), px(1))), uintptr(border))
		pen = w.HPEN(pv)
		oldPen = w.SelectObject(dc, w.HGDIOBJ(pen))
	} else {
		oldPen = w.SelectObject(dc, w.GetStockObject(w.NULL_PEN))
	}
	right, bottom := px(x+l), px(y+h)
	if border == noColor {
		right++
		bottom++
	}
	w.RoundRect(dc, px(x), px(y), right, bottom, px(rad), px(rad))
	w.SelectObject(dc, oldBrush)
	w.SelectObject(dc, oldPen)
	if b != 0 {
		w.DeleteObject(w.HGDIOBJ(b))
	}
	if pen != 0 {
		w.DeleteObject(w.HGDIOBJ(pen))
	}
}

// drawLine 绘制精确像素直线。
func drawLine(x1, y1, x2, y2 int32, c w.COLORREF, thick int32) {
	pv, _, _ := procCreatePen.Call(0, uintptr(max(int32(1), px(thick))), uintptr(c))
	pen := w.HPEN(pv)
	old := w.SelectObject(dc, w.HGDIOBJ(pen))
	w.MoveToEx(dc, int(px(x1)), int(px(y1)), nil)
	w.LineTo(dc, px(x2), px(y2))
	w.SelectObject(dc, old)
	w.DeleteObject(w.HGDIOBJ(pen))
}

// drawStatusDot 绘制平滑抗锯齿状态圆点，支持为运行中/异常态叠加柔和光晕。
func drawStatusDot(x, y, d int32, c w.COLORREF, hollow, glow bool) {
	if gdipDot(x, y, d, c, hollow, glow) {
		return
	}
	drawDotGDI(x, y, d, c, hollow)
}

// drawDot 绘制实心或空心抗锯齿圆点。
func drawDot(x, y, d int32, c w.COLORREF, hollow bool) {
	if gdipDot(x, y, d, c, hollow, false) {
		return
	}
	drawDotGDI(x, y, d, c, hollow)
}

// drawDotGDI 是 GDI+ 不可用时的纯 GDI 圆点回退实现。
func drawDotGDI(x, y, d int32, c w.COLORREF, hollow bool) {
	var oldBrush, oldPen w.HGDIOBJ
	var b w.HBRUSH
	var pen w.HPEN
	if hollow {
		oldBrush = w.SelectObject(dc, w.GetStockObject(w.NULL_BRUSH))
		pv, _, _ := procCreatePen.Call(0, uintptr(max(int32(1), px(1))), uintptr(c))
		pen = w.HPEN(pv)
		oldPen = w.SelectObject(dc, w.HGDIOBJ(pen))
	} else {
		v, _, _ := procCreateSolidBrush.Call(uintptr(c))
		b = w.HBRUSH(v)
		oldBrush = w.SelectObject(dc, w.HGDIOBJ(b))
		oldPen = w.SelectObject(dc, w.GetStockObject(w.NULL_PEN))
	}
	procEllipse.Call(uintptr(dc), uintptr(px(x)), uintptr(px(y)), uintptr(px(x+d)+1), uintptr(px(y+d)+1))
	w.SelectObject(dc, oldBrush)
	w.SelectObject(dc, oldPen)
	if b != 0 {
		w.DeleteObject(w.HGDIOBJ(b))
	}
	if pen != 0 {
		w.DeleteObject(w.HGDIOBJ(pen))
	}
}

// drawTriangle 绘制填充三角形（用于清晰的播放图标）。
func drawTriangle(pts [3]w.POINT, c w.COLORREF) {
	v, _, _ := procCreateSolidBrush.Call(uintptr(c))
	b := w.HBRUSH(v)
	oldB := w.SelectObject(dc, w.HGDIOBJ(b))
	oldP := w.SelectObject(dc, w.GetStockObject(w.NULL_PEN))
	scaled := [3]w.POINT{
		{X: px(pts[0].X), Y: px(pts[0].Y)},
		{X: px(pts[1].X), Y: px(pts[1].Y)},
		{X: px(pts[2].X), Y: px(pts[2].Y)},
	}
	procPolygon.Call(uintptr(dc), uintptr(unsafe.Pointer(&scaled[0])), 3)
	w.SelectObject(dc, oldB)
	w.SelectObject(dc, oldP)
	w.DeleteObject(w.HGDIOBJ(b))
}

// drawText 在指定区域内绘制单行省略文本。
func drawText(x, y, l, h int32, s string, c w.COLORREF, f w.HFONT, align uint32) {
	if l <= 0 || h <= 0 || s == "" {
		return
	}
	w.SelectObject(dc, w.HGDIOBJ(f))
	w.SetTextColor(dc, c)
	r := w.RECT{Left: px(x), Top: px(y), Right: px(x + l), Bottom: px(y + h)}
	w.DrawTextEx(dc, u(s), -1, &r, w.DT_SINGLELINE|w.DT_VCENTER|w.DT_END_ELLIPSIS|w.DT_NOPREFIX|align, nil)
}

// addHitTip 注册带悬浮提示文案的左键热区。
func addHitTip(key, tip string, x, y, l, h int32, fn func()) {
	r := w.RECT{Left: px(x), Top: px(y), Right: px(x + l), Bottom: px(y + h)}
	if clipActive {
		if r.Top < clipTopPx {
			r.Top = clipTopPx
		}
		if r.Bottom > clipBottomPx {
			r.Bottom = clipBottomPx
		}
		if r.Bottom <= r.Top {
			return
		}
	}
	targets = append(targets, hit{RECT: r, key: key, tip: tip, fn: fn})
}

// addHit 注册无提示的左键点击热区。
func addHit(key string, x, y, l, h int32, fn func()) {
	addHitTip(key, "", x, y, l, h, fn)
}

// addRightHit 注册右键菜单热区，自动受列表裁切区约束。
func addRightHit(key string, x, y, l, h int32, fn func()) {
	r := w.RECT{Left: px(x), Top: px(y), Right: px(x + l), Bottom: px(y + h)}
	if clipActive {
		if r.Top < clipTopPx {
			r.Top = clipTopPx
		}
		if r.Bottom > clipBottomPx {
			r.Bottom = clipBottomPx
		}
		if r.Bottom <= r.Top {
			return
		}
	}
	rightTargets = append(rightTargets, hit{RECT: r, key: key, fn: fn})
}

// showBuildMenu 弹出 Fluent 风格的构建与脚本快捷执行菜单（主构建置顶，可选脚本分组收纳）。
func showBuildMenu(proj Project, builds, extra []Task) {
	var items []menuItem
	var lastRunTask *Task
	appendGroup := func(list []Task) {
		for i := range list {
			t := list[i]
			info := state[t.ID]
			on := info.PID > 0
			item := menuItem{
				label:  t.Name,
				glyph:  "\uE768",
				accent: true,
				fn: func() {
					if on {
						action(func() error { return deck.Stop(t.ID) })
					} else {
						action(func() error { return deck.Run(proj.ID, t.ID) })
					}
				},
			}
			if on {
				item.label = "停止 " + t.Name
				item.hint = formatDur(info.Seconds)
				item.glyph = "\uE71A"
				item.danger = true
				item.accent = false
				lastRunTask = &t
			} else if info.Status == "failed" {
				item.label = "重试 " + t.Name
				item.hint = "异常"
				item.glyph = "\uE72C"
				item.danger = true
				item.accent = false
				lastRunTask = &t
			} else if info.Seconds > 0 {
				item.hint = formatDur(info.Seconds)
				if lastRunTask == nil {
					lastRunTask = &t
				}
			}
			items = append(items, item)
		}
	}
	appendGroup(builds)
	if len(builds) > 0 && len(extra) > 0 {
		items = append(items, menuItem{label: "-"})
	}
	appendGroup(extra)
	if lastRunTask != nil {
		t := *lastRunTask
		items = append(items,
			menuItem{label: "-"},
			menuItem{
				label: "查看「" + t.Name + "」日志",
				glyph: "\uE756",
				fn:    func() { logs(proj, t) },
			},
		)
	}
	showFluentMenu(items)
}

// showProjectContextMenu 右键项目行弹出 Fluent 风格精简操作菜单：复制路径、新建命令与移除项目。
func showProjectContextMenu(proj Project) {
	items := []menuItem{
		{label: "Agent 工作台", glyph: "\uE8A5", fn: func() { openWorkbench(proj.ID) }},
		{label: "-"},
		{
			label: "复制项目路径",
			glyph: "\uE8C8",
			fn: func() {
				if copyText(proj.Dir) {
					flashNotice("已复制路径：" + proj.Dir)
				}
			},
		},
		{
			label: "新建命令",
			glyph: "\uE710",
			fn:    func() { quickAddTask(proj) },
		},
		{label: "-"},
		{
			label:  "移除项目",
			glyph:  "\uE74D",
			danger: true,
			fn: func() {
				if w.MessageBox(wnd, u("仅移除 DevDeck 配置并保留本地源代码，确认移除「"+proj.Name+"」？"), u("移除项目"), w.MB_YESNO) == w.IDYES {
					if e := deck.RemoveProject(proj.ID); e != nil {
						warn(e)
						return
					}
					flashNotice("已移除项目：" + proj.Name)
					draw()
				}
			},
		},
	}
	showFluentMenu(items)
}

// pillBtn 绘制带悬停、按压与精细描边的圆角胶囊按钮。
func pillBtn(key string, x, y, l, h int32, text string, style int, fn func()) {
	p := palette()
	hov := hoverKey == key
	pressed := pressedKey == key && hov
	bg := noColor
	bd := noColor
	fg := p.textSecondary
	f := font
	rad := int32(6)
	switch style {
	case btnGhost:
		if pressed {
			bg = p.bgActive
			bd = p.border
			fg = p.textPrimary
		} else if hov {
			bg = p.bgHover
			bd = p.borderSubtle
			fg = p.textPrimary
		}
	case btnPrimary:
		bg = p.primaryBg
		if hov {
			bg = p.primaryHover
		}
		fg = p.primaryFg
		f = fontMed
	case btnSubtle:
		bg = p.bgSurface
		if darkMode {
			bg = p.bgElevated
		}
		bd = p.border
		if pressed {
			bg = p.bgActive
		} else if hov {
			bg = p.bgHover
		}
		fg = p.textPrimary
	case btnSuccess:
		if hov {
			bg = p.emeraldSoft
			bd = p.emeraldBorder
			fg = p.emeraldFg
		} else {
			bg = p.bgSurface
			if darkMode {
				bg = p.bgElevated
			}
			bd = p.border
			fg = p.textPrimary
		}
		f = fontMed
	case btnEmerald:
		bg = p.emeraldSoft
		bd = p.emeraldBorder
		if hov {
			bg = p.emeraldHover
		}
		fg = p.emeraldFg
		f = fontMed
	case btnDanger:
		bg = p.roseSoft
		bd = p.roseBorder
		if hov {
			bg = p.roseHover
		}
		fg = p.roseFg
		f = fontMed
	case btnSky:
		bg = p.skySoft
		bd = p.skyBorder
		if hov {
			bg = p.skyHover
		}
		fg = p.skyFg
		f = monoFont
		rad = h / 2
	case btnAccent:
		bg = p.accentSoft
		bd = p.accentBorder
		fg = p.accentFg
		f = fontMed
	}
	if bg != noColor || bd != noColor {
		roundBox(x, y, l, h, rad, bg, bd)
	}
	dy := int32(0)
	if pressed {
		dy = 1
	}
	drawText(x+3, y+dy, l-6, h, text, fg, f, w.DT_CENTER)
	addHit(key, x, y, l, h, fn)
}

// fluentGlyphForIcon 返回对应图标的 Windows 11 Segoe Fluent 矢量字形码位。
func fluentGlyphForIcon(kind int) string {
	switch kind {
	case icoPlus:
		return "\uE710"
	case icoPin:
		if pinned {
			return "\uE840"
		}
		return "\uE718"
	case icoPlay:
		return "\uE768"
	case icoStop:
		return "\uE71A"
	case icoRestart:
		return "\uE72C"
	case icoBuild:
		return "\uE7B8"
	case icoLog:
		return "\uE756"
	case icoFolder:
		return "\uE8B7"
	case icoSettings:
		return "\uE713"
	case icoBack:
		return "\uE72B"
	case icoCopy:
		return "\uE8C8"
	case icoCheck:
		return "\uE73E"
	case icoTrash:
		return "\uE74D"
	case icoAlert:
		return "\uE7BA"
	case icoPause:
		return "\uE769"
	case icoSearch:
		return "\uE721"
	}
	return ""
}

// drawIconGlyph 在给定中心点绘制正交优先的清晰矢量图标。
func drawIconGlyph(cx, cy int32, kind int, fg, bg w.COLORREF) {
	switch kind {
	case icoPlus:
		drawLine(cx-5, cy, cx+6, cy, fg, 1)
		drawLine(cx, cy-5, cx, cy+6, fg, 1)
	case icoPin:
		// 简洁垂直图钉
		drawLine(cx-3, cy-5, cx+4, cy-5, fg, 1)
		roundBox(cx-2, cy-5, 5, 5, 0, noColor, fg)
		drawLine(cx-4, cy+1, cx+5, cy+1, fg, 1)
		drawLine(cx, cy+1, cx, cy+6, fg, 1)
	case icoPlay:
		drawTriangle([3]w.POINT{
			{X: cx - 3, Y: cy - 5},
			{X: cx + 5, Y: cy},
			{X: cx - 3, Y: cy + 5},
		}, fg)
	case icoStop:
		roundBox(cx-4, cy-4, 8, 8, 2, fg, noColor)
	case icoRestart:
		drawDot(cx-5, cy-5, 10, fg, true)
		// 顶部右缺口 + 箭头
		fillRect(cx+1, cy-6, 5, 5, bg)
		drawLine(cx+1, cy-5, cx+5, cy-5, fg, 1)
		drawLine(cx+4, cy-6, cx+4, cy-2, fg, 1)
	case icoBuild:
		// 清晰的打包/构建盒图标（全正交线段，无锯齿）
		roundBox(cx-6, cy-5, 12, 3, 1, noColor, fg)
		roundBox(cx-5, cy-2, 10, 7, 1, noColor, fg)
		drawLine(cx-2, cy+1, cx+3, cy+1, fg, 1)
	case icoLog:
		// >_ 终端日志图标
		drawLine(cx-5, cy-3, cx-2, cy, fg, 1)
		drawLine(cx-2, cy, cx-5, cy+3, fg, 1)
		drawLine(cx, cy+3, cx+6, cy+3, fg, 1)
	case icoFolder:
		// 清晰轮廓文件夹
		roundBox(cx-6, cy-5, 5, 3, 1, noColor, fg)
		roundBox(cx-6, cy-3, 12, 8, 1, bg, fg)
		drawLine(cx-5, cy-3, cx-2, cy-3, bg, 1)
	case icoSettings:
		// 简洁双滑块设置图标
		drawLine(cx-6, cy-3, cx+6, cy-3, fg, 1)
		drawDot(cx-3, cy-5, 4, bg, false)
		drawDot(cx-3, cy-5, 4, fg, true)
		drawLine(cx-6, cy+3, cx+6, cy+3, fg, 1)
		drawDot(cx+1, cy+1, 4, bg, false)
		drawDot(cx+1, cy+1, 4, fg, true)
	case icoBack:
		// 简洁左返回箭头
		drawLine(cx+2, cy-4, cx-3, cy, fg, 1)
		drawLine(cx-3, cy, cx+2, cy+4, fg, 1)
	case icoCopy:
		// 清晰双页叠放复制图标（全正交）
		roundBox(cx-5, cy-5, 7, 8, 1, noColor, fg)
		roundBox(cx-2, cy-2, 7, 8, 1, bg, fg)
	case icoCheck:
		// 复制成功对勾
		drawLine(cx-5, cy, cx-1, cy+4, fg, 1)
		drawLine(cx-1, cy+4, cx+5, cy-4, fg, 1)
	case icoTrash:
		// 极简垃圾桶清空图标（全正交）
		drawLine(cx-2, cy-5, cx+3, cy-5, fg, 1)
		drawLine(cx-5, cy-3, cx+6, cy-3, fg, 1)
		roundBox(cx-4, cy-3, 8, 9, 1, noColor, fg)
		drawLine(cx-1, cy-1, cx-1, cy+4, fg, 1)
		drawLine(cx+2, cy-1, cx+2, cy+4, fg, 1)
	case icoAlert:
		// 圆形感叹号异常筛选图标
		drawDot(cx-6, cy-6, 12, fg, true)
		drawLine(cx, cy-3, cx, cy+1, fg, 1)
		drawLine(cx, cy+3, cx, cy+4, fg, 1)
	case icoSplit:
		// 抗锯齿圆角分栏图标（上下/左右随当前方向同步）
		roundBox(cx-6, cy-5, 13, 11, 2, noColor, fg)
		if logSplitHoriz {
			fillRect(cx, cy-4, 1, 9, fg)
		} else {
			fillRect(cx-5, cy, 11, 1, fg)
		}
	case icoSplitDir:
		// 切换分栏方向图标（展示目标方向）
		roundBox(cx-6, cy-5, 13, 11, 2, noColor, fg)
		if logSplitHoriz {
			fillRect(cx-5, cy, 11, 1, fg)
		} else {
			fillRect(cx, cy-4, 1, 9, fg)
		}
	case icoPause:
		// 暂停自动滚动双竖线图标
		fillRect(cx-3, cy-4, 2, 8, fg)
		fillRect(cx+1, cy-4, 2, 8, fg)
	case icoSearch:
		// 放大镜筛选图标
		drawSearchGlyph(cx-5, cy-5, fg)
	}
}

// iconBtn 绘制带精致描边、按压反馈、Fluent 矢量图标与悬浮提示的图标按钮。
func iconBtn(key string, x, y, sz int32, kind, style int, tip string, surfaceBg w.COLORREF, fn func()) {
	p := palette()
	hov := hoverKey == key
	pressed := pressedKey == key && hov
	bg := noColor
	bd := noColor
	fg := p.textSecondary
	switch style {
	case btnGhost:
		fg = p.textMuted
		if pressed {
			bg = p.bgActive
			bd = p.border
			fg = p.textPrimary
		} else if hov {
			bg = p.bgHover
			bd = p.borderSubtle
			fg = p.textPrimary
		}
	case btnSubtle:
		bg = p.bgSurface
		if darkMode {
			bg = p.bgElevated
		}
		bd = p.border
		fg = p.textSecondary
		if pressed {
			bg = p.bgActive
			fg = p.textPrimary
		} else if hov {
			bg = p.bgHover
			fg = p.textPrimary
		}
	case btnSuccess:
		if hov {
			bg = p.emeraldSoft
			bd = p.emeraldBorder
			fg = p.emeraldFg
			if pressed {
				bg = p.emeraldHover
			}
		} else {
			bg = p.bgSurface
			if darkMode {
				bg = p.bgElevated
			}
			bd = p.border
			fg = p.textPrimary
		}
	case btnEmerald:
		bg = p.emeraldSoft
		bd = p.emeraldBorder
		fg = p.emeraldFg
		if hov {
			bg = p.emeraldHover
		}
	case btnDanger:
		bg = p.roseSoft
		bd = p.roseBorder
		fg = p.roseFg
		if hov {
			bg = p.roseHover
		}
	case btnAccent:
		bg = p.accentSoft
		bd = p.accentBorder
		fg = p.accentFg
	}
	paintBg := surfaceBg
	if bg != noColor || bd != noColor {
		roundBox(x, y, sz, sz, 6, bg, bd)
		if bg != noColor {
			paintBg = bg
		}
	}
	dy := int32(0)
	if pressed {
		dy = 1
	}
	if fluentIconsOK {
		if g := fluentGlyphForIcon(kind); g != "" {
			f := iconFont
			if sz < 25 {
				f = iconFontSm
			}
			drawFluentGlyph(x, y+dy, sz, sz, g, fg, f)
			addHitTip(key, tip, x, y, sz, sz, fn)
			return
		}
	}
	drawIconGlyph(x+sz/2, y+sz/2+dy, kind, fg, paintBg)
	addHitTip(key, tip, x, y, sz, sz, fn)
}

// drawBrandMark 绘制四格几何 DevDeck 图标。
func drawBrandMark(x, y int32) {
	p := palette()
	roundBox(x, y, 7, 7, 2, p.textPrimary, noColor)
	roundBox(x+9, y, 7, 7, 2, p.textMuted, noColor)
	roundBox(x, y+9, 7, 7, 2, p.textMuted, noColor)
	roundBox(x+9, y+9, 7, 7, 2, p.emerald, noColor)
}

// drawSearchGlyph 绘制搜索放大镜图标（优先 Fluent 矢量字形）。
func drawSearchGlyph(x, y int32, c w.COLORREF) {
	if fluentIconsOK && iconFontSm != 0 {
		drawFluentGlyph(x-2, y-2, 14, 14, "\uE721", c, iconFontSm)
		return
	}
	drawDot(x, y, 8, c, true)
	drawLine(x+7, y+7, x+10, y+10, c, 1)
}

// drawThemeBtn 绘制明暗主题图标按钮（采用 Windows 11 Fluent 日/月字形）。
func drawThemeBtn(x, y int32) {
	p := palette()
	key := "top:theme"
	hov := hoverKey == key
	pressed := pressedKey == key && hov
	if pressed {
		roundBox(x, y, 26, 26, 6, p.bgActive, p.border)
	} else if hov {
		roundBox(x, y, 26, 26, 6, p.bgHover, p.borderSubtle)
	}
	fg := p.textMuted
	if hov {
		fg = p.textPrimary
	}
	dy := int32(0)
	if pressed {
		dy = 1
	}
	tip := "切换深色主题"
	glyph := "\uE708"
	if darkMode {
		tip = "切换浅色主题"
		glyph = "\uE706"
	}
	if fluentIconsOK && iconFont != 0 {
		drawFluentGlyph(x, y+dy, 26, 26, glyph, fg, iconFont)
	} else {
		cx, cy := x+13, y+13+dy
		if darkMode {
			drawDot(cx-3, cy-3, 6, fg, true)
		} else {
			drawDot(cx-4, cy-4, 8, fg, false)
		}
	}
	addHitTip(key, tip, x, y, 26, 26, toggleTheme)
}

// drawCaptionButtons 绘制贴边原生 Windows 11 风格最小化/最大化/关闭按钮。
func drawCaptionButtons() {
	p := palette()
	const bw, bh = 38, 42
	xMin := width - bw*3
	xMax := width - bw*2
	xCls := width - bw

	if hoverKey == "win:min" {
		bg := p.bgHover
		if pressedKey == "win:min" {
			bg = p.bgActive
		}
		fillRect(xMin, 0, bw, bh, bg)
	}
	if fluentIconsOK && captionFont != 0 {
		drawFluentGlyph(xMin, 0, bw, bh, "\uE921", p.textSecondary, captionFont)
	} else {
		drawLine(xMin+14, 21, xMin+24, 21, p.textSecondary, 1)
	}
	addHit("win:min", xMin, 0, bw, bh, func() { w.ShowWindow(wnd, w.SW_MINIMIZE) })

	if hoverKey == "win:max" {
		bg := p.bgHover
		if pressedKey == "win:max" {
			bg = p.bgActive
		}
		fillRect(xMax, 0, bw, bh, bg)
	}
	if fluentIconsOK && captionFont != 0 {
		mg := "\uE922"
		if w.IsZoomed(wnd) {
			mg = "\uE923"
		}
		drawFluentGlyph(xMax, 0, bw, bh, mg, p.textSecondary, captionFont)
	} else if w.IsZoomed(wnd) {
		roundBox(xMax+16, 15, 7, 7, 0, noColor, p.textSecondary)
		roundBox(xMax+14, 17, 7, 7, 0, p.bgChrome, p.textSecondary)
	} else {
		roundBox(xMax+14, 16, 9, 9, 0, noColor, p.textSecondary)
	}
	addHit("win:max", xMax, 0, bw, bh, func() {
		if w.IsZoomed(wnd) {
			w.ShowWindow(wnd, w.SW_RESTORE)
		} else {
			w.ShowWindow(wnd, w.SW_MAXIMIZE)
		}
	})

	clsFg := p.textSecondary
	if hoverKey == "win:close" {
		fillRect(xCls, 0, bw, bh, p.closeHover)
		clsFg = rgb(255, 255, 255)
	}
	if fluentIconsOK && captionFont != 0 {
		drawFluentGlyph(xCls, 0, bw, bh, "\uE8BB", clsFg, captionFont)
	} else {
		drawLine(xCls+14, 16, xCls+23, 25, clsFg, 1)
		drawLine(xCls+23, 16, xCls+14, 25, clsFg, 1)
	}
	addHit("win:close", xCls, 0, bw, bh, hide)
}

// tipProc 绘制独立悬浮提示气泡窗口，彻底避免被原生子编辑框/日志控件裁切。
func tipProc(h w.HWND, m uint32, a, b uintptr) uintptr {
	switch m {
	case w.WM_NCHITTEST:
		return ^uintptr(0) // HTTRANSPARENT，不拦截鼠标避免闪烁
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case w.WM_ERASEBKGND:
		return 1
	case w.WM_PAINT:
		var ps w.PAINTSTRUCT
		hdc := w.BeginPaint(h, &ps)
		var rc w.RECT
		w.GetClientRect(h, &rc)
		p := palette()
		v, _, _ := procCreateSolidBrush.Call(uintptr(p.tipBg))
		br := w.HBRUSH(v)
		procFillRect.Call(uintptr(hdc), uintptr(unsafe.Pointer(&rc)), uintptr(br))
		w.DeleteObject(w.HGDIOBJ(br))
		if darkMode {
			bv, _, _ := procCreateSolidBrush.Call(uintptr(p.border))
			bbr := w.HBRUSH(bv)
			user32.NewProc("FrameRect").Call(uintptr(hdc), uintptr(unsafe.Pointer(&rc)), uintptr(bbr))
			w.DeleteObject(w.HGDIOBJ(bbr))
		}
		if tipText != "" {
			w.SetBkMode(hdc, w.TRANSPARENT)
			w.SetTextColor(hdc, p.tipFg)
			old := w.SelectObject(hdc, w.HGDIOBJ(smallFont))
			w.DrawTextEx(hdc, u(tipText), -1, &rc, w.DT_SINGLELINE|w.DT_VCENTER|w.DT_CENTER|w.DT_NOPREFIX, nil)
			w.SelectObject(hdc, old)
		}
		w.EndPaint(h, &ps)
		return 0
	}
	return w.DefWindowProc(h, m, a, b)
}

// ensureTooltipWindow 按需创建顶层无焦点悬浮提示窗并启用 Win11 圆角。
func ensureTooltipWindow(owner w.HWND) w.HWND {
	if tipWnd != 0 {
		return tipWnd
	}
	inst := w.GetModuleHandle(nil)
	clsName := u("DevDeck.Tip.03")
	if !tipClassReady {
		cls := w.WNDCLASSEX{
			HInstance:     inst,
			LpszClassName: clsName,
			LpfnWndProc:   syscall.NewCallback(tipProc),
		}
		cls.CbSize = uint32(unsafe.Sizeof(cls))
		w.RegisterClassEx(&cls)
		tipClassReady = true
	}
	const exStyle = 0x00000080 | 0x00000008 | 0x08000000 | 0x00000020 // TOOLWINDOW | TOPMOST | NOACTIVATE | TRANSPARENT
	tipWnd = w.CreateWindowEx(exStyle, clsName, u(""), w.WS_POPUP, 0, 0, 1, 1, owner, 0, inst, nil)
	if tipWnd != 0 {
		roundSmall := uint32(3) // DWMWCP_ROUNDSMALL
		procDwmSetAttr.Call(uintptr(tipWnd), 33, uintptr(unsafe.Pointer(&roundSmall)), 4)
	}
	return tipWnd
}

// hideTooltip 立即隐藏悬浮提示窗。
func hideTooltip() {
	if tipWnd != 0 && tipVisible {
		w.ShowWindow(tipWnd, w.SW_HIDE)
		tipVisible = false
	}
}

// paintTooltip 将悬停图标的即时提示气泡同步到顶层浮窗，确保不被子控件遮挡裁切。
func paintTooltip() {
	if hoverKey == "" || wnd == 0 || !w.IsWindowVisible(wnd) || w.IsIconic(wnd) {
		hideTooltip()
		return
	}
	var target *hit
	for i := len(targets) - 1; i >= 0; i-- {
		if targets[i].key == hoverKey && targets[i].tip != "" {
			target = &targets[i]
			break
		}
	}
	if target == nil {
		hideTooltip()
		return
	}
	h := ensureTooltipWindow(wnd)
	if h == 0 {
		return
	}
	tw := measureText(target.tip, smallFont) + 18
	th := int32(24)
	cx := (target.Left + target.Right) * 96 / scale / 2
	topY := target.Top * 96 / scale
	botY := target.Bottom * 96 / scale

	tx := cx - tw/2
	if tx < 8 {
		tx = 8
	}
	if tx+tw > width-8 {
		tx = width - 8 - tw
	}
	ty := topY - th - 5
	if topY < 46 {
		ty = botY + 5
	}
	if ty+th > height-6 {
		ty = topY - th - 4
	}
	pt := w.POINT{X: px(tx), Y: px(ty)}
	procClientToScreen.Call(uintptr(wnd), uintptr(unsafe.Pointer(&pt)))
	pw, ph := px(tw), px(th)
	nextRect := w.RECT{Left: pt.X, Top: pt.Y, Right: pt.X + pw, Bottom: pt.Y + ph}
	changed := !tipVisible || tipText != target.tip || tipLastRect != nextRect || tipLastDark != darkMode
	tipText = target.tip
	tipLastRect = nextRect
	tipLastDark = darkMode
	if changed {
		w.SetWindowPos(h, w.HWND_TOPMOST, pt.X, pt.Y, pw, ph, w.SWP_NOACTIVATE|w.SWP_SHOWWINDOW)
		w.InvalidateRect(h, nil, true)
		tipVisible = true
	}
}

// formatDur 将秒数格式化为紧凑时长字符串。
func formatDur(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%ds", max(0, sec))
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

// formatMem 将 MB 格式化为紧凑内存字符串。
func formatMem(mb float64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1fG", mb/1024)
	}
	return fmt.Sprintf("%.0fM", mb)
}

// measureText 使用当前绘图 DC 精确测量文本逻辑像素宽度，避免中文标签截断。
func measureText(s string, f w.HFONT) int32 {
	if s == "" {
		return 0
	}
	if dc == 0 {
		return approxTextWidth(s)
	}
	old := w.SelectObject(dc, w.HGDIOBJ(f))
	u16 := syscall.StringToUTF16(s)
	var sz struct{ cx, cy int32 }
	procGetTextExtent.Call(uintptr(dc), uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&sz)))
	w.SelectObject(dc, old)
	if sz.cx <= 0 {
		return approxTextWidth(s)
	}
	return (sz.cx*96 + scale - 1) / scale
}

// approxTextWidth 粗略估算中英文混合文本宽度。
func approxTextWidth(s string) int32 {
	var total int32
	for _, r := range s {
		if r > 127 {
			total += 12
		} else {
			total += 7
		}
	}
	return total
}

// syncSelectionOnSearch 搜索词清空后取消键盘高亮。
func syncSelectionOnSearch() {
	if strings.TrimSpace(value(search)) == "" {
		selectedTaskID = ""
	}
}

// activeNavItem 返回当前键盘聚焦的任务，搜索中默认回退到首项。
func activeNavItem() *navEntry {
	for i := range navItems {
		if navItems[i].task.ID == selectedTaskID {
			return &navItems[i]
		}
	}
	if strings.TrimSpace(value(search)) != "" && len(navItems) > 0 {
		return &navItems[0]
	}
	return nil
}

// moveSelection 用上下方向键切换高亮项并自动滚动入可视区。
func moveSelection(down bool) {
	if len(navItems) == 0 {
		return
	}
	idx := -1
	for i, it := range navItems {
		if it.task.ID == selectedTaskID {
			idx = i
			break
		}
	}
	if idx < 0 {
		if down {
			idx = 0
		} else {
			idx = len(navItems) - 1
		}
	} else if down {
		idx = (idx + 1) % len(navItems)
	} else {
		idx = (idx - 1 + len(navItems)) % len(navItems)
	}
	chosen := navItems[idx]
	selectedTaskID = chosen.task.ID
	viewH := max(int32(80), height-84)
	if int(chosen.top) < scroll {
		scroll = max(0, int(chosen.top)-6)
	} else if int(chosen.bottom) > scroll+int(viewH) {
		scroll = min(maxScroll, int(chosen.bottom)-int(viewH)+6)
	}
	draw()
}

// runNavItem 对键盘选中任务执行启停、重启或查看日志。
func runNavItem(it navEntry, forceStop bool) {
	on := state[it.task.ID].PID > 0
	if forceStop && on {
		action(func() error { return deck.Stop(it.task.ID) })
		return
	}
	if on && it.task.Service {
		action(func() error { return deck.Restart(it.project.ID, it.task.ID) })
		return
	}
	if on {
		logs(it.project, it.task)
		return
	}
	action(func() error { return deck.Run(it.project.ID, it.task.ID) })
}

// pickLogTarget 为项目挑选最相关的默认日志任务（优先运行中、其次失败、再次首个服务）。
func pickLogTarget(proj Project) *Task {
	for i := range proj.Tasks {
		if state[proj.Tasks[i].ID].PID > 0 {
			return &proj.Tasks[i]
		}
	}
	for i := range proj.Tasks {
		if state[proj.Tasks[i].ID].Status == "failed" {
			return &proj.Tasks[i]
		}
	}
	for i := range proj.Tasks {
		if proj.Tasks[i].Service && proj.favorite(proj.Tasks[i]) {
			return &proj.Tasks[i]
		}
	}
	for i, t := range proj.Tasks {
		if proj.favorite(t) {
			return &proj.Tasks[i]
		}
	}
	return nil
}

// paint 双缓冲绘制整个原生界面。
func paint(h w.HWND) {
	var ps w.PAINTSTRUCT
	out := w.BeginPaint(h, &ps)
	defer w.EndPaint(h, &ps)
	var r w.RECT
	w.GetClientRect(h, &r)
	if r.Right == 0 || r.Bottom == 0 || wnd == 0 {
		return
	}
	width = r.Right * 96 / scale
	height = r.Bottom * 96 / scale
	dc = w.CreateCompatibleDC(out)
	bmp := w.CreateCompatibleBitmap(out, r.Right, r.Bottom)
	old := w.SelectObject(dc, w.HGDIOBJ(bmp))
	w.SetBkMode(dc, w.TRANSPARENT)
	beginGdiplusPaint(dc)
	clear(targets)
	clear(rightTargets)
	clear(navItems)
	targets = targets[:0]
	rightTargets = rightTargets[:0]
	navItems = navItems[:0]
	searchRect = w.RECT{}
	clipActive = false

	p := palette()
	fillRect(0, 0, width, height, p.bgBase)

	deck.mu.Lock()
	items := append([]Project(nil), deck.projects...)
	deck.mu.Unlock()
	if mode == "" {
		paintList(r, items)
	} else {
		form()
	}
	paintTopBar(len(items))
	paintFooter(items)
	paintTooltip()

	if !w.IsZoomed(h) {
		roundBox(0, 0, width-1, height-1, 0, noColor, p.border)
	}

	endGdiplusPaint()
	w.BitBlt(out, 0, 0, r.Right, r.Bottom, dc, 0, 0, w.SRCCOPY)
	w.SelectObject(dc, old)
	w.DeleteObject(w.HGDIOBJ(bmp))
	w.DeleteDC(dc)
}

// paintTopBar 绘制纯图标化的 42px 顶栏（搜索、添加、置顶、主题与窗口控制）。
func paintTopBar(projCount int) {
	p := palette()
	fillRect(0, 0, width, 42, p.bgChrome)
	fillRect(0, 41, width, 1, p.border)
	drawBrandMark(14, 13)
	if mode != "" {
		addHitTip("top:brand", "返回项目列表", 10, 8, 24, 26, home)
	}

	rightEdge := width - 122
	fillRect(rightEdge, 13, 1, 16, p.border)

	// 主题、置顶、添加图标按钮
	themeX := rightEdge - 32
	drawThemeBtn(themeX, 8)

	pinStyle := btnGhost
	pinTip := "置顶窗口"
	if pinned {
		pinStyle = btnAccent
		pinTip = "取消置顶"
	}
	pinX := themeX - 30
	iconBtn("top:pin", pinX, 8, 26, icoPin, pinStyle, pinTip, p.bgChrome, togglePin)

	leftLimit := pinX - 8
	if mode == "" && projCount > 0 {
		addX := pinX - 30
		iconBtn("top:add", addX, 8, 26, icoPlus, btnGhost, "添加项目", p.bgChrome, add)
		leftLimit = addX - 10
	} else if mode == "log" {
		splitX := pinX - 30
		splitStyle := btnGhost
		splitTip := "双栏日志对照"
		if logSplit {
			splitStyle = btnAccent
			splitTip = "退出双栏"
		}
		iconBtn("top:split", splitX, 8, 26, icoSplit, splitStyle, splitTip, p.bgChrome, toggleLogSplit)
		leftLimit = splitX - 10
		if logSplit {
			dirX := splitX - 30
			dirTip := "切换为左右分栏"
			if logSplitHoriz {
				dirTip = "切换为上下分栏"
			}
			iconBtn("top:splitdir", dirX, 8, 26, icoSplitDir, btnGhost, dirTip, p.bgChrome, toggleLogSplitDirection)
			leftLimit = dirX - 10
		}
	}

	if mode == "" {
		if projCount == 0 {
			w.ShowWindow(search, w.SW_HIDE)
			drawText(38, 0, 120, 42, "DevDeck", p.textPrimary, bold, w.DT_LEFT)
		} else {
			sw := min(int32(280), max(int32(150), leftLimit-42))
			sx := int32(40)
			q := value(search)
			focused := w.GetFocus() == search
			bd := p.border
			if focused {
				bd = p.accent
			}
			roundBox(sx, 7, sw, 28, 6, p.inputBg, bd)
			drawSearchGlyph(sx+9, 16, p.textMuted)
			if q == "" && !focused {
				w.ShowWindow(search, w.SW_HIDE)
				drawText(sx+25, 7, sw-76, 28, "搜索项目…", p.textMuted, font, w.DT_LEFT)
				if sw >= 190 {
					roundBox(sx+sw-48, 12, 40, 18, 4, p.bgElevated, noColor)
					drawText(sx+sw-48, 12, 40, 18, "Ctrl+K", p.textMuted, smallFont, w.DT_CENTER)
				}
				addHit("top:search", sx, 7, sw, 28, focusSearchBox)
			} else {
				editW := sw - 34
				if q != "" {
					editW -= 20
					pillBtn("top:clear-search", sx+sw-22, 9, 18, 24, "×", btnGhost, func() {
						w.SendMessage(search, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
						selectedTaskID = ""
						scroll = 0
						w.SetFocus(wnd)
						draw()
					})
				}
				w.ShowWindow(search, w.SW_SHOW)
				pos(search, sx+25, 13, max(int32(40), editW), 17)
			}
			searchRect = w.RECT{Left: px(sx), Top: px(7), Right: px(sx + sw), Bottom: px(35)}
		}
		if busy && leftLimit-40 > 330 {
			drawText(leftLimit-62, 0, 58, 42, "处理中…", p.textMuted, smallFont, w.DT_RIGHT)
		}
	} else {
		back := home
		navGlyph, navLabel, navTip := "\uE72B", "返回", "返回上一页 (Esc)"
		if mode == "env" || (mode == "command" && !quickAddMode) {
			back = settingsPage
		} else if mode == "log" {
			navGlyph, navLabel, navTip = "\uE8FD", "列表", "返回项目列表 (Esc)"
		}
		navW := drawTopNavPill("top:back", 38, 8, navGlyph, navLabel, navTip, back)
		contentX := 38 + navW + 10
		if mode == "log" {
			fillRect(38+navW+6, 13, 1, 16, p.border)
			contentX = 38 + navW + 14
			if logSplit {
				drawText(contentX, 0, max(int32(60), leftLimit-contentX-4), 42, "日志", p.textPrimary, fontMed, w.DT_LEFT)
			} else {
				// 默认单栏：顶栏直接展示跨项目「运行中/有日志/异常」快捷标签，后台异常显红点
				sessions := collectLogSessions(logPanes[0].task.ID)
				tx := contentX
				shown := 0
				for i, sess := range sessions {
					s := sess
					isCur := s.task.ID == logPanes[0].task.ID
					tf := font
					extraPad := int32(28)
					if isCur {
						tf = fontMed
						extraPad = 44
					}
					tw := min(int32(196), measureText(s.label, tf)+extraPad)
					reserve := int32(0)
					if i < len(sessions)-1 {
						reserve = 32
					}
					if tx+tw+reserve > leftLimit {
						break
					}
					key := "top:tab:" + s.task.ID
					fg := p.textSecondary
					chevFg := p.textSecondary
					if isCur {
						bd := p.border
						bg := p.bgSurface
						if hoverKey == key {
							bd = p.accentBorder
							bg = p.bgHover
							chevFg = p.textPrimary
						}
						roundBox(tx, 8, tw, 26, 6, bg, bd)
						fg = p.textPrimary
					} else if hoverKey == key {
						roundBox(tx, 8, tw, 26, 6, p.bgHover, noColor)
						fg = p.textPrimary
					}
					dotC, hollow, glow := p.textMuted, true, false
					if s.failed || (!isCur && s.hasError) {
						dotC, hollow, glow = p.rose, false, true
					} else if s.running {
						dotC, hollow, glow = p.emerald, false, true
					}
					drawStatusDot(tx+8, 18, 6, dotC, hollow, glow)
					if isCur {
						drawText(tx+20, 8, max(int32(24), tw-40), 26, s.label, fg, tf, w.DT_LEFT)
						if fluentIconsOK && captionFont != 0 {
							drawFluentGlyph(tx+tw-19, 8, 16, 26, "\uE70D", chevFg, captionFont)
						} else {
							drawText(tx+tw-17, 8, 14, 26, "▾", chevFg, font, w.DT_CENTER)
						}
					} else {
						drawText(tx+18, 8, max(int32(20), tw-24), 26, s.label, fg, tf, w.DT_LEFT)
					}
					tip := s.project.Name + " · " + s.task.Name
					if isCur {
						tip += "（点击切换其他项目）"
					} else if s.hasError {
						tip += "（有异常日志）"
					}
					addHitTip(key, tip, tx, 8, tw, 26, func() {
						if isCur {
							showTaskPickerMenu(0)
						} else {
							switchPaneTask(0, s.project, s.task)
						}
					})
					tx += tw + 4
					shown++
				}
				if shown < len(sessions) && tx+28 <= leftLimit {
					moreLbl := fmt.Sprintf("+%d", len(sessions)-shown)
					mw := max(int32(28), measureText(moreLbl, smallFont)+12)
					pillBtn("top:tabmore", tx, 9, mw, 24, moreLbl, btnSubtle, func() { showTaskPickerMenu(0) })
				}
			}
		} else {
			drawText(contentX, 0, max(int32(60), leftLimit-contentX-4), 42, subpageTitle(), p.textPrimary, fontMed, w.DT_LEFT)
		}
	}

	drawCaptionButtons()
}

// drawTopNavPill 绘制顶栏带 Fluent 图标、描边与按压手感的导航胶囊（如「☰ 列表」「← 返回」）。
func drawTopNavPill(key string, x, y int32, glyph, label, tip string, fn func()) int32 {
	p := palette()
	hov := hoverKey == key
	pressed := pressedKey == key && hov
	wPill := measureText(label, fontMed) + 34
	bg := p.bgSurface
	if darkMode {
		bg = p.bgElevated
	}
	bd := p.border
	iconFg := p.textSecondary
	if pressed {
		bg = p.bgActive
		bd = p.accent
		iconFg = p.textPrimary
	} else if hov {
		bg = p.bgHover
		bd = p.accentBorder
		iconFg = p.textPrimary
	}
	roundBox(x, y, wPill, 26, 6, bg, bd)
	dy := int32(0)
	if pressed {
		dy = 1
	}
	if fluentIconsOK && iconFontSm != 0 {
		drawFluentGlyph(x+6, y+dy, 16, 26, glyph, iconFg, iconFontSm)
	} else {
		drawText(x+6, y+dy, 14, 26, "‹", iconFg, fontMed, w.DT_CENTER)
	}
	drawText(x+24, y+dy, wPill-30, 26, label, p.textPrimary, fontMed, w.DT_LEFT)
	addHitTip(key, tip, x, y, wPill, 26, fn)
	return wPill
}

// subpageTitle 返回子页面顶栏标题。
func subpageTitle() string {
	switch mode {
	case "log":
		if logProject.Name != "" {
			return logProject.Name + " · 日志"
		}
		return current.Name + " · 日志"
	case "settings":
		if draft.Name != "" {
			return "设置 · " + draft.Name
		}
		return "添加项目"
	case "command":
		if current.Name != "" {
			return "编辑命令 · " + current.Name
		}
		return "新建命令"
	case "env":
		return "环境变量 · " + draft.Name
	default:
		return "DevDeck"
	}
}

type projectRow struct {
	project   Project
	services  []Task
	builds    []Task
	more      []Task
	expanded  bool
	activeCnt int
	failedT   *Task
	buildRun  *Task
	buildFail *Task
	ports     []int
	memSum    float64
	maxSec    int
}

// paintList 将全部项目收纳在单一纯平列表中，每个项目精简为一行与图标按钮。
func paintList(client w.RECT, items []Project) {
	p := palette()

	if len(items) == 0 {
		cy := (height - 70) / 2
		roundBox(width/2-22, cy-44, 44, 44, 10, p.bgSurface, p.border)
		drawBrandMark(width/2-8, cy-30)
		drawText(20, cy+10, width-40, 24, "还没有添加本地项目", p.textPrimary, bold, w.DT_CENTER)
		drawText(20, cy+36, width-40, 20, "点击下方按钮多选目录，或直接将项目文件夹拖进此窗口", p.textMuted, smallFont, w.DT_CENTER)
		pillBtn("empty:add", width/2-60, cy+68, 120, 32, "＋ 添加项目", btnPrimary, add)
		maxScroll = 0
		return
	}

	q := strings.ToLower(strings.TrimSpace(value(search)))
	var rows []projectRow
	for _, pr := range items {
		proj := pr
		matchProj := q == "" || strings.Contains(strings.ToLower(proj.Name+" "+proj.Dir), q)
		var svcs, blds, more []Task
		extra := map[string]bool{}
		for k, t := range proj.Scripts {
			if !buildScript(k) {
				extra[t.ID] = true
			}
		}
		activeCnt := 0
		var failedT, buildRun, buildFail *Task
		var ports []int
		var memSum float64
		maxSec := 0
		anyMatch := matchProj
		for i := range proj.Tasks {
			t := proj.Tasks[i]
			info := state[t.ID]
			fav := proj.favorite(t)
			if !fav && info.PID == 0 && info.Status != "failed" {
				continue
			}
			if !anyMatch && strings.Contains(strings.ToLower(t.Name+" "+t.Command+" "+fmt.Sprint(info.Ports)), q) {
				anyMatch = true
			}
			if fav {
				if t.Service {
					svcs = append(svcs, t)
				} else if extra[t.ID] {
					more = append(more, t)
				} else {
					blds = append(blds, t)
				}
			}
			if info.PID > 0 {
				activeCnt++
				memSum += info.Memory
				if info.Seconds > maxSec {
					maxSec = info.Seconds
				}
				for _, pt := range info.Ports {
					ports = append(ports, pt)
				}
				if !t.Service && buildRun == nil {
					tc := t
					buildRun = &tc
				}
			} else if info.Status == "failed" {
				tc := t
				if failedT == nil {
					failedT = &tc
				}
				if !t.Service && buildFail == nil {
					buildFail = &tc
				}
			}
		}
		if !anyMatch {
			continue
		}
		if onlyRunning && activeCnt == 0 {
			continue
		}
		exp := len(svcs) > 1 && expandedMulti[proj.ID]
		rows = append(rows, projectRow{
			project:   proj,
			services:  svcs,
			builds:    blds,
			more:      more,
			expanded:  exp,
			activeCnt: activeCnt,
			failedT:   failedT,
			buildRun:  buildRun,
			buildFail: buildFail,
			ports:     ports,
			memSum:    memSum,
			maxSec:    maxSec,
		})
	}

	const listTop int32 = 54
	listBottom := height - 30
	saved, _, _ := procSaveDC.Call(uintptr(dc))
	procIntersectClipRect.Call(uintptr(dc), 0, uintptr(px(listTop)), uintptr(client.Right), uintptr(px(listBottom)))
	setGdipClip(0, px(listTop), client.Right, px(listBottom-listTop))
	clipActive = true
	clipTopPx = px(listTop)
	clipBottomPx = px(listBottom)

	if len(rows) == 0 {
		cy := (listTop + listBottom) / 2
		msg := "没有匹配的项目"
		btnTxt := "清除搜索"
		if onlyRunning {
			msg = "当前没有运行中的项目"
			btnTxt = "显示全部"
		}
		drawText(20, cy-20, width-40, 24, msg, p.textMuted, font, w.DT_CENTER)
		pillBtn("empty:reset", width/2-40, cy+8, 80, 26, btnTxt, btnSubtle, func() {
			onlyRunning = false
			if value(search) != "" {
				w.SendMessage(search, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
			}
			selectedTaskID = ""
			scroll = 0
			draw()
		})
		clipActive = false
		resetGdipClip()
		procRestoreDC.Call(uintptr(dc), saved)
		maxScroll = 0
		return
	}

	// 计算总列表容器高度，所有项目在一张干净圆角列表中呈现
	const rowH int32 = 50
	totalH := int32(0)
	for _, pr := range rows {
		totalH += rowH
		if pr.expanded {
			totalH += int32(len(pr.services)) * 38
		}
	}

	boxX := int32(14)
	boxW := width - 28
	startY := listTop - int32(scroll)
	roundBox(boxX, startY, boxW, totalH, 10, p.bgSurface, p.border)

	y := startY
	for rIdx, item := range rows {
		pr := item
		proj := pr.project
		var primarySvc *Task
		if len(pr.services) == 1 {
			primarySvc = &pr.services[0]
		} else if len(pr.services) > 0 {
			primarySvc = &pr.services[0]
		}
		var navTask *Task
		if primarySvc != nil {
			navTask = primarySvc
		} else if len(pr.builds) > 0 {
			navTask = &pr.builds[0]
		} else if len(pr.more) > 0 {
			navTask = &pr.more[0]
		}
		if navTask != nil {
			navItems = append(navItems, navEntry{
				project: proj,
				task:    *navTask,
				top:     y - startY,
				bottom:  y - startY + rowH,
			})
		}

		isSel := navTask != nil && selectedTaskID == navTask.ID
		rowHov := strings.HasSuffix(hoverKey, ":"+proj.ID)
		rowBg := p.bgSurface
		if y+rowH > listTop && y < listBottom {
			if isSel || rowHov {
				roundBox(boxX+3, y+3, boxW-6, rowH-6, 7, p.bgHover, noColor)
				rowBg = p.bgHover
			}
			if isSel {
				roundBox(boxX+3, y+11, 3, rowH-22, 2, p.accent, noColor)
			}
			addRightHit("rproj:"+proj.ID, boxX+1, y, boxW-2, rowH, func() {
				showProjectContextMenu(proj)
			})

			// 右侧固定图标区：工具组（构建/日志/打开方式/设置）| 极细竖线 | 主启停组
			btnY := y + (rowH-26)/2
			ix := boxX + boxW - 10

			// 设置
			ix -= 26
			iconBtn("set:"+proj.ID, ix, btnY, 26, icoSettings, btnGhost, "设置", rowBg, func() { settings(proj) })
			ix -= 4

			// 打开目录/编辑器（保留原有右键选打开方式能力）
			ix -= 26
			iconBtn("dir:"+proj.ID, ix, btnY, 26, icoFolder, btnGhost, "打开项目（"+openerLabel(proj.Opener)+"） · 右键选择打开方式", rowBg, func() { launchProject(proj) })
			addRightHit("open:"+proj.ID, ix, btnY, 26, 26, func() { openMenu(proj, false) })
			ix -= 4

			// 日志
			if pickLogTarget(proj) != nil {
				ix -= 26
				iconBtn("log:"+proj.ID, ix, btnY, 26, icoLog, btnGhost, "日志", rowBg, func() {
					if target := pickLogTarget(proj); target != nil {
						logs(proj, *target)
					}
				})
				ix -= 4
			}

			// 构建与可选脚本统一收进单个构建图标，不再额外增加「⋯」图标
			totalScripts := len(pr.builds) + len(pr.more)
			if totalScripts > 0 {
				bStyle := btnGhost
				bTip := "构建与脚本"
				if totalScripts == 1 {
					var only Task
					if len(pr.builds) == 1 {
						only = pr.builds[0]
					} else {
						only = pr.more[0]
					}
					bTip = only.Name
					if pr.buildRun != nil && pr.buildRun.ID == only.ID {
						bStyle = btnAccent
						bTip = only.Name + " 运行中（点击看日志）"
					} else if pr.buildFail != nil && pr.buildFail.ID == only.ID {
						bStyle = btnDanger
						bTip = only.Name + " 失败（点击看日志）"
					}
				} else {
					if pr.buildRun != nil {
						bStyle = btnAccent
						bTip = pr.buildRun.Name + " 运行中…"
					} else if pr.buildFail != nil {
						bStyle = btnDanger
						bTip = pr.buildFail.Name + " 失败"
					}
				}
				ix -= 26
				iconBtn("bld:"+proj.ID, ix, btnY, 26, icoBuild, bStyle, bTip, rowBg, func() {
					if totalScripts == 1 {
						var only Task
						if len(pr.builds) == 1 {
							only = pr.builds[0]
						} else {
							only = pr.more[0]
						}
						st := state[only.ID]
						if st.PID > 0 || st.Status == "failed" {
							logs(proj, only)
						} else {
							action(func() error { return deck.Run(proj.ID, only.ID) })
						}
					} else {
						showBuildMenu(proj, pr.builds, pr.more)
					}
				})
				ix -= 4
			}

			// 主启停控制与工具图标间用极细竖线分组，提升视觉层次
			if len(pr.services) > 0 {
				ix -= 4
				fillRect(ix, y+17, 1, 16, p.borderSubtle)
				ix -= 8
			}

			// 服务启停控制
			if len(pr.services) == 1 {
				svc := pr.services[0]
				on := state[svc.ID].PID > 0
				if on {
					ix -= 26
					iconBtn("stop:"+proj.ID, ix, btnY, 26, icoStop, btnDanger, "停止", rowBg, func() {
						action(func() error { return deck.Stop(svc.ID) })
					})
					ix -= 4
					ix -= 26
					iconBtn("rst:"+proj.ID, ix, btnY, 26, icoRestart, btnSubtle, "重启", rowBg, func() {
						action(func() error { return deck.Restart(proj.ID, svc.ID) })
					})
				} else {
					ix -= 26
					iconBtn("run:"+proj.ID, ix, btnY, 26, icoPlay, btnSuccess, "启动", rowBg, func() {
						action(func() error { return deck.Run(proj.ID, svc.ID) })
					})
				}
			} else if len(pr.services) > 1 {
				stoppedN := 0
				for _, s := range pr.services {
					if state[s.ID].PID == 0 {
						stoppedN++
					}
				}
				if pr.activeCnt > 0 {
					ix -= 26
					iconBtn("stop:"+proj.ID, ix, btnY, 26, icoStop, btnDanger, "全部停止", rowBg, func() { group(proj, false) })
					ix -= 4
				}
				if stoppedN > 0 {
					ix -= 26
					iconBtn("run:"+proj.ID, ix, btnY, 26, icoPlay, btnSuccess, "全部启动", rowBg, func() { group(proj, true) })
				}
			}

			// 右中实时信息（仅在运行或失败时展示，空闲保持纯净留白）
			metaRight := ix - 10
			if pr.buildRun != nil {
				b := *pr.buildRun
				bt := b.Name + " " + formatDur(state[b.ID].Seconds)
				bw := measureText(bt, fontMed) + 16
				metaRight -= bw
				pillBtn("brun:"+proj.ID, metaRight, y+14, bw, 22, bt, btnAccent, func() { logs(proj, b) })
			} else if pr.activeCnt > 0 {
				mText := fmt.Sprintf("%s · %s", formatMem(pr.memSum), formatDur(pr.maxSec))
				if len(pr.services) > 1 {
					mText = fmt.Sprintf("%d 运行 · %s", pr.activeCnt, formatMem(pr.memSum))
				}
				mw := measureText(mText, monoFont) + 6
				metaRight -= mw
				drawText(metaRight, y, mw, rowH, mText, p.textMuted, monoFont, w.DT_RIGHT)
				if len(pr.ports) > 0 {
					port := pr.ports[0]
					pLabel := ":" + strconv.Itoa(port) + " ↗"
					pw := measureText(pLabel, monoFont) + 16
					metaRight -= pw + 8
					pillBtn("port:"+proj.ID, metaRight, y+14, pw, 22, pLabel, btnSky, func() {
						w.ShellExecute(wnd, u("open"), u(fmt.Sprintf("http://localhost:%d", port)), nil, nil, 1)
					})
				}
			} else if pr.failedT != nil {
				ft := *pr.failedT
				fTxt := "异常"
				fw := measureText(fTxt, smallFont) + 16
				metaRight -= fw
				pillBtn("fail:"+proj.ID, metaRight, y+14, fw, 22, fTxt, btnDanger, func() { logs(proj, ft) })
			}

			// 左侧：多服务展开箭头 + 光晕状态圆点 + 项目名
			lx := boxX + 16
			if len(pr.services) > 1 {
				ch := "▸"
				if pr.expanded {
					ch = "▾"
				}
				pillBtn("exp:"+proj.ID, lx-6, btnY, 20, 26, ch, btnGhost, func() {
					expandedMulti[proj.ID] = !expandedMulti[proj.ID]
					draw()
				})
				lx += 16
			}
			if pr.activeCnt > 0 {
				drawStatusDot(lx, y+21, 8, p.emerald, false, true)
			} else if pr.failedT != nil {
				drawStatusDot(lx, y+21, 8, p.rose, false, true)
			} else {
				drawStatusDot(lx, y+21, 8, p.textMuted, true, false)
			}
			lx += 17
			nameW := max(int32(60), metaRight-lx-6)
			drawText(lx, y, nameW, rowH, proj.Name, p.textPrimary, bold, w.DT_LEFT)
			addHitTip("name:"+proj.ID, proj.Dir, lx, y+10, min(nameW, measureText(proj.Name, bold)+8), 30, func() {
				if len(pr.services) > 1 {
					expandedMulti[proj.ID] = !expandedMulti[proj.ID]
					draw()
					return
				}
				settings(proj)
			})

			if rIdx < len(rows)-1 || pr.expanded {
				fillRect(boxX+14, y+rowH-1, boxW-28, 1, p.borderSubtle)
			}
		}
		y += rowH

		// 多服务项目展开子行（同样保持纯图标按钮风格）
		if pr.expanded {
			for sIdx, svcItem := range pr.services {
				svc := svcItem
				info := state[svc.ID]
				on := info.PID > 0
				failed := !on && info.Status == "failed"
				if y+38 > listTop && y < listBottom {
					subBg := p.bgSurface
					if strings.HasSuffix(hoverKey, ":"+svc.ID) {
						roundBox(boxX+6, y+2, boxW-12, 34, 6, p.bgHover, noColor)
						subBg = p.bgHover
					}
					if on {
						drawStatusDot(boxX+34, y+16, 6, p.emerald, false, true)
					} else if failed {
						drawStatusDot(boxX+34, y+16, 6, p.rose, false, true)
					} else {
						drawStatusDot(boxX+34, y+16, 6, p.textMuted, true, false)
					}

					sx := boxX + boxW - 10
					sx -= 26
					iconBtn("slog:"+svc.ID, sx, y+6, 26, icoLog, btnGhost, "日志", subBg, func() { logs(proj, svc) })
					sx -= 4
					if on {
						sx -= 26
						iconBtn("sstop:"+svc.ID, sx, y+6, 26, icoStop, btnDanger, "停止", subBg, func() {
							action(func() error { return deck.Stop(svc.ID) })
						})
						sx -= 4
						sx -= 26
						iconBtn("srst:"+svc.ID, sx, y+6, 26, icoRestart, btnSubtle, "重启", subBg, func() {
							action(func() error { return deck.Restart(proj.ID, svc.ID) })
						})
					} else {
						sx -= 26
						iconBtn("srun:"+svc.ID, sx, y+6, 26, icoPlay, btnSuccess, "启动", subBg, func() {
							action(func() error { return deck.Run(proj.ID, svc.ID) })
						})
					}

					mRight := sx - 10
					if on {
						mt := fmt.Sprintf("%s · %s", formatMem(info.Memory), formatDur(info.Seconds))
						mw := measureText(mt, monoFont) + 6
						mRight -= mw
						drawText(mRight, y, mw, 38, mt, p.textMuted, monoFont, w.DT_RIGHT)
						if len(info.Ports) > 0 {
							port := info.Ports[0]
							pl := ":" + strconv.Itoa(port) + " ↗"
							pw := measureText(pl, monoFont) + 14
							mRight -= pw + 6
							pillBtn("sport:"+svc.ID, mRight, y+8, pw, 22, pl, btnSky, func() {
								w.ShellExecute(wnd, u("open"), u(fmt.Sprintf("http://localhost:%d", port)), nil, nil, 1)
							})
						}
					}
					drawText(boxX+48, y, max(int32(60), mRight-boxX-54), 38, svc.Name, p.textSecondary, font, w.DT_LEFT)
					if sIdx < len(pr.services)-1 || rIdx < len(rows)-1 {
						fillRect(boxX+34, y+37, boxW-48, 1, p.borderSubtle)
					}
				}
				y += 38
			}
		}
	}

	clipActive = false
	resetGdipClip()
	procRestoreDC.Call(uintptr(dc), saved)

	contentH := int(y - startY)
	viewH := int(listBottom - listTop)
	maxScroll = max(0, contentH-viewH+8)
	if scroll > maxScroll {
		scroll = maxScroll
		w.PostMessage(wnd, redrawMsg, 0, 0)
	}
	if maxScroll > 0 && viewH > 40 {
		barH := max(int32(28), int32(viewH*viewH/(viewH+maxScroll)))
		barY := listTop + (int32(viewH)-barH)*int32(scroll)/int32(maxScroll)
		roundBox(width-6, barY, 3, barH, 2, p.border, noColor)
	}
}

// paintFooter 绘制 28px 极简底部状态栏。
func paintFooter(items []Project) {
	p := palette()
	fy := height - 28
	fillRect(0, fy, width, 28, p.bgChrome)
	fillRect(0, fy, width, 1, p.border)

	active := 0
	hasStoppedSvc := false
	var cpuSum, memSum float64
	for _, pr := range items {
		for _, t := range pr.Tasks {
			info := state[t.ID]
			if info.PID > 0 {
				active++
				cpuSum += info.CPU
				memSum += info.Memory
			} else if t.Service && pr.favorite(t) {
				hasStoppedSvc = true
			}
		}
	}

	if noticeText != "" {
		drawDot(14, fy+11, 7, p.emerald, false)
		nw := approxTextWidth(noticeText) + 12
		drawText(26, fy+1, min(nw, width-120), 26, noticeText, p.emeraldFg, smallFont, w.DT_LEFT)
	} else {
		dotCol := p.textMuted
		hollow := true
		statusText := "就绪"
		if active > 0 {
			dotCol = p.emerald
			hollow = false
			statusText = fmt.Sprintf("%d 运行中 · %.1f%% · %s", active, cpuSum, formatMem(memSum))
		} else if len(items) > 0 {
			statusText = fmt.Sprintf("%d 个项目 · 空闲", len(items))
		}
		drawDot(14, fy+11, 7, dotCol, hollow)
		sw := approxTextWidth(statusText) + 10
		if onlyRunning {
			statusText += " (仅运行)"
			sw = approxTextWidth(statusText) + 10
		}
		drawText(26, fy+1, sw, 26, statusText, p.textSecondary, smallFont, w.DT_LEFT)
		if active > 0 || onlyRunning {
			addHitTip("foot:flt", "切换只看运行中项目", 10, fy+2, sw+20, 24, func() {
				onlyRunning = !onlyRunning
				scroll = 0
				draw()
			})
		}
	}

	rx := width - 12
	if width >= 540 {
		hint := "Ctrl+Alt+D"
		switch mode {
		case "log":
			pn := &logPanes[activePane]
			filtering := pn.errorsOnly || (pn.filterEdit != 0 && strings.TrimSpace(value(pn.filterEdit)) != "")
			if logSplit {
				if filtering {
					hint = fmt.Sprintf("%s · 匹配 %d/%d 行 · Ctrl+F · Esc", pn.project.Name, pn.matchCount, pn.totalLines)
				} else if pn.totalLines > 0 {
					hint = fmt.Sprintf("%s · %d 行 · Enter 换行 · Esc", pn.project.Name, pn.totalLines)
				} else {
					hint = "拖动中间分隔条调整比例 · Ctrl+F · Esc"
				}
			} else if filtering {
				hint = fmt.Sprintf("匹配 %d/%d 行 · Ctrl+F · Esc", pn.matchCount, pn.totalLines)
			} else if pn.totalLines > 0 {
				hint = fmt.Sprintf("%d 行 · Enter 换行 · Ctrl+Tab 切标签 · Esc", pn.totalLines)
			} else {
				hint = "Enter 换行 · Ctrl+F 过滤 · Esc 返回"
			}
		case "settings", "command", "env":
			hint = "Ctrl+S 保存 · Esc 返回"
		}
		hw := measureText(hint, smallFont) + 6
		rx -= hw
		drawText(rx, fy+1, hw, 26, hint, p.textMuted, smallFont, w.DT_RIGHT)
		rx -= 8
	}
	if mode == "" && len(items) > 1 {
		if active > 0 {
			rx -= 22
			iconBtn("foot:stopall", rx, fy+3, 22, icoStop, btnDanger, "全部停止", p.bgChrome, func() { batchAll(items, false) })
			rx -= 4
		}
		if hasStoppedSvc {
			rx -= 22
			iconBtn("foot:startall", rx, fy+3, 22, icoPlay, btnGhost, "全部启动", p.bgChrome, func() { batchAll(items, true) })
		}
	}
}

// group 按单个项目批量启动常驻服务或停止运行中任务。
func group(p Project, start bool) {
	snapshot := state
	action(func() error {
		var errs []string
		for _, t := range p.Tasks {
			var e error
			if start && t.Service && p.favorite(t) && snapshot[t.ID].PID == 0 {
				e = deck.Run(p.ID, t.ID)
			} else if !start && snapshot[t.ID].PID != 0 {
				e = deck.Stop(t.ID)
			}
			if e != nil {
				errs = append(errs, t.Name+" "+e.Error())
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "\n"))
		}
		return nil
	})
}

// batchAll 跨项目批量启动常驻服务或停止全部运行中任务。
func batchAll(items []Project, start bool) {
	snapshot := state
	action(func() error {
		var errs []string
		for _, pr := range items {
			for _, t := range pr.Tasks {
				var e error
				if start && t.Service && pr.favorite(t) && snapshot[t.ID].PID == 0 {
					e = deck.Run(pr.ID, t.ID)
				} else if !start && snapshot[t.ID].PID != 0 {
					e = deck.Stop(t.ID)
				}
				if e != nil {
					errs = append(errs, pr.Name+"/"+t.Name+" "+e.Error())
				}
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "\n"))
		}
		return nil
	})
}
