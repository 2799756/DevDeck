package main

import (
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"math"
	"syscall"
	"unsafe"
)

var (
	gdiplusDLL             = windows.NewLazySystemDLL("gdiplus.dll")
	procGdiplusStartup     = gdiplusDLL.NewProc("GdiplusStartup")
	procGdiplusShutdown    = gdiplusDLL.NewProc("GdiplusShutdown")
	procGdipCreateFromHDC  = gdiplusDLL.NewProc("GdipCreateFromHDC")
	procGdipDeleteGraphics = gdiplusDLL.NewProc("GdipDeleteGraphics")
	procGdipSetSmoothMode  = gdiplusDLL.NewProc("GdipSetSmoothingMode")
	procGdipSetPixOffset   = gdiplusDLL.NewProc("GdipSetPixelOffsetMode")
	procGdipSetClipRectI   = gdiplusDLL.NewProc("GdipSetClipRectI")
	procGdipResetClip      = gdiplusDLL.NewProc("GdipResetClip")
	procGdipCreateSolid    = gdiplusDLL.NewProc("GdipCreateSolidFill")
	procGdipDeleteBrush    = gdiplusDLL.NewProc("GdipDeleteBrush")
	procGdipCreatePath2I   = gdiplusDLL.NewProc("GdipCreatePath2I")
	procGdipDeletePath     = gdiplusDLL.NewProc("GdipDeletePath")
	procGdipFillPath       = gdiplusDLL.NewProc("GdipFillPath")
	procGdipFillEllipseI   = gdiplusDLL.NewProc("GdipFillEllipseI")
	procGdipFillRectI      = gdiplusDLL.NewProc("GdipFillRectangleI")
	procGetGlyphIndicesW   = gdi32.NewProc("GetGlyphIndicesW")
)

type gdiplusStartupInput struct {
	GdiplusVersion           uint32
	DebugEventCallback       uintptr
	SuppressBackgroundThread int32
	SuppressExternalCodecs   int32
}

type gpPoint struct {
	X int32
	Y int32
}

var (
	gdipToken     uintptr
	gdipReady     bool
	gdipGraphics  uintptr
	iconFont      w.HFONT
	iconFontSm    w.HFONT
	captionFont   w.HFONT
	fluentIconsOK bool
)

// initGdiplus 初始化 Windows 内置 GDI+ 抗锯齿绘图引擎。
func initGdiplus() bool {
	if gdipReady {
		return true
	}
	if procGdiplusStartup.Find() != nil {
		return false
	}
	in := gdiplusStartupInput{GdiplusVersion: 1}
	status, _, _ := procGdiplusStartup.Call(uintptr(unsafe.Pointer(&gdipToken)), uintptr(unsafe.Pointer(&in)), 0)
	if status == 0 {
		gdipReady = true
	}
	return gdipReady
}

// shutdownGdiplus 释放 GDI+ 全局资源。
func shutdownGdiplus() {
	if gdipReady {
		procGdiplusShutdown.Call(gdipToken)
		gdipToken = 0
		gdipReady = false
	}
}

// initIconFonts 探测并加载 Windows 11 Segoe Fluent Icons（或 Windows 10 Segoe MDL2 Assets）。
func initIconFonts() {
	face := detectFluentFontFace()
	if face == "" {
		fluentIconsOK = false
		return
	}
	iconFont = makeFont(face, 13, 400)
	iconFontSm = makeFont(face, 11, 400)
	captionFont = makeFont(face, 10, 400)
	fluentIconsOK = iconFont != 0 && iconFontSm != 0 && captionFont != 0
}

// destroyIconFonts 释放图标字体句柄。
func destroyIconFonts() {
	for _, f := range []*w.HFONT{&iconFont, &iconFontSm, &captionFont} {
		if *f != 0 {
			w.DeleteObject(w.HGDIOBJ(*f))
			*f = 0
		}
	}
	fluentIconsOK = false
}

// detectFluentFontFace 检查系统是否可用 Fluent 或 MDL2 矢量图标字体。
func detectFluentFontFace() string {
	hdc := w.CreateCompatibleDC(0)
	if hdc == 0 {
		return ""
	}
	defer w.DeleteDC(hdc)
	for _, face := range []string{"Segoe Fluent Icons", "Segoe MDL2 Assets"} {
		f := makeFont(face, 14, 400)
		if f == 0 {
			continue
		}
		old := w.SelectObject(hdc, w.HGDIOBJ(f))
		ok := hasFontGlyphs(hdc, "\uE768\uE71A\uE72C\uE713\uE756\uE8B7\uE74D\uE8C8")
		w.SelectObject(hdc, old)
		w.DeleteObject(w.HGDIOBJ(f))
		if ok {
			return face
		}
	}
	return ""
}

