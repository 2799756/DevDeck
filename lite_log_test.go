package main

import (
	"fmt"
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// TestDecodeLogBytes 验证 UTF-8/GBK 混合编码、回车进度覆盖与空输入解码。
func TestDecodeLogBytes(t *testing.T) {
	// 1. 回车进度覆盖（Maven/Vite 进度条场景）
	crIn := []byte("Downloading 10%\rDownloading 60%\rDownloading 100%\r\nNext line\nLoading 10%\rLoading 40%\r")
	got := decodeLogBytes(crIn)
	want := "Downloading 100%\nNext line\nLoading 40%"
	if got != want {
		t.Fatalf("decodeLogBytes CR = %q, want %q", got, want)
	}

	// 2. 混合 UTF-8 与本地 GBK/CP936 字节流
	var mixed []byte
	mixed = append(mixed, []byte("[DevDeck] 启动成功\n")...)
	mixed = append(mixed, 0xD6, 0xD0, 0xCE, 0xC4, '\n') // "中文" in GBK/CP936
	mixed = append(mixed, []byte("UTF8 正常行")...)
	decoded := decodeLogBytes(mixed)
	if !strings.Contains(decoded, "[DevDeck] 启动成功") || !strings.Contains(decoded, "UTF8 正常行") {
		t.Fatalf("UTF-8 lines broken: %q", decoded)
	}
	acp, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetACP").Call()
	if acp == 936 && !strings.Contains(decoded, "\n中文\n") {
		t.Fatalf("GBK line not decoded cleanly on CP936: %q", decoded)
	}
}

// TestRunBufferLineAlignedTrimAndSeq 验证 256KB 截断按行边界对齐且版本号单调递增。
func TestRunBufferLineAlignedTrimAndSeq(t *testing.T) {
	a := &App{runs: map[string]*run{}}
	r := &run{}
	a.runs["t1"] = r

	var prevSeq uint64
	for i := 0; i < 12000; i++ {
		line := fmt.Sprintf("line-%06d 中文日志输出用于测试边界截断\n", i)
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		if r.seq <= prevSeq {
			t.Fatalf("seq did not increase: prev=%d cur=%d", prevSeq, r.seq)
		}
		prevSeq = r.seq
	}
	if len(r.log) > maxLogBytes {
		t.Fatalf("buffer exceeded maxLogBytes: %d > %d", len(r.log), maxLogBytes)
	}
	logs := a.Logs("t1")
	if !strings.HasPrefix(logs, "line-") {
		first := logs
		if idx := strings.IndexByte(first, '\n'); idx >= 0 {
			first = first[:idx]
		}
		t.Fatalf("trimmed buffer did not align to line start: %q", first)
	}
	a.Clear("t1")
	if a.Logs("t1") != "" {
		t.Fatalf("logs not cleared")
	}
	if a.LogSeq("t1") <= prevSeq {
		t.Fatalf("Clear did not bump LogSeq")
	}
	// 验证 AppendLog 仅对已存在会话生效并递增版本号
	if a.AppendLog("missing", "\n") {
		t.Fatal("AppendLog should fail for missing run")
	}
	seqBefore := a.LogSeq("t1")
	if !a.AppendLog("t1", "\n") || a.Logs("t1") != "\n" || a.LogSeq("t1") <= seqBefore {
		t.Fatalf("AppendLog failed: logs=%q seq=%d->%d", a.Logs("t1"), seqBefore, a.LogSeq("t1"))
	}
}

// TestParseAnsiSpansAndSemanticColor 验证 ANSI 彩色解析、语义着色、搜索高亮与仅异常过滤。
func TestParseAnsiSpansAndSemanticColor(t *testing.T) {
	// 1. ANSI 16 色 + 256 色 + 24 位真彩色 + OSC 标题清理
	var st ansiState
	ansiRaw := "\x1b]0;WindowTitle\x07\x1b[31mERR\x1b[0m \x1b[38;5;46mOK\x1b[0m \x1b[38;2;10;20;30mRGB\x1b[0m"
	spans := parseAnsiSpans(ansiRaw, &st, "")
	var joined strings.Builder
	for _, sp := range spans {
		joined.WriteString(sp.text)
	}
	if joined.String() != "ERR OK RGB" {
		t.Fatalf("parsed text = %q, want %q", joined.String(), "ERR OK RGB")
	}
	if len(spans) < 5 || spans[0].color != rgb(248, 113, 113) || spans[4].color != rgb(10, 20, 30) {
		t.Fatalf("unexpected ANSI span colors: %+v", spans)
	}

	// 2. 纯文本语义着色
	plain := strings.Join([]string{
		"[DevDeck] 启动 后端 (PID 123): mvn spring-boot:run",
		"2026-12-14 15:20:01  INFO 123 --- Started DemoApp in 1.2s",
		"2026-12-14 15:20:02  WARN 123 --- Deprecated config key",
		"2026-12-14 15:20:03 ERROR 123 --- NullPointerException",
		"    at com.example.Demo.run(Demo.java:42)",
		"[DevDeck] 运行失败 (exit status 1) · 耗时 3s",
	}, "\n")
	total, abn := summarizeLogStats(plain)
	if total != 6 || abn != 3 {
		t.Fatalf("summarizeLogStats = (%d, %d), want (6, 3)", total, abn)
	}
	filtered, cnt := filterRawLogLines(plain, "", true)
	if cnt != 4 || strings.Contains(filtered, "Started DemoApp") || !strings.Contains(filtered, "Demo.java:42") {
		t.Fatalf("errorsOnly filter = (%q, %d)", filtered, cnt)
	}

	// 3. 关键字高亮
	var st2 ansiState
	qSpans := parseAnsiSpans("Port 8080 is already in use", &st2, "8080")
	foundHighlight := false
	for _, sp := range qSpans {
		if sp.text == "8080" && sp.color == logMatchColor() && sp.bold {
			foundHighlight = true
		}
	}
	if !foundHighlight {
		t.Fatalf("expected highlighted query span, got %+v", qSpans)
	}
}

// TestRichEditLogControlAndStructLayouts 验证 RichEdit 结构体对齐与真实原生控件渲染/增量追加/链接取词。
func TestRichEditLogControlAndStructLayouts(t *testing.T) {
	if got := unsafe.Sizeof(charFormatW{}); got != 92 {
		t.Fatalf("sizeof(charFormatW) = %d, want 92", got)
	}
	if got := unsafe.Offsetof(enLink{}.Msg); got != 24 {
		t.Fatalf("offsetof(enLink.Msg) = %d, want 24", got)
	}
	if got := unsafe.Offsetof(enLink{}.WParamLo); got != 28 {
		t.Fatalf("offsetof(enLink.WParamLo) = %d, want 28", got)
	}
	if got := unsafe.Offsetof(enLink{}.Chrg); got != 44 {
		t.Fatalf("offsetof(enLink.Chrg) = %d, want 44", got)
	}
	if got := unsafe.Sizeof(scrollInfo{}); got != 28 {
		t.Fatalf("sizeof(scrollInfo) = %d, want 28", got)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	parent := w.CreateWindowEx(0, u("STATIC"), u(""), w.WS_POPUP, 0, 0, 400, 300, 0, 0, w.GetModuleHandle(nil), nil)
	if parent == 0 {
		t.Fatalf("CreateWindowEx parent failed: %v", syscall.GetLastError())
	}
	defer w.DestroyWindow(parent)

	h, isRich := createLogControl(parent, true)
	if h == 0 {
		t.Fatal("createLogControl returned 0")
	}
	defer w.DestroyWindow(h)
	if !isRich {
		t.Fatal("expected RichEdit50W to load on Windows")
	}

	var st ansiState
	firstSpans := parseAnsiSpans("[INFO] Local: http://localhost:5173\n", &st, "")
	renderRichLog(h, firstSpans, false, true, false, nil)
	deltaSpans := parseAnsiSpans("[ERROR] Connection refused\n", &st, "")
	renderRichLog(h, deltaSpans, true, false, false, nil)

	// 验证按回车插入空行分隔（delta == "\n"）
	nlSpans := parseAnsiSpans("\n", &st, "")
	if len(nlSpans) != 1 || nlSpans[0].text != "\r\n" {
		t.Fatalf("newline delta spans = %+v, want single CRLF", nlSpans)
	}
	renderRichLog(h, nlSpans, true, true, false, nil)
	if !isLogAtBottom(h) {
		t.Fatal("expected RichEdit to stay at bottom after forced newline append")
	}

	// 验证暂停锁位与历史滚动还原调用路径不异常
	restore := w.POINT{X: 0, Y: 0}
	renderRichLog(h, firstSpans, false, false, true, &restore)
	renderRichLog(h, deltaSpans, true, false, true, nil)
	renderRichLog(h, firstSpans, false, true, false, nil)
	renderRichLog(h, deltaSpans, true, true, false, nil)

	got := value(h)
	if !strings.Contains(got, "http://localhost:5173") || !strings.Contains(got, "Connection refused") {
		t.Fatalf("RichEdit text mismatch: %q", got)
	}

	// 验证 EM_GETTEXTRANGE 能准确提取 URL 片段
	urlText := "http://localhost:5173"
	idx := strings.Index(got, urlText)
	if idx < 0 {
		t.Fatalf("url missing in %q", got)
	}
	buf := make([]uint16, len(urlText)+1)
	tr := textRangeW{Chrg: charRange{Min: int32(idx), Max: int32(idx + len(urlText))}, Text: &buf[0]}
	w.SendMessage(h, emGetTextRange, 0, uintptr(unsafe.Pointer(&tr)))
	if extracted := syscall.UTF16ToString(buf); extracted != urlText {
		t.Fatalf("EM_GETTEXTRANGE = %q, want %q", extracted, urlText)
	}

	applyLogWrap(h, true, false)
	applyLogWrap(h, true, true)

	// 验证独立悬浮提示窗创建、隐藏与销毁正常
	tip := ensureTooltipWindow(parent)
	if tip == 0 {
		t.Fatal("ensureTooltipWindow returned 0")
	}
	hideTooltip()
	w.DestroyWindow(tip)
	tipWnd = 0
}

// TestCrossProjectLogSessionsAndSplitPrefs 验证跨项目活跃标签过滤、后台异常红点、双栏伴随挑选与分栏持久化。
func TestCrossProjectLogSessionsAndSplitPrefs(t *testing.T) {
	oldDeck, oldState := deck, state
	oldSplit, oldHoriz, oldRatio, oldSecond, oldPref := logSplit, logSplitHoriz, logSplitRatio, prefSecondTaskID, prefFile
	defer func() {
		deck, state = oldDeck, oldState
		logSplit, logSplitHoriz, logSplitRatio, prefSecondTaskID, prefFile = oldSplit, oldHoriz, oldRatio, oldSecond, oldPref
	}()

	pVue := Project{ID: "p1", Name: "demo_web", Tasks: []Task{{ID: "t1", Name: "启动前端", Service: true}}}
	pAPI := Project{ID: "p2", Name: "demo_api", Tasks: []Task{{ID: "t2", Name: "启动后端", Service: true}, {ID: "t3", Name: "打包", Service: false}}}
	pIdle := Project{ID: "p3", Name: "idle_app", Tasks: []Task{{ID: "t4", Name: "启动", Service: true}}}

	rVue := &run{}
	_, _ = rVue.Write([]byte("VITE ready in 320 ms\n"))
	rAPI := &run{}
	_, _ = rAPI.Write([]byte("ERROR NullPointerException\n"))

	deck = &App{
		projects: []Project{pVue, pAPI, pIdle},
		runs:     map[string]*run{"t1": rVue, "t2": rAPI},
	}
	state = map[string]Info{
		"t1": {Status: "running", PID: 1001},
		"t2": {Status: "running", PID: 1002},
	}

	if !deck.HasLog("t1") || deck.HasLog("t4") {
		t.Fatalf("unexpected HasLog results")
	}
	if deck.HasLogError("t1") || !deck.HasLogError("t2") {
		t.Fatalf("unexpected HasLogError results: t1=%v t2=%v", deck.HasLogError("t1"), deck.HasLogError("t2"))
	}

	sessions := collectLogSessions("t1")
	if len(sessions) != 2 {
		t.Fatalf("expected 2 active/logged sessions (excluding idle_app), got %d: %+v", len(sessions), sessions)
	}
	if sessions[0].label != "demo_web" || sessions[1].label != "demo_api" || !sessions[1].hasError {
		t.Fatalf("unexpected session metadata: %+v", sessions)
	}

	prefSecondTaskID = ""
	p2, t2, ok := pickSecondPaneTask(pVue, "t1")
	if !ok || p2.ID != "p2" || t2.ID != "t2" {
		t.Fatalf("pickSecondPaneTask = (%s, %s, %v), want (p2, t2, true)", p2.ID, t2.ID, ok)
	}

	// 验证分栏布局偏好持久化往返
	tmpPref := filepath.Join(t.TempDir(), "ui.json")
	prefFile = tmpPref
	logSplit = true
	logSplitHoriz = true
	logSplitRatio = 0.62
	prefSecondTaskID = "t2"
	savePrefs()

	logSplit, logSplitHoriz, logSplitRatio, prefSecondTaskID = false, false, 0.5, ""
	loadPrefs(tmpPref)
	if !logSplit || !logSplitHoriz || logSplitRatio < 0.61 || logSplitRatio > 0.63 || prefSecondTaskID != "t2" {
		t.Fatalf("split prefs did not round-trip: split=%v horiz=%v ratio=%v second=%q", logSplit, logSplitHoriz, logSplitRatio, prefSecondTaskID)
	}

	deck.Clear("t2")
	if deck.HasLog("t2") || deck.HasLogError("t2") {
		t.Fatal("Clear did not reset HasLog/HasLogError")
	}
}

// TestGdiplusAndFluentGlyphs 验证 GDI+ 抗锯齿渲染链路像素输出及全部 Segoe Fluent 图标码位完整存在。
func TestGdiplusAndFluentGlyphs(t *testing.T) {
	if !initGdiplus() {
		t.Fatal("initGdiplus failed on Windows")
	}
	defer shutdownGdiplus()

	initIconFonts()
	defer destroyIconFonts()
	if !fluentIconsOK {
		t.Fatal("expected Segoe Fluent Icons or Segoe MDL2 Assets on Windows")
	}

	// 验证所有界面使用的 Fluent 字形码位均有效（无缺字方框）
	memDC := w.CreateCompatibleDC(0)
	if memDC == 0 {
		t.Fatal("CreateCompatibleDC failed")
	}
	defer w.DeleteDC(memDC)
	allGlyphs := "\uE710\uE718\uE840\uE768\uE71A\uE72C\uE7B8\uE756\uE8B7\uE713\uE72B\uE8C8\uE73E\uE74D\uE7BA\uE769\uE721\uE706\uE708\uE70D\uE8FD\uE921\uE922\uE923\uE8BB\uE943"
	oldF := w.SelectObject(memDC, w.HGDIOBJ(iconFont))
	ok := hasFontGlyphs(memDC, allGlyphs)
	w.SelectObject(memDC, oldF)
	if !ok {
		t.Fatal("one or more Fluent icon glyphs are missing from the selected system font")
	}

	// 在真实 64x64 内存位图上验证 GDI+ 抗锯齿圆角与光晕圆点实际落盘像素
	scrDC := w.GetDC(0)
	bmp := w.CreateCompatibleBitmap(scrDC, 64, 64)
	w.ReleaseDC(0, scrDC)
	if bmp == 0 {
		t.Fatal("CreateCompatibleBitmap failed")
	}
	defer w.DeleteObject(w.HGDIOBJ(bmp))
	oldBmp := w.SelectObject(memDC, w.HGDIOBJ(bmp))
	defer w.SelectObject(memDC, oldBmp)

	oldDC := dc
	dc = memDC
	defer func() { dc = oldDC }()

	fillRect(0, 0, 64, 64, rgb(255, 255, 255))
	beginGdiplusPaint(memDC)
	if !gdipRoundBox(4, 4, 56, 26, 8, rgb(232, 248, 238), rgb(167, 231, 191)) {
		t.Fatal("gdipRoundBox returned false")
	}
	if !gdipDot(16, 42, 8, rgb(22, 163, 74), false, true) {
		t.Fatal("gdipDot returned false")
	}
	endGdiplusPaint()

	getPixel := gdi32.NewProc("GetPixel")
	centerBox, _, _ := getPixel.Call(uintptr(memDC), 32, 16)
	if w.COLORREF(centerBox) != rgb(232, 248, 238) {
		t.Fatalf("gdipRoundBox fill pixel = %#x, want %#x", centerBox, rgb(232, 248, 238))
	}
	centerDot, _, _ := getPixel.Call(uintptr(memDC), 20, 46)
	if w.COLORREF(centerDot) != rgb(22, 163, 74) {
		t.Fatalf("gdipDot core pixel = %#x, want %#x", centerDot, rgb(22, 163, 74))
	}
	// 光晕外环（距圆心 6px）应被半透明绿色轻微着色而非纯白
	haloPx, _, _ := getPixel.Call(uintptr(memDC), 26, 46)
	if w.COLORREF(haloPx) == rgb(255, 255, 255) {
		t.Fatal("expected translucent glow halo pixel around status dot")
	}
}

// TestFluentPopupMenu 验证自定义 Fluent 浮层菜单的布局测量、分隔线跳过与窗口生命周期。
func TestFluentPopupMenu(t *testing.T) {
	items := []menuItem{
		{label: "编译（生产环境）", hint: "6s", glyph: "\uE768", accent: true},
		{label: "-"},
		{label: "移除项目", glyph: "\uE74D", danger: true},
	}
	wLog, hLog, maxScr, hasIcon, rects := computeMenuLayout(items)
	if !hasIcon || wLog < 156 || hLog <= 0 || maxScr != 0 || len(rects) != 3 {
		t.Fatalf("unexpected menu layout: w=%d h=%d maxScr=%d hasIcon=%v len=%d", wLog, hLog, maxScr, hasIcon, len(rects))
	}
	if rects[1].Bottom-rects[1].Top != 9 {
		t.Fatalf("divider height = %d, want 9", rects[1].Bottom-rects[1].Top)
	}

	// 验证键盘上下导航自动跳过分隔线
	menuItems = items
	menuRowRects = rects
	menuLogicalH = hLog
	menuMaxScroll = 0
	menuHoverIdx = -1
	moveMenuHighlight(true)
	if menuHoverIdx != 0 {
		t.Fatalf("first down highlight = %d, want 0", menuHoverIdx)
	}
	moveMenuHighlight(true)
	if menuHoverIdx != 2 {
		t.Fatalf("second down highlight should skip divider to 2, got %d", menuHoverIdx)
	}

	// 验证浮层菜单窗口创建、圆角设置与销毁正常
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	parent := w.CreateWindowEx(0, u("STATIC"), u(""), w.WS_POPUP, 0, 0, 200, 200, 0, 0, w.GetModuleHandle(nil), nil)
	if parent == 0 {
		t.Fatal("CreateWindowEx parent failed")
	}
	defer w.DestroyWindow(parent)
	h := ensureMenuWindow(parent)
	if h == 0 {
		t.Fatal("ensureMenuWindow returned 0")
	}
	closeFluentMenu()
	destroyMenuWindow()
}

// TestFavoriteLogVisibility 验证取消收藏、重新识别与运行和失败日志例外。
func TestFavoriteLogVisibility(t *testing.T) {
	oldDeck, oldState, oldPref := deck, state, prefSecondTaskID
	defer func() { deck, state, prefSecondTaskID = oldDeck, oldState, oldPref }()
	dev := Task{ID: "dev", Service: true}
	lint := Task{ID: "lint", Name: "lint"}
	p := Project{ID: "web", Tasks: []Task{dev, lint}, Scripts: map[string]Task{"dev": dev, "lint": lint}}
	draft := p
	draft.toggleFavorite(lint)
	if !draft.favorite(lint) || p.favorite(lint) || !p.favorite(dev) {
		t.Fatal("收藏草稿或默认值错误")
	}
	lint.ID = "new"
	draft.Scripts = map[string]Task{"lint": lint}
	if !draft.favorite(lint) {
		t.Fatal("重新识别丢失收藏")
	}
	r := &run{}
	_, _ = r.Write([]byte("old log\n"))
	deck = &App{projects: []Project{p}, runs: map[string]*run{"lint": r}}
	state = map[string]Info{"dev": {PID: 10}}
	if len(collectLogSessions("")) != 1 {
		t.Fatal("未收藏的历史日志应隐藏")
	}
	state["lint"] = Info{Status: "failed"}
	if len(collectLogSessions("")) != 2 {
		t.Fatal("失败日志应保留")
	}
	state["lint"] = Info{PID: 11}
	prefSecondTaskID = "lint"
	_, got, ok := pickSecondPaneTask(Project{ID: "api"}, "api-dev")
	if !ok || got.ID != "dev" {
		t.Fatal("应优先选择正在运行的收藏命令")
	}
}

// TestAppendedLogStats 对照全量统计核对连续空行、纯空白和带颜色的错误。
func TestAppendedLogStats(t *testing.T) {
	for _, prev := range []string{"ready\n", "ready\n\n", "WARN test\n\n\n"} {
		for _, tail := range []string{"\n", "  ", "\n  \n", "\nOK", "ERROR failed\n", "\x1b[31mWARN again\x1b[0m\n"} {
			n, e := summarizeLogStats(prev)
			gotN, gotE := appendedLogStats(prev, prev+tail, n, e)
			wantN, wantE := summarizeLogStats(prev + tail)
			if gotN != wantN || gotE != wantE {
				t.Fatalf("prev=%q tail=%q got=(%d,%d) want=(%d,%d)", prev, tail, gotN, gotE, wantN, wantE)
			}
		}
	}
}

// TestBoundedLogTail 对照原始按行截断规则检查大块写入和跨块换行。
func TestBoundedLogTail(t *testing.T) {
	r := &run{}
	want := ""
	for _, s := range []string{strings.Repeat("a", maxLogBytes), "x\nnew line\n", strings.Repeat("b", maxLogBytes+5) + "\n", "after", strings.Repeat("ok\n", maxLogBytes)} {
		want += s
		if len(want) > maxLogBytes {
			want = want[len(want)-maxLogBytes:]
			if i := strings.IndexByte(want, '\n'); i >= 0 && i+1 < len(want) {
				want = want[i+1:]
			}
		}
		_, _ = r.Write([]byte(s))
		if cap(r.log) > maxLogBytes || string(r.log) != want {
			t.Fatalf("unexpected log length=%d capacity=%d", len(r.log), cap(r.log))
		}
	}
}