// hasFontGlyphs 利用 GetGlyphIndicesW 验证当前选中字体是否完整包含指定字形。
func hasFontGlyphs(hdc w.HDC, glyphs string) bool {
	if procGetGlyphIndicesW.Find() != nil {
		return false
	}
	u16 := syscall.StringToUTF16(glyphs)
	n := len(u16) - 1
	if n <= 0 {
		return false
	}
	out := make([]uint16, n)
	r, _, _ := procGetGlyphIndicesW.Call(uintptr(hdc), uintptr(unsafe.Pointer(&u16[0])), uintptr(n), uintptr(unsafe.Pointer(&out[0])), 1)
	if r == ^uintptr(0) {
		return false
	}
	for _, idx := range out {
		if idx == 0xFFFF {
			return false
		}
	}
	return true
}

// beginGdiplusPaint 为当前双缓冲 DC 创建抗锯齿 GDI+ 画布。
func beginGdiplusPaint(hdc w.HDC) {
	gdipGraphics = 0
	if !gdipReady || hdc == 0 {
		return
	}
	var g uintptr
	if st, _, _ := procGdipCreateFromHDC.Call(uintptr(hdc), uintptr(unsafe.Pointer(&g))); st == 0 && g != 0 {
		procGdipSetSmoothMode.Call(g, 4) // SmoothingModeAntiAlias
		procGdipSetPixOffset.Call(g, 4)  // PixelOffsetModeHighQuality (半像素对齐保持直边锐利)
		gdipGraphics = g
	}
}

// endGdiplusPaint 释放当前帧的 GDI+ 画布句柄。
func endGdiplusPaint() {
	if gdipGraphics != 0 {
		procGdipDeleteGraphics.Call(gdipGraphics)
		gdipGraphics = 0
	}
}

// setGdipClip 同步列表滚动裁切区到 GDI+ 画布。
func setGdipClip(x, y, l, h int32) {
	if gdipGraphics != 0 {
		procGdipSetClipRectI.Call(gdipGraphics, uintptr(x), uintptr(y), uintptr(l), uintptr(h), 0)
	}
}

// resetGdipClip 清除 GDI+ 裁切区。
func resetGdipClip() {
	if gdipGraphics != 0 {
		procGdipResetClip.Call(gdipGraphics)
	}
}

// toARGB 将 Win32 COLORREF（0x00BBGGRR）转为 GDI+ ARGB（0xAARRGGBB）。
func toARGB(c w.COLORREF, alpha byte) uint32 {
	r := uint32(c & 0xFF)
	g := uint32((c >> 8) & 0xFF)
	b := uint32((c >> 16) & 0xFF)
	return uint32(alpha)<<24 | r<<16 | g<<8 | b
}

// appendRoundRectSubpath 向整数点/类型切片追加一个顺时针圆角矩形贝塞尔子路径。
func appendRoundRectSubpath(pts *[]gpPoint, types *[]byte, x, y, l, h, r int32) {
	if l <= 0 || h <= 0 {
		return
	}
	if r <= 0 {
		*pts = append(*pts,
			gpPoint{x, y},
			gpPoint{x + l, y},
			gpPoint{x + l, y + h},
			gpPoint{x, y + h},
		)
		*types = append(*types, 0, 1, 1, 0x81)
		return
	}
	maxR := min(l/2, h/2)
	if r > maxR {
		r = maxR
	}
	k := int32(math.Round(float64(r) * 0.55228475))
	c := r - k
	x0, y0 := x, y
	x1, y1 := x+l, y+h

	*pts = append(*pts,
		gpPoint{x0 + r, y0},
		gpPoint{x1 - r, y0},
		gpPoint{x1 - c, y0}, gpPoint{x1, y0 + c}, gpPoint{x1, y0 + r},
		gpPoint{x1, y1 - r},
		gpPoint{x1, y1 - c}, gpPoint{x1 - c, y1}, gpPoint{x1 - r, y1},
		gpPoint{x0 + r, y1},
		gpPoint{x0 + c, y1}, gpPoint{x0, y1 - c}, gpPoint{x0, y1 - r},
		gpPoint{x0, y0 + r},
		gpPoint{x0, y0 + c}, gpPoint{x0 + c, y0}, gpPoint{x0 + r, y0},
	)
	*types = append(*types,
		0,
		1,
		3, 3, 3,
		1,
		3, 3, 3,
		1,
		3, 3, 3,
		1,
		3, 3, 0x83,
	)
}

// gdipFillSubpaths 使用偶数填充规则将整数路径渲染到当前 GDI+ 画布。
func gdipFillSubpaths(pts []gpPoint, types []byte, argb uint32) bool {
	if gdipGraphics == 0 || len(pts) == 0 || len(pts) != len(types) {
		return false
	}
	var path uintptr
	st, _, _ := procGdipCreatePath2I.Call(
		uintptr(unsafe.Pointer(&pts[0])),
		uintptr(unsafe.Pointer(&types[0])),
		uintptr(len(pts)),
		0, // FillModeAlternate（内外双环自动镂空形成清晰 1px 抗锯齿描边）
		uintptr(unsafe.Pointer(&path)),
	)
	if st != 0 || path == 0 {
		return false
	}
	defer procGdipDeletePath.Call(path)

	var brush uintptr
	st, _, _ = procGdipCreateSolid.Call(uintptr(argb), uintptr(unsafe.Pointer(&brush)))
	if st != 0 || brush == 0 {
		return false
	}
	defer procGdipDeleteBrush.Call(brush)

	procGdipFillPath.Call(gdipGraphics, brush, path)
	return true
}

// gdipRoundBox 使用纯整数 GDI+ 贝塞尔路径绘制平滑抗锯齿圆角矩形与精细 1px 边框。
func gdipRoundBox(x, y, l, h, rad int32, fill, border w.COLORREF) bool {
	if gdipGraphics == 0 || l <= 0 || h <= 0 {
		return false
	}
	pxX, pxY, pxL, pxH, pxR := px(x), px(y), px(l), px(h), px(rad)
	t := max(int32(1), px(1))

	if border != noColor && fill != noColor {
		// 先填外层边框色，再填内缩 1px 填充色，边缘锐利且无半像素渗透
		pts := make([]gpPoint, 0, 17)
		types := make([]byte, 0, 17)
		appendRoundRectSubpath(&pts, &types, pxX, pxY, pxL, pxH, pxR)
		gdipFillSubpaths(pts, types, toARGB(border, 255))
		if pxL > t*2 && pxH > t*2 {
			inR := max(int32(0), pxR-t)
			pts = pts[:0]
			types = types[:0]
			appendRoundRectSubpath(&pts, &types, pxX+t, pxY+t, pxL-t*2, pxH-t*2, inR)
			gdipFillSubpaths(pts, types, toARGB(fill, 255))
		}
		return true
	}
	if fill != noColor {
		pts := make([]gpPoint, 0, 17)
		types := make([]byte, 0, 17)
		appendRoundRectSubpath(&pts, &types, pxX, pxY, pxL, pxH, pxR)
		return gdipFillSubpaths(pts, types, toARGB(fill, 255))
	}
	if border != noColor {
		pts := make([]gpPoint, 0, 34)
		types := make([]byte, 0, 34)
		appendRoundRectSubpath(&pts, &types, pxX, pxY, pxL, pxH, pxR)
		if pxL > t*2 && pxH > t*2 {
			appendRoundRectSubpath(&pts, &types, pxX+t, pxY+t, pxL-t*2, pxH-t*2, max(int32(0), pxR-t))
		}
		return gdipFillSubpaths(pts, types, toARGB(border, 255))
	}
	return true
}

// gdipDot 绘制平滑抗锯齿圆点，可选柔和半透明光晕（用于运行中/异常状态灯）。
func gdipDot(x, y, d int32, c w.COLORREF, hollow, glow bool) bool {
	if gdipGraphics == 0 || d <= 0 {
		return false
	}
	pxX, pxY, pxD := px(x), px(y), px(d)
	if hollow {
		t := max(int32(1), px(1))
		pts := make([]gpPoint, 0, 34)
		types := make([]byte, 0, 34)
		appendRoundRectSubpath(&pts, &types, pxX, pxY, pxD, pxD, pxD/2)
		if pxD > t*2 {
			appendRoundRectSubpath(&pts, &types, pxX+t, pxY+t, pxD-t*2, pxD-t*2, max(int32(0), (pxD-t*2)/2))
		}
		return gdipFillSubpaths(pts, types, toARGB(c, 255))
	}
	if glow {
		pad := max(int32(2), px(3))
		var hBrush uintptr
		if st, _, _ := procGdipCreateSolid.Call(uintptr(toARGB(c, 52)), uintptr(unsafe.Pointer(&hBrush))); st == 0 && hBrush != 0 {
			procGdipFillEllipseI.Call(gdipGraphics, hBrush, uintptr(pxX-pad), uintptr(pxY-pad), uintptr(pxD+pad*2), uintptr(pxD+pad*2))
			procGdipDeleteBrush.Call(hBrush)
		}
	}
	var brush uintptr
	if st, _, _ := procGdipCreateSolid.Call(uintptr(toARGB(c, 255)), uintptr(unsafe.Pointer(&brush))); st != 0 || brush == 0 {
		return false
	}
	defer procGdipDeleteBrush.Call(brush)
	procGdipFillEllipseI.Call(gdipGraphics, brush, uintptr(pxX), uintptr(pxY), uintptr(pxD), uintptr(pxD))
	return true
}

// drawFluentGlyph 在指定区域内居中绘制 Windows 11 Segoe Fluent 矢量图标字形。
func drawFluentGlyph(x, y, l, h int32, glyph string, c w.COLORREF, f w.HFONT) {
	if l <= 0 || h <= 0 || glyph == "" || f == 0 {
		return
	}
	old := w.SelectObject(dc, w.HGDIOBJ(f))
	w.SetTextColor(dc, c)
	r := w.RECT{Left: px(x), Top: px(y), Right: px(x + l), Bottom: px(y + h)}
	w.DrawTextEx(dc, u(glyph), -1, &r, w.DT_SINGLELINE|w.DT_VCENTER|w.DT_CENTER|w.DT_NOPREFIX, nil)
	w.SelectObject(dc, old)
}
